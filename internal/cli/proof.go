package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

func init() {
	register(command{name: "proof", summary: "make what the agent learned earn its place: prove a lesson or a skill on a task suite",
		usage: "proof [list] | proof admit <lesson:id|skill:name> --suite <suite.yaml> [--model alias] [--mode m] [--only name] [--fresh] | proof show <ref> | proof check [--model alias] | proof approve <ref> [--note why] | proof reject <ref> [--note why] | proof retire <ref>", run: cmdProof})
}

func cmdProof(ctx context.Context, app *App, args []string) error {
	ws, err := resolveWorkspace(cwd())
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "list":
		return proofList(ctx, app, ws)
	case "admit":
		return proofAdmit(ctx, app, ws, args[1:])
	case "show":
		if len(args) != 2 {
			return errors.New("usage: kite proof show <lesson:id|skill:name>")
		}
		p, _, err := proofOf(ctx, app, ws, args[1])
		if err != nil {
			return err
		}
		if p == nil {
			return fmt.Errorf("%s was never put forward", args[1])
		}
		fmt.Fprintf(app.Out, "%s:%s is %s (content %s)\n", p.Kind, p.Ref, p.State, short(p.ContentHash))
		if p.Env != "" {
			fmt.Fprintf(app.Out, "environment %s\n", p.Env)
		}
		if p.Failures > 0 {
			fmt.Fprintf(app.Out, "%d run(s) in a row that were given it failed (%d set it aside)\n", p.Failures, app.Cfg.Proof.FailuresToSetAside())
		}
		var t proof.Test
		if p.Verdict != "" && json.Unmarshal([]byte(p.Verdict), &t) == nil {
			fmt.Fprint(app.Out, t.Explain())
		}
		return nil
	case "check":
		fs := flag.NewFlagSet("proof check", flag.ContinueOnError)
		model := fs.String("model", "", "the model alias runs use (default: the first of the standard tier)")
		if _, err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		return proofCheck(ctx, app, ws, *model)
	case "approve", "reject", "retire":
		fs := flag.NewFlagSet("proof "+args[0], flag.ContinueOnError)
		note := fs.String("note", "", "why, kept with the verdict")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		kind, ref, ok := "", "", false
		if len(pos) == 1 {
			kind, ref, ok = strings.Cut(pos[0], ":")
		}
		if !ok || ref == "" {
			return fmt.Errorf("usage: kite proof %s <lesson:id|skill:name> [--note why]", args[0])
		}
		p, err := agent.DecideProof(ctx, app.Store, app.Dir, ws, kind, ref, args[0], *note)
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "%s:%s is now %s, by your decision\n", p.Kind, p.Ref, p.State)
		if p.State == proof.Admitted && !app.Cfg.Proof.Enabled {
			fmt.Fprintln(app.Out, "note: proof is off in the configuration, so unproven lessons are used as well")
		}
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (list, admit, show, check, approve, reject, retire)", args[0])
}

func short(hash string) string {
	if len(hash) > 19 {
		return hash[:19]
	}
	return hash
}

// artifactText returns what a reference stands for: the text of a lesson or
// the instructions of a skill. ok is false when it is no longer there.
func artifactText(ctx context.Context, app *App, ws, kind, ref string) (text string, ok bool, err error) {
	return agent.ProofArtifactText(ctx, app.Store, app.Dir, ws, kind, ref)
}

// proofOf resolves "lesson:12" or "skill:release" to its standing (nil when
// it has none) and its text ("" when the artifact is gone).
func proofOf(ctx context.Context, app *App, ws, name string) (*store.Proof, string, error) {
	kind, ref, ok := strings.Cut(name, ":")
	if !ok || ref == "" {
		return nil, "", fmt.Errorf("name it lesson:<id> or skill:<name>, not %q", name)
	}
	text, _, err := artifactText(ctx, app, ws, kind, ref)
	if err != nil {
		return nil, "", err
	}
	p, err := app.Store.Proof(ctx, ws, kind, ref)
	return p, text, err
}

// proofEnv is the environment a verdict holds in: the model that runs use.
func proofEnv(app *App, ws, alias, suiteHash string) (proof.Env, error) {
	return agent.ProofEnv(app.Cfg, app.Dir, ws, alias, suiteHash)
}

