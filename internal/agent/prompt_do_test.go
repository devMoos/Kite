package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// A skill added between two tasks of one session is in the second task's
// system prompt, and also when the session is resumed.
func TestSkillAddedBetweenTasksReachesThePrompt(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	var system string
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		system = req.Messages[0].Content
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	deps := Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}
	opts := Options{NoVerify: true, NoCompile: true, Foresight: "off"}
	a, err := New(ctx, deps, ws, "full", opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	if strings.Contains(system, "release-notes") {
		t.Fatal("the skill is listed before it exists")
	}
	addSkill := func(name string) {
		file := filepath.Join(ws, ".kite", "skills", name, "SKILL.md")
		_ = os.MkdirAll(filepath.Dir(file), 0o755)
		if err := os.WriteFile(file, []byte("---\nname: "+name+"\ndescription: added later\n---\nsteps\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	addSkill("release-notes")
	if _, err := a.Run(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, "- release-notes: added later") {
		t.Fatalf("a skill added between tasks is not in the prompt:\n%s", system)
	}
	addSkill("changelog")
	b, err := Resume(ctx, deps, a.sess.ID, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Run(ctx, "third"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, "- changelog: added later") {
		t.Fatalf("a skill added before a resume is not in the prompt:\n%s", system)
	}
}
