package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinSkillIsThereAndCanBeReplaced(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	var bot *Skill
	for _, s := range Load(ws, home) {
		if s.Name == "securitybot" {
			s := s
			bot = &s
		}
	}
	if bot == nil || bot.Source != SourceBuiltin || bot.Description == "" {
		t.Fatalf("securitybot is not offered in a project with no skill files: %+v", bot)
	}
	body, err := Body(*bot)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"You are SecurityBot, a senior application-security engineer.", "### Coverage matrix", "| 14 | Deployment defaults |",
		"Do not modify the audited repository.", "Mask any real secret you find: at most four characters plus the location.", "the ledger is honest."} {
		if !strings.Contains(body, want) {
			t.Errorf("the built-in prompt lost %q", want)
		}
	}
	if strings.HasPrefix(body, "---") {
		t.Error("the front matter leaked into the instructions")
	}

	// a project skill of the same name wins, and the built-in is not listed twice
	dir := filepath.Join(ProjectDir(ws), "securitybot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\ndescription: ours\n---\nOur own review rules.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range Load(ws, home) {
		if s.Name != "securitybot" {
			continue
		}
		n++
		if s.Source != "project" {
			t.Fatalf("the project skill did not replace the built-in one: %+v", s)
		}
		if body, _ := Body(s); body != "Our own review rules." {
			t.Fatalf("wrong body: %q", body)
		}
	}
	if n != 1 {
		t.Fatalf("securitybot listed %d times", n)
	}
}
