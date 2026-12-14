package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/cost"
)

func init() {
	register(command{name: "eval", summary: "run a task suite and report pass rate, cost per solved task and time",
		usage: "eval <suite.yaml> [--mode m] [--model alias] [--budget usd] [--parallel N] [--only name] [--runs N] [--baseline] [--keep] [--min-pass 1.0] [--json] | eval add <session> [--name n] [--check c]", run: cmdEval})
}

func cmdEval(ctx context.Context, app *App, args []string) error {
	if len(args) > 0 && args[0] == "add" {
		return cmdEvalAdd(ctx, app, args[1:])
	}
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	mode := fs.String("mode", "auto", "router mode for every task")
	model := fs.String("model", "", "pin a model alias")
	budget := fs.Float64("budget", 0, "per-task budget in USD (default from config)")
	parallel := fs.Int("parallel", 1, "tasks to run at once")
	only := fs.String("only", "", "run only tasks whose name contains this")
	keep := fs.Bool("keep", false, "keep the workspace copies for inspection")
	runs := fs.Int("runs", 1, "run every task this many times and report how reliably it passes")
	baseline := fs.Bool("baseline", false, "write the score to BASELINE.md next to the suite")
	minPass := fs.Float64("min-pass", 1, "exit with status 1 when the pass rate is below this (0..1)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kite eval <suite.yaml> [flags]")
	}
	suite, err := agent.LoadEvalSuite(pos[0])
	if err != nil {
		return err
	}
	opts := agent.EvalOptions{Options: agent.Options{Mode: *mode, Pin: *model, BudgetUSD: *budget, NoPlugins: true}, Parallel: *parallel, Keep: *keep, Only: *only, Runs: *runs}
	if !*asJSON {
		fmt.Fprintf(app.Out, "suite %s: %d task(s), mode %s\n", suite.Name, len(suite.Tasks), *mode)
		opts.Progress = func(r agent.EvalResult) {
			mark := "PASS"
			if !r.Passed {
				mark = "FAIL"
			}
			fmt.Fprintf(app.Out, "  %s  %-28s %6.1fs  %s  %d steps\n", mark, r.Name, r.Seconds, cost.Format(r.CostUSD), r.Steps)
		}
	}
	rep, runErr := agent.RunEval(ctx, app.deps(nil, nil), suite, opts)
	if rep == nil {
		return runErr
	}
	prev := previousEval(app.Dir, rep.Suite)
	saved, saveErr := saveEval(app.Dir, rep)
	if *asJSON {
		enc := json.NewEncoder(app.Out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		printEval(app, rep, prev)
		if saveErr == nil {
			fmt.Fprintf(app.Out, "report saved to %s\n", saved)
		}
	}
	if *baseline && runErr == nil {
		path := filepath.Join(filepath.Dir(pos[0]), "BASELINE.md")
		if err := os.WriteFile(path, []byte(baselineText(rep)), 0o644); err != nil {
			return err
		}
		if !*asJSON {
			fmt.Fprintf(app.Out, "baseline written to %s\n", path)
		}
	}
	if runErr != nil {
		return runErr
	}
	if rep.PassRate < *minPass {
		return exitError(1)
	}
	return nil
}

