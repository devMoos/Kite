package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/skills"
	"github.com/devmoos/kite/internal/ui"
)

func init() {
	register(command{name: "security", summary: "security review of a project by the built-in SecurityBot (it writes a report, nothing else)",
		usage: `security [path] [--mode triage|audit|diff|threat-model] [--diff <range>] [--out <file>] [--focus "<text>"] [--deep]
          [--route auto|fast|smart|max|cheap|local] [--model <alias>] [--budget <usd>] [--yes] [--json] [-v]`, run: cmdSecurity})
}

// securityModes are SecurityBot's modes as the prompt names them.
var securityModes = map[string]string{"triage": "TRIAGE", "audit": "AUDIT", "diff": "DIFF", "threat-model": "THREAT-MODEL"}

// DefaultSecurityReport is where the review is written when --out is not given.
const DefaultSecurityReport = "SECURITY-REVIEW.md"

// securityRun is what `kite security` asks the agent for.
type securityRun struct {
	Workspace, Report, Task string
	Options                 agent.Options
}

// securitySteps is how many model steps a review gets, by mode. Reading a
// codebase takes more of them than the default task does.
var securitySteps = map[string]int{"TRIAGE": 60, "DIFF": 60, "THREAT-MODEL": 80, "AUDIT": 120}

// planSecurity turns the command's flags into a run: the prompt as standing
// instructions, a task naming mode and target, and the one file it may write.
func planSecurity(workspace, mode, diff, out, focus string) (*securityRun, error) {
	label, ok := securityModes[strings.ToLower(mode)]
	if !ok {
		return nil, errors.New("--mode must be triage, audit, diff or threat-model")
	}
	if label == "DIFF" && diff == "" {
		return nil, errors.New("--mode diff needs --diff <range>, for example --diff main..HEAD")
	}
	if diff != "" && label != "DIFF" {
		return nil, errors.New("--diff goes with --mode diff")
	}
	prompt, found := skills.Builtin("securitybot")
	if !found {
		return nil, errors.New("the securitybot skill is missing from this build")
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	if out == "" {
		out = DefaultSecurityReport
	}
	report := out
	if filepath.IsAbs(report) {
		rel, err := filepath.Rel(abs, report)
		if err != nil {
			return nil, err
		}
		report = rel
	}
	report = filepath.ToSlash(filepath.Clean(report))
	if report == ".." || strings.HasPrefix(report, "../") || report == "." {
		return nil, fmt.Errorf("--out must be a file inside %s: the review may write nothing else, and nothing outside the project", abs)
	}
	var task strings.Builder
	fmt.Fprintf(&task, "Mode: %s. Target: %s (this workspace).", label, abs)
	if diff != "" {
		fmt.Fprintf(&task, " Change under review: git range %s.", diff)
	}
	if focus != "" {
		fmt.Fprintf(&task, " Focus: %s.", strings.TrimRight(focus, "."))
	}
	steps := securitySteps[label]
	fmt.Fprintf(&task, "\n\nWrite the full report to %s with write_file. That file is the only one you may create or change: proofs run in the system temp directory or print to the terminal, and leave nothing behind in the project.", report)
	fmt.Fprintf(&task, "\n\nYou have %d model steps. Create the report with its headings within the first third of them and extend it as findings are confirmed: a review that is cut short must still leave a report that says what was covered and what was not.", steps)
	return &securityRun{Workspace: abs, Report: report, Task: task.String(),
		Options: agent.Options{Instructions: prompt, NoVerify: true, NoCompile: true, MaxSteps: steps, Invariants: []string{"only_write:" + report}}}, nil
}

func cmdSecurity(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("security", flag.ContinueOnError)
	mode := fs.String("mode", "audit", "triage, audit, diff or threat-model")
	diff := fs.String("diff", "", "git range to review in diff mode, e.g. main..HEAD")
	out := fs.String("out", "", "report file inside the project (default "+DefaultSecurityReport+")")
	focus := fs.String("focus", "", "what to look at first, in your words")
	route := fs.String("route", "", "router mode, as --mode in kite run: auto, fast, smart, max, cheap, local")
	model := fs.String("model", "", "pin a model alias (see `kite models`)")
	budget := fs.Float64("budget", 0, "budget in USD (default from config)")
	yes := fs.Bool("yes", false, "approve every 'ask' decision automatically (denies still apply)")
	deep := fs.Bool("deep", false, "audit mode only: four lens passes in parallel, then a refutation pass, before the report is written")
	jsonOut := fs.Bool("json", false, "print events as JSON lines")
	verbose := fs.Bool("v", false, "verbose output")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if *route != "" && !contains(config.Modes, *route) {
		return fmt.Errorf("--route must be one of %v", config.Modes)
	}
	ws := cwd()
	switch len(pos) {
	case 0:
	case 1:
		ws = pos[0]
	default:
		return errors.New("usage: kite security [path] [flags]")
	}
	plan, err := planSecurity(ws, *mode, *diff, *out, *focus)
	if err != nil {
		return err
	}
	plan.Options.Mode, plan.Options.Pin, plan.Options.BudgetUSD = *route, *model, *budget
	if *deep {
		if strings.ToLower(*mode) != "audit" {
			return errors.New("--deep goes with --mode audit")
		}
		// the lens and refutation passes only read: no commands, no writes, nothing to approve
		pass := func(ctx context.Context, label, task string) (string, error) {
			fmt.Fprintf(app.Out, "· %s: started\n", label)
			opts := plan.Options
			opts.Invariants = nil
			a, err := agent.New(ctx, app.deps(nil, nil), plan.Workspace, "read-only", opts)
			if err != nil {
				return "", err
			}
			defer a.Close()
			res, err := a.Run(ctx, task)
			if res == nil || strings.TrimSpace(res.Final) == "" {
				if err == nil {
					err = errors.New("the pass returned nothing")
				}
				fmt.Fprintf(app.Out, "· %s: failed: %v\n", label, err)
				return "", err
			}
			fmt.Fprintf(app.Out, "· %s: done (%d steps, $%.4f)\n", label, res.Steps, res.CostUSD)
			return res.Final, nil
		}
		task, err := deepSecurity(ctx, plan, pass)
		if err != nil {
			return err
		}
		plan.Task = task
	}
	r := ui.NewRenderer(*verbose, *jsonOut)
	var ap agent.Approver = &ui.TerminalApprover{In: bufio.NewReader(os.Stdin), Renderer: r, AutoApprove: *yes}
	if !isTerminal(os.Stdin) && !*yes {
		ap = nil
	}
	// always "ask": the bot may run proofs, and each command and the report
	// itself are yours to approve
	a, err := agent.New(ctx, app.deps(ap, r.Handle), plan.Workspace, "ask", plan.Options)
	if err != nil {
		return err
	}
	defer a.Close()
	runErr := runTask(ctx, a, r, plan.Task)
	path := filepath.Join(plan.Workspace, filepath.FromSlash(plan.Report))
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		fmt.Fprintf(app.Out, "\nreport: %s\n", path)
		var code exitError
		// a finished review is not "verified" by anything: that alone is not a failure here
		if errors.As(runErr, &code) && int(code) == 2 {
			return nil
		}
		return runErr
	}
	fmt.Fprintf(app.Err, "\nno report was written to %s\n", path)
	var code exitError
	if runErr == nil || errors.As(runErr, &code) {
		return exitError(1) // whatever state the run ended in, the review produced nothing
	}
	return runErr
}

