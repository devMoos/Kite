package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// A short question is planned without verification; when its answer writes
// a file, the run verifies the change before it ends done.
func TestChatRunThatWritesIsVerified(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if len(toolMessages(req)) == 0 {
			return "", []llm.ToolCall{call("w1", "write_file", map[string]any{"path": "note.txt", "content": "hi\n"})}
		}
		return "Wrote it.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, ".kite"), 0o755)
	if err := os.WriteFile(filepath.Join(ws, ".kite", "project.yaml"), []byte("verify:\n  - \"echo checked > verify.marker\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "full", Options{NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	res, err := a.Run(ctx, "what does this function return?")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "verify.marker")); err != nil {
		t.Fatalf("the change was not verified (state %s): %v", res.State, err)
	}
	if res.State != StateDone || !res.Verified {
		t.Fatalf("state %s, verified %v", res.State, res.Verified)
	}
}
