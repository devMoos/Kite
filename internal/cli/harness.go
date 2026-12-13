package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/harness"
	"github.com/devmoos/kite/internal/ui"
)

func init() {
	register(command{name: "harness", summary: "show which layers of the agent harness are in place in this project",
		usage: "harness [--json] | harness init", run: cmdHarness})
}

// harnessInput gathers what the report needs beyond the project's files.
func harnessInput(ctx context.Context, app *App, ws string) harness.Input {
	in := harness.Input{Workspace: ws, KiteDir: app.Dir, Config: app.Cfg, Memories: -1, Tasks: -1}
	if app.Vault != nil {
		if conns, err := connect.NewStore(app.Vault).List(); err == nil {
			for _, c := range conns {
				in.Connections = append(in.Connections, c.Name)
			}
		}
	}
	if app.Store != nil {
		if mems, err := app.Store.ListMemories(ctx, ws, nil, 1000); err == nil {
			in.Memories = len(mems)
		}
	}
	return in
}

func cmdHarness(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("harness", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	ws := cwd()
	if len(pos) > 0 {
		if pos[0] != "init" || len(pos) > 1 {
			return errors.New("usage: kite harness [--json] | kite harness init")
		}
		files, err := harness.Setup(ws)
		if err != nil {
			return err
		}
		for _, f := range files {
			state := "kept   "
			if f.Created {
				state = "created"
			}
			fmt.Fprintf(app.Out, "  %s  %-34s %s\n", state, f.Path, f.What)
		}
		fmt.Fprintln(app.Out, "\nFill in KITE.md, then start a task with: kite run \"@superagent <task>\"")
		fmt.Fprintln(app.Out, "Measure it with:                          kite eval .kite/evals/superagent.yaml")
		return nil
	}
	rep := harness.Check(harnessInput(ctx, app, ws))
	if *asJSON {
		enc := json.NewEncoder(app.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	c := ui.C()
	fmt.Fprintf(app.Out, "Harness of %s\n\n", ws)
	for _, l := range rep.Layers {
		mark := c.Green() + "✔" + c.Reset()
		switch l.Status {
		case harness.Partial:
			mark = c.Yellow() + "~" + c.Reset()
		case harness.Missing:
			mark = c.Yellow() + "!" + c.Reset()
		}
		fmt.Fprintf(app.Out, "%s %-20s %s\n", mark, l.Name, l.Found)
		if l.Next != "" {
			fmt.Fprintf(app.Out, "  %-20s → %s\n", "", l.Next)
		}
	}
	fmt.Fprintf(app.Out, "\n%d ready, %d can be stronger, %d missing of %d layers.", rep.Ready, rep.Partial, rep.Missing, len(rep.Layers))
	if rep.Missing > 0 {
		fmt.Fprint(app.Out, " `kite harness init` writes the files a project needs.")
	}
	fmt.Fprintln(app.Out)
	return nil
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// cmdEvalAdd saves a task that ran as a test: the same task, graded by the
// project's own checks, in .kite/evals/regressions.yaml. A failure in real
// work then stays a test the agent has to pass from now on.
func cmdEvalAdd(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("eval add", flag.ContinueOnError)
	name := fs.String("name", "", "name of the eval task (default: from the task)")
	var checks multiFlag
	fs.Var(&checks, "check", "a check that grades the result (repeatable); default: the project's verify commands")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kite eval add <session> [--name n] [--check \"command:go test ./...\"]")
	}
	sess, err := app.Store.GetSession(ctx, pos[0])
	if err != nil {
		return fmt.Errorf("session %s: %w", pos[0], err)
	}
	task := sess.Title
	if evs, err := app.Store.ListEvents(ctx, sess.ID, 0, 50); err == nil {
		for _, e := range evs {
			var d struct {
				Task string `json:"task"`
			}
			if e.Type == "session" && json.Unmarshal(e.Data, &d) == nil && d.Task != "" {
				task = d.Task
				break
			}
		}
	}
	if strings.TrimSpace(task) == "" {
		return errors.New("that session has no task text")
	}
	ws := sess.Workspace
	if len(checks) == 0 {
		project, _ := config.LoadProject(ws)
		verify := config.DetectVerify(ws)
		if project != nil && len(project.Verify) > 0 {
			verify = project.Verify
		}
		for _, v := range verify {
			checks = append(checks, "command:"+v)
		}
	}
	if len(checks) == 0 {
		return errors.New("the project has no verify command to grade with; give one with --check \"command:<command>\"")
	}
	path := filepath.Join(ws, ".kite", "evals", "regressions.yaml")
	suite := agent.EvalSuite{Name: "regressions"}
	if data, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(data, &suite); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	n := *name
	if n == "" {
		n = strings.Trim(slugRE.ReplaceAllString(strings.ToLower(truncate(task, 40)), "-"), "-")
	}
	if n == "" {
		n = sess.ID
	}
	for _, t := range suite.Tasks {
		if t.Name == n {
			return fmt.Errorf("%s already has a task named %s; choose another with --name", path, n)
		}
	}
	// the task runs in a copy of the project as it is when the suite runs
	suite.Tasks = append(suite.Tasks, agent.EvalTask{Name: n, Task: task, Workspace: "../..", Checks: checks, Permission: sess.Permission})
	data, err := yaml.Marshal(&suite)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	head := "# Tasks from real work, kept as tests. Added with `kite eval add <session>`.\n# Each runs in a copy of the project as it is now and is graded by the checks.\n"
	if err := os.WriteFile(path, append([]byte(head), data...), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(app.Out, "added %s to %s (%d task(s))\n  graded by: %s\nrun it with: kite eval %s\n", n, path, len(suite.Tasks), strings.Join(checks, " ; "), filepath.ToSlash(filepath.Join(".kite", "evals", "regressions.yaml")))
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ", ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
