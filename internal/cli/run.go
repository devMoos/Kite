package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/ui"
)

func init() {
	register(command{name: "run", summary: "run a task to completion", usage: `run "<task>" [--mode auto|fast|smart|max|cheap|local] [--permission read-only|ask|workspace-write|full]
          [--model <alias>] [--budget <usd>] [--workspace <dir>] [--yes] [--no-verify] [--foresight off|risky|all] [--json] [-v]`, run: cmdRun})
	register(command{name: "resume", summary: "continue a session (latest in this directory by default)", usage: `resume [session-id] ["<message>"] [run flags]`, run: cmdResume})
}

type runFlags struct {
	mode, permission, model, workspace, foresight       string
	budget                                              float64
	yes, noVerify, jsonOut, verbose, noPlugins, offPeak bool
}

func addRunFlags(fs *flag.FlagSet, f *runFlags) {
	fs.StringVar(&f.mode, "mode", "", "router mode: auto, fast, smart, max, cheap, local")
	fs.StringVar(&f.permission, "permission", "", "permission mode: read-only, ask, workspace-write, full")
	fs.StringVar(&f.permission, "p", "", "shorthand for --permission")
	fs.StringVar(&f.model, "model", "", "pin a model alias (see `kite models`)")
	fs.StringVar(&f.workspace, "workspace", "", "workspace directory (default: current directory)")
	fs.StringVar(&f.workspace, "w", "", "shorthand for --workspace")
	fs.StringVar(&f.foresight, "foresight", "", "world-model prediction before actions: off, risky, all")
	fs.Float64Var(&f.budget, "budget", 0, "per-task budget in USD (default from config)")
	fs.BoolVar(&f.yes, "yes", false, "approve every 'ask' decision automatically (denies still apply)")
	fs.BoolVar(&f.noVerify, "no-verify", false, "skip automatic verification")
	fs.BoolVar(&f.noPlugins, "no-plugins", false, "do not start MCP plugins")
	fs.BoolVar(&f.offPeak, "off-peak", false, "wait for the next off-peak price window before running (models with off_peak prices)")
	fs.BoolVar(&f.jsonOut, "json", false, "print events as JSON lines")
	fs.BoolVar(&f.verbose, "v", false, "verbose output (tool output, diffs, routing, states)")
}

func (f *runFlags) validate() error {
	if f.mode != "" && !contains(config.Modes, f.mode) {
		return fmt.Errorf("--mode must be one of %v", config.Modes)
	}
	if f.permission != "" && config.PermissionRank(f.permission) < 0 {
		return fmt.Errorf("--permission must be one of %v", config.Permissions)
	}
	if f.foresight != "" && !contains([]string{"off", "risky", "all"}, f.foresight) {
		return fmt.Errorf("--foresight must be off, risky or all")
	}
	return nil
}

func (f *runFlags) options() agent.Options {
	return agent.Options{Mode: f.mode, Pin: f.model, BudgetUSD: f.budget, NoVerify: f.noVerify, Foresight: f.foresight, NoPlugins: f.noPlugins, OffPeak: f.offPeak}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func cmdRun(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var f runFlags
	addRunFlags(fs, &f)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if err := f.validate(); err != nil {
		return err
	}
	task := strings.TrimSpace(strings.Join(pos, " "))
	if task == "" || task == "-" {
		// read the task from stdin (pipe-friendly: `cat issue.md | kite run`)
		data, err := readAllStdin()
		if err != nil || strings.TrimSpace(data) == "" {
			return fmt.Errorf("usage: kite run \"<task>\"")
		}
		task = data
	}
	ws := f.workspace
	if ws == "" {
		ws = cwd()
	}
	r := ui.NewRenderer(f.verbose, f.jsonOut)
	approver := &ui.TerminalApprover{In: bufio.NewReader(os.Stdin), Renderer: r, AutoApprove: f.yes}
	var ap agent.Approver = approver
	if !isTerminal(os.Stdin) && !f.yes {
		ap = nil // non-interactive: "ask" becomes deny
	}
	a, err := agent.New(ctx, app.deps(ap, r.Handle), ws, f.permission, f.options())
	if err != nil {
		return err
	}
	defer a.Close()
	return runTask(ctx, a, r, task)
}

func runTask(ctx context.Context, a *agent.Agent, r *ui.Renderer, task string) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
			fmt.Fprintln(os.Stderr, "\ncancelling… (press Ctrl+C again to quit immediately)")
			cancel()
			select {
			case <-sig:
				os.Exit(130)
			case <-runCtx.Done():
			}
		case <-runCtx.Done():
		}
	}()
	res, err := a.Run(runCtx, task)
	r.Finish(res)
	if res != nil && res.State == agent.StateDone {
		return nil
	}
	if err != nil && res == nil {
		return err
	}
	if res != nil && res.State == agent.StateUnverified {
		return exitError(2) // ended, but nothing checked the result
	}
	return exitError(1)
}

