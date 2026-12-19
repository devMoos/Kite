package policy

import (
	"path/filepath"
	"testing"
)

// "Always" for one file in .kite does not reach the file that says how the
// project's work is checked.
func TestGrantInKiteDirDoesNotReachTheProjectFile(t *testing.T) {
	e, root := newEngine(t, WorkspaceWrite)
	note := Action{Kind: KindWrite, Paths: []string{filepath.Join(root, ".kite", "notes.md")}}
	project := Action{Kind: KindWrite, Paths: []string{filepath.Join(root, ".kite", "project.yaml")}}
	if v := e.Evaluate(project); v.Decision != Ask {
		t.Fatalf("the project file before any grant: %v", v)
	}
	e.Grant(note)
	if v := e.Evaluate(project); v.Decision != Ask {
		t.Fatalf("a grant for a neighbour opened the project file: %v", v)
	}
	// approved by name, it is approved
	e.Grant(project)
	if v := e.Evaluate(project); v.Decision != Allow {
		t.Fatalf("the project file after its own grant: %v", v)
	}
}

// An agent that works read-only does not change files through the shell
// either, whatever the permission of the run.
func TestReadOnlyAgentDoesNotWriteThroughTheShell(t *testing.T) {
	for _, mode := range []string{WorkspaceWrite, Full} {
		e, _ := newEngine(t, mode)
		e.NoWrites("@reviewer")
		for _, cmd := range []string{"echo x > a.txt", "rm a.txt", "sed -i s/a/b/ a.txt", "git commit -m x", "cp a b", "go test ./... > out.log"} {
			if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Deny {
				t.Errorf("%s: %q was not refused: %v", mode, cmd, v)
			}
		}
		for _, cmd := range []string{"go test -run . ./...", "git status", "ls", "go vet ./... 2>/dev/null"} {
			if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision == Deny {
				t.Errorf("%s: %q was refused: %v", mode, cmd, v)
			}
		}
		e.NoWrites("")
		if v := e.Evaluate(Action{Kind: KindExec, Command: "rm a.txt"}); mode == Full && v.Decision != Allow {
			t.Errorf("after the agent's task: %v", v)
		}
	}
}
