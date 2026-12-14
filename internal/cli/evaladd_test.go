package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// A task saved as a test is pinned to the commit the project is at, so it
// still starts from the broken state after the bug is fixed; it carries
// checks on how the run goes; and adding a second task keeps what a person
// wrote in the file.
func TestEvalAddPinsTheCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ws := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", ws, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("calc.txt", "broken\n")
	git("add", ".")
	git("commit", "-q", "-m", "broken")
	broken := git("rev-parse", "HEAD")

	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	var out bytes.Buffer
	app := &App{Dir: t.TempDir(), Cfg: config.Default(), Store: st, Out: &out, Err: &out}
	session := func(task string) string {
		sess := &store.Session{Workspace: ws, Mode: "auto", Permission: "workspace-write", Title: task}
		if err := st.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AppendEvent(ctx, sess.ID, "session", map[string]any{"task": task}); err != nil {
			t.Fatal(err)
		}
		return sess.ID
	}
	if err := cmdEvalAdd(ctx, app, []string{session("fix calc"), "--name", "fix-calc", "--check", "file_contains:calc.txt::fixed"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ws, ".kite", "evals", "regressions.yaml")
	suite, err := agent.LoadEvalSuite(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(suite.Tasks) != 1 || suite.Tasks[0].BaseCommit != broken {
		t.Fatalf("the task is not pinned to %s: %+v", broken, suite.Tasks)
	}
	checks := strings.Join(suite.Tasks[0].Checks, " ")
	for _, want := range []string{"file_contains:calc.txt::fixed", "max_repeats:0", "max_denied_again:0"} {
		if !strings.Contains(checks, want) {
			t.Errorf("the checks lack %s: %s", want, checks)
		}
	}
	if !strings.Contains(out.String(), "starts from: commit "+broken[:12]) {
		t.Errorf("the output does not name the commit:\n%s", out.String())
	}

	// a person fixes the bug and notes something in the file
	write("calc.txt", "fixed\n")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(data, []byte("# reviewed by a person, keep this\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "fixed")

	// the saved task still starts from the broken project
	dir := t.TempDir()
	clone := filepath.Join(dir, "at")
	rep, err := agent.RunEval(ctx, agent.Deps{Config: config.Default(), Store: st}, suite, agent.EvalOptions{Options: agent.Options{Mode: "auto"}, Parallel: 1, Keep: true})
	if err == nil && len(rep.Results) == 1 && rep.Results[0].Workspace != "" {
		clone = rep.Results[0].Workspace
		defer os.RemoveAll(clone)
		if got, _ := os.ReadFile(filepath.Join(clone, "calc.txt")); strings.TrimSpace(string(got)) != "broken" {
			t.Errorf("the task started from %q, not from the broken project", got)
		}
	} else {
		t.Errorf("the suite did not run: %v %+v", err, rep)
	}

	// a second task: the first and the person's comment stay
	if err := cmdEvalAdd(ctx, app, []string{session("another failure"), "--name", "second", "--check", "file_exists:calc.txt"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	suite, err = agent.LoadEvalSuite(path)
	if err != nil {
		t.Fatalf("%v\n%s", err, after)
	}
	if len(suite.Tasks) != 2 || suite.Tasks[0].Name != "fix-calc" || suite.Tasks[0].BaseCommit != broken || suite.Tasks[1].Name != "second" || suite.Tasks[1].BaseCommit == broken {
		t.Errorf("the tasks after a second add: %+v", suite.Tasks)
	}
	if !strings.Contains(string(after), "# reviewed by a person, keep this") || !strings.Contains(string(after), "# Tasks from real work") {
		t.Errorf("comments were lost:\n%s", after)
	}
	if err := cmdEvalAdd(ctx, app, []string{session("x"), "--name", "second", "--check", "file_exists:calc.txt"}); err == nil {
		t.Error("a second task with the same name was added")
	}
}
