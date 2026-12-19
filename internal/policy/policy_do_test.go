package policy

import (
	"os"
	"path/filepath"
	"testing"
)

// "Always" for one file in .kite reaches that file only: not a skill next
// to it, not the project file spelled in other case.
func TestGrantOnNotesDoesNotUnlockSkills(t *testing.T) {
	e, root := newEngine(t, WorkspaceWrite)
	_ = os.MkdirAll(filepath.Join(root, ".kite", "skills", "x"), 0o755)
	w := func(rel string) Action {
		return Action{Kind: KindWrite, Paths: []string{filepath.Join(root, filepath.FromSlash(rel))}}
	}
	notes := w(".kite/notes.md")
	if v := e.Evaluate(notes); v.Decision != Allow {
		// a plain file in .kite is allowed; grant it anyway, as a person might
		e.Grant(notes)
	}
	e.Grant(notes)
	for _, rel := range []string{".kite/skills/x/SKILL.md", ".kite/Project.yaml", ".kite/project.yaml", ".KITE/project.yaml", ".kite/hooks.yaml", ".kite/mcp.json", ".kite/memory.md", "KITE.md", "kite.md"} {
		if v := e.Evaluate(w(rel)); v.Decision != Ask {
			t.Errorf("%s after a grant on .kite/notes.md: %s %s", rel, v.Decision, v.Reason)
		}
	}
}

// Writing a skill needs a person, as writing the project file does, also
// through the shell.
func TestWritingASkillAsks(t *testing.T) {
	e, root := newEngine(t, WorkspaceWrite)
	if v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(root, ".kite", "skills", "deploy", "SKILL.md")}}); v.Decision != Ask {
		t.Fatalf("write a skill: %s %s", v.Decision, v.Reason)
	}
	for _, cmd := range []string{"echo x > .kite/skills/deploy/SKILL.md", "cp a .kite/hooks.yaml", "tee KITE.md"} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Ask {
			t.Errorf("%s: %s %s", cmd, v.Decision, v.Reason)
		}
	}
	if v := e.Evaluate(Action{Kind: KindExec, Command: "cat .kite/skills/deploy/SKILL.md"}); v.Decision == Ask {
		t.Errorf("reading a skill asks: %s", v.Reason)
	}
}
