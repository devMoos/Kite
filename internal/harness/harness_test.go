package harness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
)

func layer(t *testing.T, rep Report, id string) Layer {
	t.Helper()
	for _, l := range rep.Layers {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("no layer %s", id)
	return Layer{}
}

// An empty folder lacks what only a project can give, and the report says
// what to do about each. After Setup, with a test command written down,
// those layers are in place.
func TestCheckAndSetup(t *testing.T) {
	ws := t.TempDir()
	in := Input{Workspace: ws, KiteDir: t.TempDir(), Config: config.Default(), Memories: -1, Tasks: -1}
	rep := Check(in)
	if len(rep.Layers) != 17 || rep.Ready+rep.Partial+rep.Missing != 17 {
		t.Fatalf("%d layers, %d+%d+%d", len(rep.Layers), rep.Ready, rep.Partial, rep.Missing)
	}
	seen := map[string]bool{}
	for _, l := range rep.Layers {
		if seen[l.ID] || l.Name == "" || l.Purpose == "" || l.Found == "" {
			t.Errorf("layer %+v", l)
		}
		seen[l.ID] = true
		if (l.Status == Ready) != (l.Next == "") {
			t.Errorf("%s is %s with next step %q", l.ID, l.Status, l.Next)
		}
	}
	for _, id := range []string{"rules", "verify", "sensors", "evals"} {
		if l := layer(t, rep, id); l.Status != Missing {
			t.Errorf("%s in an empty folder is %s", id, l.Status)
		}
	}
	// what Kite brings and a check confirms is ready
	for _, id := range []string{"context", "subagents", "failures"} {
		if l := layer(t, rep, id); l.Status != Ready {
			t.Errorf("%s is %s", id, l.Status)
		}
	}
	// what the project has not taken up is not: no template for a task, no
	// role for its tasks, no check a verifier could be given, layers missing
	for _, id := range []string{"prompt", "role", "multi", "harness"} {
		if l := layer(t, rep, id); l.Status != Partial {
			t.Errorf("%s in an empty folder is %s: %s", id, l.Status, l.Found)
		}
	}
	// a setting that switches a layer off shows
	off := in
	off.Config = config.Default()
	off.Config.Agent.CompactAtFrac, off.Config.Agent.MaxRepairs = 0, 0
	for _, id := range []string{"context", "failures"} {
		if l := layer(t, Check(off), id); l.Status != Partial {
			t.Errorf("%s with its setting off is %s", id, l.Status)
		}
	}

	// a Go project, set up
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module x\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := Setup(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !f.Created {
			t.Errorf("%s was not created in a new project", f.Path)
		}
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(f.Path))); err != nil {
			t.Errorf("%s: %v", f.Path, err)
		}
	}
	if len(files) != 6 {
		t.Errorf("%d files written, want 6: %+v", len(files), files)
	}
	rules, _ := os.ReadFile(filepath.Join(ws, "KITE.md"))
	if !strings.Contains(string(rules), "go test") {
		t.Errorf("KITE.md does not name the project's test command:\n%s", rules)
	}
	rep = Check(in)
	for _, id := range []string{"rules", "verify", "evals", "prompt", "multi", "harness"} {
		if l := layer(t, rep, id); l.Status != Ready {
			t.Errorf("%s after setup is %s: %s", id, l.Status, l.Found)
		}
	}
	// the role is ready once the project names the agent its tasks run as
	if l := layer(t, rep, "role"); l.Status != Partial {
		t.Errorf("role without an agent for the project is %s", l.Status)
	}
	yml := filepath.Join(ws, ".kite", "project.yaml")
	was, _ := os.ReadFile(yml)
	for agent, want := range map[string]string{"superagent": Ready, "nobody": Partial} {
		if err := os.WriteFile(yml, append([]byte("agent: "+agent+"\n"), was...), 0o644); err != nil {
			t.Fatal(err)
		}
		if l := layer(t, Check(in), "role"); l.Status != want {
			t.Errorf("role with agent %s is %s: %s", agent, l.Status, l.Found)
		}
	}
	if err := os.WriteFile(yml, was, 0o644); err != nil {
		t.Fatal(err)
	}
	if l := layer(t, rep, "evals"); !strings.Contains(l.Found, ".kite/evals/superagent.yaml") {
		t.Errorf("evals: %s", l.Found)
	}

	// what is there is never changed
	if err := os.WriteFile(filepath.Join(ws, "KITE.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err = Setup(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Created {
			t.Errorf("%s was written over", f.Path)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "KITE.md")); string(got) != "mine\n" {
		t.Errorf("KITE.md was changed: %s", got)
	}
}