// securityLenses are the four passes the prompt asks for on a large target.
var securityLenses = []struct{ ID, Scope string }{
	{"A", "authentication, authorization and the API surface"},
	{"B", "secrets and cryptography"},
	{"C", "injection, filesystem and sandbox"},
	{"D", "supply chain and CI"},
}

const maxLensReport = 24000

// deepSecurity runs the prompt's fan-out: one read-only pass per lens, at the
// same time, then a fresh reader whose only job is to refute what they found.
// It returns the task for the final pass, which proves what survived and
// writes the report. A lens that fails is named in that task, not hidden.
func deepSecurity(ctx context.Context, plan *securityRun, pass func(ctx context.Context, label, task string) (string, error)) (string, error) {
	reports := make([]string, len(securityLenses))
	errs := make([]error, len(securityLenses))
	var wg sync.WaitGroup
	for i, l := range securityLenses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task := fmt.Sprintf("Mode: AUDIT, lens %s: %s. Target: %s (this workspace).\n\n"+
				"This is one of four parallel lens passes. Stay inside your lens. You can read and search but not run commands or write files in this pass: "+
				"give your findings in your answer, each with the nine evidence items, and for item 7 say exactly what should be run to prove it. "+
				"Keep smells apart from findings. End with the coverage ledger for your lens.", l.ID, l.Scope, plan.Workspace)
			reports[i], errs[i] = pass(ctx, "lens "+l.ID+" ("+l.Scope+")", task)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var found strings.Builder
	ok := 0
	for i, l := range securityLenses {
		fmt.Fprintf(&found, "## Lens %s: %s\n\n", l.ID, l.Scope)
		if errs[i] != nil {
			fmt.Fprintf(&found, "(this pass failed and reported nothing: %v)\n\n", errs[i])
			continue
		}
		ok++
		r := reports[i]
		if len(r) > maxLensReport {
			r = r[:maxLensReport] + "\n… (cut)"
		}
		found.WriteString(r + "\n\n")
	}
	if ok == 0 {
		return "", fmt.Errorf("every lens pass failed; the first error: %w", errs[0])
	}
	refuted, err := pass(ctx, "refutation", fmt.Sprintf("You are SecurityBot in refutation mode. Someone reported the attached findings against %s (this workspace). "+
		"For each, find the strongest argument that it is NOT exploitable: the guard up the stack, the input that cannot reach the sink, the deployment that makes it moot. "+
		"Read the code yourself; do not take the report's quotes on trust. Keep, downgrade or drop. Say which, and why, finding by finding.\n\n%s", plan.Workspace, found.String()))
	if err != nil {
		refuted = "(the refutation pass failed: " + err.Error() + ". Refute each finding yourself before reporting it.)"
	}
	return plan.Task + "\n\nFour lens passes and a refutation pass have already run; their output follows. Report only what survived the refutation, at the severity it was left with. " +
		"Verify by execution what can be verified, fill the gaps the lenses left in the coverage matrix, and say in the ledger which passes ran and which failed.\n\n" +
		"# Lens reports\n\n" + found.String() + "# Refutation\n\n" + refuted, nil
}