func proofList(ctx context.Context, app *App, ws string) error {
	all, err := app.Store.ListProofs(ctx, ws)
	if err != nil {
		return err
	}
	if !app.Cfg.Proof.Enabled {
		fmt.Fprintln(app.Out, "proof is off: every learned lesson is used. Turn it on with `proof: {enabled: true}` in the configuration.")
	}
	if len(all) == 0 {
		fmt.Fprintln(app.Out, "nothing was put forward yet. Prove a lesson or a skill with `kite proof admit <lesson:id|skill:name> --suite <suite.yaml>`")
		return nil
	}
	tw := tabwriter.NewWriter(app.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ARTIFACT\tSTATE\tCHANGED\tWHAT")
	for _, p := range all {
		text, _, _ := artifactText(ctx, app, ws, p.Kind, p.Ref)
		text = strings.Join(strings.Fields(text), " ")
		if len(text) > 70 {
			text = text[:70] + "…"
		}
		if text == "" {
			text = "(gone)"
		}
		fmt.Fprintf(tw, "%s:%s\t%s\t%s\t%s\n", p.Kind, p.Ref, p.State, p.UpdatedAt.Format("2006-01-02"), text)
	}
	return tw.Flush()
}

func proofAdmit(ctx context.Context, app *App, ws string, args []string) error {
	fs := flag.NewFlagSet("proof admit", flag.ContinueOnError)
	suitePath := fs.String("suite", "", "the task suite to prove it on (as for kite eval)")
	model := fs.String("model", "", "pin a model alias")
	mode := fs.String("mode", "auto", "router mode for every run")
	only := fs.String("only", "", "use only tasks whose name contains this")
	fresh := fs.Bool("fresh", false, "run every task without the artifact again instead of using the result remembered from an earlier admission")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *suitePath == "" {
		return errors.New("usage: kite proof admit <lesson:id|skill:name> --suite <suite.yaml> [--model alias] [--mode m] [--only name] [--fresh]")
	}
	if err := agent.CheckAdmitModel(app.Cfg, app.Dir, ws, *model); err != nil {
		return err
	}
	kind, ref, _ := strings.Cut(pos[0], ":")
	text, found, err := artifactText(ctx, app, ws, kind, ref)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("there is no %s", pos[0])
	}
	raw, err := os.ReadFile(*suitePath)
	if err != nil {
		return err
	}
	suite, err := agent.LoadEvalSuite(*suitePath)
	if err != nil {
		return err
	}
	env, err := proofEnv(app, ws, *model, proof.Hash(raw))
	if err != nil {
		return err
	}
	p, err := app.Store.ProposeProof(ctx, ws, kind, ref, proof.Hash([]byte(text)))
	if err != nil {
		return err
	}
	switch p.State {
	case proof.Rejected: // put forward again
		if err := app.Store.MoveProof(ctx, p.ID, proof.Rejected, proof.Candidate, "", "", ""); err != nil {
			return err
		}
		p.State = proof.Candidate
	case proof.Admitted: // proven again on request
		if err := app.Store.MoveProof(ctx, p.ID, proof.Admitted, proof.Revalidating, "", "", ""); err != nil {
			return err
		}
		p.State = proof.Revalidating
	case proof.Retired, proof.Superseded:
		return fmt.Errorf("%s is %s and stays so", pos[0], p.State)
	}
	rule := app.Cfg.Proof.Rule()
	fmt.Fprintf(app.Out, "proving %s on suite %s (%d tasks), model %s\n", pos[0], suite.Name, len(suite.Tasks), env.Model)
	opts := agent.EvalOptions{Options: agent.Options{Mode: *mode, Pin: *model, NoPlugins: true}, Only: *only}
	test, runErr := agent.Admit(ctx, app.deps(nil, nil), suite, opts, agent.AdmitRun{Env: env, Fresh: *fresh}, text, rule, func(pr proof.Pair) {
		fmt.Fprintf(app.Out, "  %-28s without %-5s with %-5s %s  llr %+.3f\n", pr.Task, passWord(pr.Baseline), passWord(pr.Candidate), cost.Format(pr.CostUSD), pr.LLR)
	})
	if runErr != nil {
		// nothing was decided: the artifact stays where it was
		return runErr
	}
	verdict, err := json.Marshal(test)
	if err != nil {
		return err
	}
	envJSON, err := proof.CanonicalValue(env)
	if err != nil {
		return err
	}
	to := proof.Rejected
	switch {
	case test.Decision == proof.Admit:
		to = proof.Admitted
	case p.State == proof.Revalidating:
		to = proof.Retired // it held once and does not hold now
	}
	if err := app.Store.MoveProof(ctx, p.ID, p.State, to, env.ID(), string(envJSON), string(verdict)); err != nil {
		return err
	}
	fmt.Fprint(app.Out, "\n"+test.Explain())
	fmt.Fprintf(app.Out, "%s is now %s (spent %s)\n", pos[0], to, cost.Format(test.CostUSD))
	if to == proof.Admitted && !app.Cfg.Proof.Enabled {
		fmt.Fprintln(app.Out, "note: proof is off in the configuration, so unproven lessons are used as well")
	}
	if to != proof.Admitted {
		return exitError(1)
	}
	return nil
}

func passWord(ok bool) string {
	if ok {
		return "pass"
	}
	return "FAIL"
}

// proofCheck sets aside every admitted artifact whose proof no longer
// stands: the model changed, or the artifact is gone or reads differently.
func proofCheck(ctx context.Context, app *App, ws, model string) error {
	now, err := proofEnv(app, ws, model, "")
	if err != nil {
		return err
	}
	held, changes, err := agent.CheckProofs(ctx, app.Store, app.Dir, ws, &now, app.Cfg.Proof.Watched())
	for _, c := range changes {
		if c.To == proof.Retired {
			fmt.Fprintf(app.Out, "%s retired: %s\n", c.Name, c.Why)
		} else {
			fmt.Fprintf(app.Out, "%s set aside for revalidation: %s\n", c.Name, c.Why)
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(app.Out, "%d admitted artifact(s) still stand, %d set aside\n", held, len(changes))
	if len(changes) > 0 {
		fmt.Fprintln(app.Out, "prove them again with `kite proof admit <ref> --suite <suite.yaml>`, or decide yourself with `kite proof approve <ref>`")
	}
	return nil
}