func cmdResume(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	var f runFlags
	addRunFlags(fs, &f)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if err := f.validate(); err != nil {
		return err
	}
	var sess *store.Session
	msg := ""
	if len(pos) > 0 {
		if s, err := app.Store.GetSession(ctx, pos[0]); err == nil {
			sess = s
			pos = pos[1:]
		}
	}
	if sess == nil {
		ws := f.workspace
		if ws == "" {
			ws = cwd()
		}
		w, err := resolveWorkspace(ws)
		if err != nil {
			return err
		}
		sess, err = app.Store.LatestSession(ctx, w)
		if err != nil {
			return fmt.Errorf("no session to resume in %s (see `kite sessions`)", w)
		}
	}
	msg = strings.TrimSpace(strings.Join(pos, " "))
	r := ui.NewRenderer(f.verbose, f.jsonOut)
	approver := &ui.TerminalApprover{In: bufio.NewReader(os.Stdin), Renderer: r, AutoApprove: f.yes}
	a, err := agent.Resume(ctx, app.deps(approver, r.Handle), sess.ID, f.options())
	if err != nil {
		return err
	}
	defer a.Close()
	c := ui.C()
	fmt.Printf("%sresumed %s — %s (%s, %s spent)%s\n", c.Dim(), sess.ID, sess.Title, sess.Status, cost.Format(sess.CostUSD), c.Reset())
	if msg != "" {
		return runTask(ctx, a, r, msg)
	}
	return repl(ctx, app, a, r, approver)
}

func cmdInteractive(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("kite", flag.ContinueOnError)
	var f runFlags
	addRunFlags(fs, &f)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := f.validate(); err != nil {
		return err
	}
	ws := f.workspace
	if ws == "" {
		ws = cwd()
	}
	r := ui.NewRenderer(f.verbose, f.jsonOut)
	approver := &ui.TerminalApprover{In: bufio.NewReader(os.Stdin), Renderer: r, AutoApprove: f.yes}
	a, err := agent.New(ctx, app.deps(approver, r.Handle), ws, f.permission, f.options())
	if err != nil {
		return err
	}
	defer a.Close()
	c := ui.C()
	mode := f.mode
	if mode == "" {
		mode = app.Cfg.DefaultMode
	}
	fmt.Printf("%s◆ Kite%s  %s\n%s  mode %s · permission %s · /help for commands · Ctrl+D to exit%s\n",
		c.Bold(), c.Reset(), a.Workspace(), c.Dim(), mode, a.Engine().Mode(), c.Reset())
	return repl(ctx, app, a, r, approver)
}

func repl(ctx context.Context, app *App, a *agent.Agent, r *ui.Renderer, approver *ui.TerminalApprover) error {
	in := approver.In
	c := ui.C()
	for {
		fmt.Printf("\n%s›%s ", c.Cyan(), c.Reset())
		line, err := in.ReadString('\n')
		if err != nil {
			fmt.Println()
			return nil
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "/") {
			if quit := slash(ctx, app, a, line); quit {
				return nil
			}
			continue
		}
		_ = runTask(ctx, a, r, line)
	}
}

func slash(ctx context.Context, app *App, a *agent.Agent, line string) (quit bool) {
	fields := strings.Fields(line)
	switch fields[0] {
	case "/exit", "/quit", "/q":
		return true
	case "/help":
		fmt.Println(`  /diff          show changes made in this session
  /undo          revert files changed in this session
  /cost          cost of this session
  /mode <mode>   switch router mode (auto, fast, smart, max, cheap, local)
  /tools         list available tools
  /memory        show project memory
  /session       show session id
  /exit          quit`)
	case "/diff":
		changes := a.Changes()
		if len(changes) == 0 {
			fmt.Println("no changes")
		}
		for _, ch := range changes {
			ui.PrintDiff(os.Stdout, ch.Diff)
		}
	case "/undo":
		if err := a.Undo(); err != nil {
			fmt.Println("undo failed:", err)
		} else {
			fmt.Println("reverted all file changes made in this session")
		}
	case "/cost":
		_ = printCost(ctx, app, a.Session().ID, 0)
	case "/mode":
		if len(fields) < 2 || !contains(config.Modes, fields[1]) {
			fmt.Printf("usage: /mode %s\n", strings.Join(config.Modes, "|"))
			return false
		}
		a.SetMode(fields[1])
		fmt.Println("mode:", fields[1])
	case "/tools":
		fmt.Println(strings.Join(a.ToolNames(), ", "))
	case "/memory":
		_ = listMemory(ctx, app, a.Workspace())
	case "/session":
		fmt.Println(a.Session().ID)
	default:
		fmt.Println("unknown command; /help lists commands")
	}
	return false
}

func readAllStdin() (string, error) {
	if isTerminal(os.Stdin) {
		return "", nil
	}
	var sb strings.Builder
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		sb.WriteString(sc.Text())
		sb.WriteByte('\n')
	}
	return sb.String(), sc.Err()
}
