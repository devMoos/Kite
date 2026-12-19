package skills

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A project's SKILL.md that is a link to a file outside the project is not
// read: a cloned repository cannot put the user's files into the prompt.
func TestSkillLinkOutOfTheWorkspaceIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	ws, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("---\ndescription: OUTSIDE\n---\nprivate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"leak": secret, "fine": ""} {
		dir := filepath.Join(ProjectDir(ws), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "SKILL.md")
		if target == "" {
			_ = os.WriteFile(file, []byte("---\ndescription: inside\n---\nsteps\n"), 0o644)
		} else if err := os.Symlink(target, file); err != nil {
			t.Fatal(err)
		}
	}
	found := map[string]Skill{}
	for _, s := range Load(ws, "") {
		found[s.Name] = s
	}
	if s, ok := found["leak"]; ok {
		t.Fatalf("a skill linked out of the workspace was loaded: %+v", s)
	}
	if s, ok := found["fine"]; !ok || s.Description != "inside" {
		t.Fatalf("the project's own skill: %+v", s)
	}
	leak := Skill{Name: "leak", Source: "project", Path: filepath.Join(ProjectDir(ws), "leak", "SKILL.md"), workspace: ws}
	if body, err := Body(leak); err == nil {
		t.Fatalf("the linked file was read: %q", body)
	}
}