func printEval(app *App, rep, prev *agent.EvalReport) {
	fmt.Fprintln(app.Out)
	tw := tabwriter.NewWriter(app.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tRESULT\tSTATE\tVERIFIED\tINVARIANTS\tSTEPS\tREPAIRS\tTIME\tCOST")
	for _, r := range rep.Results {
		res := "pass"
		if !r.Passed {
			res = "FAIL"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%v\t%d\t%d\t%.1fs\t%s\n", r.Name, res, r.State, r.Verified, r.InvariantsHold, r.Steps, r.Repairs, r.Seconds, cost.Format(r.CostUSD))
	}
	tw.Flush()
	for _, r := range rep.Results {
		if r.Passed {
			continue
		}
		fmt.Fprintf(app.Out, "\n%s failed:\n", r.Name)
		if r.Error != "" {
			fmt.Fprintf(app.Out, "  error: %s\n", r.Error)
		}
		for _, c := range r.Checks {
			if !c.OK {
				fmt.Fprintf(app.Out, "  ✗ %s  %s\n", c.Check, strings.ReplaceAll(c.Detail, "\n", " "))
			}
		}
		if r.Workspace != "" {
			fmt.Fprintf(app.Out, "  workspace kept at %s\n", r.Workspace)
		}
	}
	fmt.Fprintf(app.Out, "\npass rate        %d/%d (%.0f%%)", rep.Passed, rep.Tasks, rep.PassRate*100)
	if prev != nil {
		fmt.Fprintf(app.Out, "   previous run: %.0f%%", prev.PassRate*100)
	}
	fmt.Fprintln(app.Out)
	if rep.Passed > 0 {
		fmt.Fprintf(app.Out, "cost per solved  %s", cost.Format(rep.CostPerSolved))
		if prev != nil && prev.Passed > 0 {
			fmt.Fprintf(app.Out, "   previous run: %s", cost.Format(prev.CostPerSolved))
		}
		fmt.Fprintln(app.Out)
	}
	fmt.Fprintf(app.Out, "total cost       %s\n", cost.Format(rep.CostUSD))
	fmt.Fprintf(app.Out, "time             %.1fs total, %.1fs median per task\n", rep.Seconds, rep.MedianSeconds)
	for _, rel := range rep.Reliability {
		fmt.Fprintf(app.Out, "reliability      %-28s %d/%d\n", rel.Name, rel.Passed, rel.Runs)
	}
	fmt.Fprintf(app.Out, "process          median %d steps; %d denied, %d denied again, %d tool errors, %d repeats of a failing call\n", rep.MedianSteps, rep.Denials, rep.DeniedAgain, rep.ToolErrors, rep.Repeats)
	if rep.FalseDone > 0 {
		fmt.Fprintf(app.Out, "false done       %d task(s) reported done and verified but failed the suite's checks\n", rep.FalseDone)
	}
}

// baselineText is the score of a suite as a file to keep next to it: every
// change of a role, a skill, the policy or the model is measured against it.
func baselineText(rep *agent.EvalReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Baseline of %s\n\nWritten by `kite eval --baseline` on %s. Measure every change of a role, a skill, the policy or the model against it.\n\n", rep.Suite, rep.Started.Format("2006-01-02"))
	runs := rep.Runs
	if runs < 1 {
		runs = 1
	}
	model := rep.Model
	if model == "" {
		model = "router"
	}
	costs := make([]float64, 0, len(rep.Results))
	for _, r := range rep.Results {
		costs = append(costs, r.CostUSD)
	}
	sort.Float64s(costs)
	median := 0.0
	if len(costs) > 0 {
		median = costs[len(costs)/2]
	}
	sb.WriteString("| Measure | Value |\n|---|---|\n")
	fmt.Fprintf(&sb, "| Mode, model | %s, %s |\n", rep.Mode, model)
	fmt.Fprintf(&sb, "| Runs of every task | %d |\n", runs)
	fmt.Fprintf(&sb, "| Pass rate | %d/%d (%.0f%%) |\n", rep.Passed, rep.Tasks, rep.PassRate*100)
	fmt.Fprintf(&sb, "| False done | %d |\n", rep.FalseDone)
	fmt.Fprintf(&sb, "| Denied again after a denial | %d |\n", rep.DeniedAgain)
	fmt.Fprintf(&sb, "| Repeats of a failing call | %d |\n", rep.Repeats)
	fmt.Fprintf(&sb, "| Median cost of a run | %s |\n", cost.Format(median))
	fmt.Fprintf(&sb, "| Median steps of a run | %d |\n", rep.MedianSteps)
	fmt.Fprintf(&sb, "| Median time of a run | %.1fs |\n", rep.MedianSeconds)
	sb.WriteString("\n| Task | Passed | State of the last run | Steps | Cost |\n|---|---|---|---|---|\n")
	type row struct {
		passed, n, steps int
		cost             float64
		state            agent.State
	}
	var names []string
	rows := map[string]*row{}
	for _, r := range rep.Results {
		w := rows[r.Name]
		if w == nil {
			w = &row{}
			rows[r.Name] = w
			names = append(names, r.Name)
		}
		w.n++
		if r.Passed {
			w.passed++
		}
		w.steps += r.Steps
		w.cost += r.CostUSD
		w.state = r.State
	}
	for _, n := range names {
		w := rows[n]
		fmt.Fprintf(&sb, "| %s | %d/%d | %s | %d | %s |\n", n, w.passed, w.n, w.state, w.steps/w.n, cost.Format(w.cost/float64(w.n)))
	}
	return sb.String()
}

func evalDir(kiteDir string) string { return filepath.Join(kiteDir, "evals") }

func evalSlug(name string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
		default:
			sb.WriteByte('-')
		}
	}
	return strings.Trim(sb.String(), "-")
}

func saveEval(kiteDir string, rep *agent.EvalReport) (string, error) {
	dir := evalDir(kiteDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s.json", evalSlug(rep.Suite), rep.Started.Format("20060102-150405")))
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", err
	}
	return path, os.WriteFile(path, data, 0o600)
}

// previousEval returns the latest saved report of the same suite, if any.
func previousEval(kiteDir, suite string) *agent.EvalReport {
	matches, _ := filepath.Glob(filepath.Join(evalDir(kiteDir), evalSlug(suite)+"-*.json"))
	sort.Strings(matches)
	for i := len(matches) - 1; i >= 0; i-- {
		data, err := os.ReadFile(matches[i])
		if err != nil {
			continue
		}
		var rep agent.EvalReport
		if json.Unmarshal(data, &rep) == nil && rep.Suite == suite {
			return &rep
		}
	}
	return nil
}
