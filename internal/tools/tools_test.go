package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/sandbox"
)

func TestFileTools(t *testing.T) {
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	env := &Env{WS: ws, Changes: NewChangeTracker(ws), Plan: &Plan{}, MaxOutput: 10000}
	ctx := context.Background()
	run := func(tool Tool, args any) (string, error) {
		b, _ := json.Marshal(args)
		return tool.Run(ctx, env, b)
	}
	if _, err := run(writeFile{}, map[string]string{"path": "src/a.go", "content": "package a\n\nfunc A() int { return 1 }\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(editFile{}, map[string]string{"path": "src/a.go", "old_string": "return 1", "new_string": "return 2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(editFile{}, map[string]string{"path": "src/a.go", "old_string": "missing", "new_string": "x"}); err == nil {
		t.Fatal("edit of missing text must fail")
	}
	out, _ := run(readFile{}, map[string]string{"path": "src/a.go"})
	if !strings.Contains(out, "return 2") || !strings.Contains(out, "    3\t") {
		t.Fatalf("read: %q", out)
	}
	out, _ = run(search{}, map[string]string{"pattern": "func A"})
	if !strings.Contains(out, "src/a.go:3:") {
		t.Fatalf("search: %q", out)
	}
	out, _ = run(listFiles{}, map[string]any{})
	if !strings.Contains(out, "src/a.go") {
		t.Fatalf("list: %q", out)
	}
	ch := env.Changes.Changes()
	if len(ch) != 1 || !ch[0].Created || !strings.Contains(ch[0].Diff, "+func A() int { return 2 }") {
		t.Fatalf("changes: %+v", ch)
	}
	if err := env.Changes.Undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "src/a.go")); !os.IsNotExist(err) {
		t.Fatal("undo did not remove created file")
	}
}
