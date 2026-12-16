package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/skills"
	"github.com/devmoos/kite/internal/store"
)

func init() {
	register(command{name: "proof", summary: "make what the agent learned earn its place: prove a lesson or a skill on a task suite",
		usage: "proof [list] | proof admit <lesson:id|skill:name> --suite <suite.yaml> [--model alias] [--mode m] [--only name] | proof show <ref> | proof check [--model alias] | proof retire <ref>", run: cmdProof})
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
	case "retire":
		if len(args) != 2 {
			return errors.New("usage: kite proof retire <lesson:id|skill:name>")
		}
		p, _, err := proofOf(ctx, app, ws, args[1])
		if err != nil {
			return err
		}
		if p == nil {
			return fmt.Errorf("%s was never put forward", args[1])
		}
		if err := app.Store.MoveProof(ctx, p.ID, p.State, proof.Retired, "", "", ""); err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "%s:%s retired\n", p.Kind, p.Ref)
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (list, admit, show, check, retire)", args[0])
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
	switch kind {
	case store.ProofLesson:
		id, err := strconv.ParseInt(ref, 10, 64)
		if err != nil {
			return "", false, fmt.Errorf("a lesson is named by its number (kite memory list): %q", ref)
		}
		all, err := app.Store.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
		if err != nil {
			return "", false, err
		}
		for _, m := range all {
			if m.ID == id {
				return m.Content, true, nil
			}
		}
		return "", false, nil
	case store.ProofSkill:
		for _, sk := range skills.Load(ws, app.Dir) {
			if sk.Name == ref {
				body, err := skills.Body(sk)
				return body, err == nil, err
			}
		}
		return "", false, nil
	}
	return "", false, fmt.Errorf("name it lesson:<id> or skill:<name>, not %q", kind+":"+ref)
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
func proofEnv(cfg *config.Config, alias, suiteHash string) (proof.Env, error) {
	if alias == "" {
		if tier := cfg.Tiers["standard"]; len(tier) > 0 {
			alias = tier[0]
		}
	}
	m, ok := cfg.Models[alias]
	if !ok {
		return proof.Env{}, fmt.Errorf("no model %q in the configuration (name one with --model)", alias)
	}
	return proof.Env{ModelProvider: m.Provider, Model: m.ID, Suite: suiteHash}, nil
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
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *suitePath == "" {
		return errors.New("usage: kite proof admit <lesson:id|skill:name> --suite <suite.yaml> [--model alias] [--mode m] [--only name]")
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
	env, err := proofEnv(app.Cfg, *model, proof.Hash(raw))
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
	test, runErr := agent.Admit(ctx, app.deps(nil, nil), suite, opts, text, rule, func(pr proof.Pair) {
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
	now, err := proofEnv(app.Cfg, model, "")
	if err != nil {
		return err
	}
	all, err := app.Store.ListProofs(ctx, ws)
	if err != nil {
		return err
	}
	held, aside := 0, 0
	for _, p := range all {
		if p.State != proof.Admitted {
			continue
		}
		name := p.Kind + ":" + p.Ref
		text, found, err := artifactText(ctx, app, ws, p.Kind, p.Ref)
		if err != nil {
			return err
		}
		if !found {
			if err := app.Store.MoveProof(ctx, p.ID, proof.Admitted, proof.Retired, "", "", ""); err != nil {
				return err
			}
			fmt.Fprintf(app.Out, "%s retired: it no longer exists\n", name)
			aside++
			continue
		}
		var was proof.Env
		_ = json.Unmarshal([]byte(p.Env), &was)
		why := ""
		switch {
		case proof.Hash([]byte(text)) != p.ContentHash:
			why = "its text changed since it was proven"
		case !was.SameModel(now):
			why = fmt.Sprintf("it was proven with %s, runs now use %s", was.Model, now.Model)
		}
		if why == "" {
			held++
			continue
		}
		if err := app.Store.MoveProof(ctx, p.ID, proof.Admitted, proof.Revalidating, "", "", ""); err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "%s set aside for revalidation: %s\n", name, why)
		aside++
	}
	fmt.Fprintf(app.Out, "%d admitted artifact(s) still stand, %d set aside\n", held, aside)
	if aside > 0 {
		fmt.Fprintln(app.Out, "prove them again with `kite proof admit <ref> --suite <suite.yaml>`")
	}
	return nil
}
