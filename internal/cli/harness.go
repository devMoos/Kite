package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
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
	// how the run must go, whatever the task: a call that keeps failing is
	// not sent again, and a denial is not tried twice
	for _, must := range []string{"max_repeats:0", "max_denied_again:0"} {
		kind, _, _ := strings.Cut(must, ":")
		have := false
		for _, c := range checks {
			have = have || strings.HasPrefix(c, kind+":")
		}
		if !have {
			checks = append(checks, must)
		}
	}
	path := filepath.Join(ws, ".kite", "evals", "regressions.yaml")
	const head = "# Tasks from real work, kept as tests. Added with `kite eval add <session>`.\n# A task with base_commit runs in a clone of the project at that commit: the\n# project as it was when the task went wrong, not as it is after the fix.\n"
	var doc yaml.Node
	suite := agent.EvalSuite{Name: "regressions"}
	existing, readErr := os.ReadFile(path)
	if readErr == nil {
		if err := yaml.Unmarshal(existing, &suite); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		// the file is kept as it is written, comments included
		if err := yaml.Unmarshal(existing, &doc); err != nil {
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
	// The task starts from the commit the project is at now. Added before
	// the fix, it keeps failing the way it did until the agent does better;
	// a copy of the project as it is on the day the suite runs would pass
	// as soon as a person had fixed the bug.
	added := agent.EvalTask{Name: n, Task: task, Workspace: "../..", Checks: checks, Permission: sess.Permission}
	base := ""
	if out, err := exec.CommandContext(ctx, "git", "-C", ws, "rev-parse", "HEAD").Output(); err == nil {
		base = strings.TrimSpace(string(out))
		added.BaseCommit = base
	}
	var data []byte
	if readErr != nil {
		suite.Tasks = append(suite.Tasks, added)
		body, err := yaml.Marshal(&suite)
		if err != nil {
			return err
		}
		data = append([]byte(head), body...)
	} else {
		// append the task to the list that is there, leaving the rest alone
		var node yaml.Node
		if err := node.Encode(&added); err != nil {
			return err
		}
		tasks := suiteTasksNode(&doc)
		if tasks == nil {
			return fmt.Errorf("%s has no list of tasks to add to", path)
		}
		tasks.Content = append(tasks.Content, &node)
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(4)
		if err := enc.Encode(&doc); err != nil {
			return err
		}
		_ = enc.Close()
		data = buf.Bytes()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(app.Out, "added %s to %s (%d task(s))\n  graded by: %s\n", n, path, len(suite.Tasks)+btoi(readErr == nil), strings.Join(checks, " ; "))
	if base != "" {
		short := base
		if len(short) > 12 {
			short = short[:12]
		}
		fmt.Fprintf(app.Out, "  starts from: commit %s (the project as it is now)\n", short)
	} else {
		fmt.Fprintf(app.Out, "  starts from: a copy of the project as it is when the suite runs (not a git repository, so no commit to pin)\n")
	}
	fmt.Fprintf(app.Out, "run it with: kite eval %s\n", filepath.ToSlash(filepath.Join(".kite", "evals", "regressions.yaml")))
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// suiteTasksNode finds the list under "tasks" in a suite document, adding
// an empty one when the suite has none yet.
func suiteTasksNode(doc *yaml.Node) *yaml.Node {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "tasks" {
			if root.Content[i+1].Kind != yaml.SequenceNode {
				return nil
			}
			return root.Content[i+1]
		}
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tasks"}, seq)
	return seq
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ", ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