// The other rule files count, and so do what Check is told from outside.
func TestCheckReadsWhatIsThere(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("rules\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(ws, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, ".kite", "skills", "release"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".kite", "skills", "release", "SKILL.md"), []byte("---\nname: release\ndescription: Prepare a release.\n---\nSteps.\n"), 0o644)
	cfg := config.Default()
	cfg.Policy.Permission = "full"
	cfg.Telemetry.TracesTo = "https://collector.example:4318/v1/traces"
	in := Input{Workspace: ws, KiteDir: t.TempDir(), Config: cfg, Connections: []string{"github"}, Memories: 3, Tasks: 2}
	// a repository alone does not carry the state of a task to a new session
	if l := layer(t, Check(in), "state"); l.Status != Partial {
		t.Errorf("state with a repository and no progress file is %s", l.Status)
	}
	_ = os.WriteFile(filepath.Join(ws, ".kite", "progress.md"), []byte("# Task\n"), 0o644)
	rep := Check(in)
	for id, want := range map[string]string{"rules": Ready, "state": Ready, "skills": Ready, "tools": Ready, "memory": Ready, "observe": Ready, "governance": Partial} {
		if l := layer(t, rep, id); l.Status != want {
			t.Errorf("%s is %s, want %s: %s", id, l.Status, want, l.Found)
		}
	}
	if l := layer(t, rep, "rules"); !strings.Contains(l.Found, "CLAUDE.md") {
		t.Errorf("rules: %s", l.Found)
	}
	if l := layer(t, rep, "evals"); !strings.Contains(l.Next, "kite eval add") {
		t.Errorf("evals next step: %s", l.Next)
	}
}

// The suite Setup writes is one kite eval can load.
func TestKitSuiteParses(t *testing.T) {
	data, err := kit.ReadFile("kit/superagent.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: superagent", "state:unverified,failed", "max_steps:", "max_denials:0", "@superagent"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the suite lacks %q", want)
		}
	}
}

// Setup refuses a workspace that is a file, keeps a file that is there, and
// writes through a link only when it stays inside the workspace.
func TestSetupStaysInTheWorkspace(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(file); !errors.Is(err, ErrNotFolder) {
		t.Errorf("a file as the workspace: %v", err)
	}
	if _, err := Setup(filepath.Join(t.TempDir(), "nothing")); !errors.Is(err, ErrNotFolder) {
		t.Errorf("a missing workspace: %v", err)
	}

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "KITE.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(ws); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "KITE.md")); string(data) != "mine" {
		t.Errorf("a file that was there was changed: %q", data)
	}

	// .kite as a link to a folder inside the workspace: written through
	inside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(inside, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(inside, "shared"), filepath.Join(inside, ".kite")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if _, err := Setup(inside); err != nil {
		t.Fatalf("a .kite linked inside the workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inside, "shared", "progress.md")); err != nil {
		t.Error(err)
	}
	// .kite as a link out of the workspace: refused, nothing written there
	out, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(out, ".kite")); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(out); !errors.Is(err, config.ErrOutsideWorkspace) {
		t.Errorf("a .kite linked out of the workspace: %v", err)
	}
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Errorf("%d files were written outside the workspace", len(left))
	}
}
