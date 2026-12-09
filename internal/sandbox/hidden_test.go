package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file inside the workspace can be hidden; the workspace itself and the
// directories above it never are.
func TestHiddenInsideTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws, err := NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(ws.Root, ".env")
	e := &Executor{Workspace: ws, Hidden: []string{env, ws.Root, filepath.Dir(ws.Root)}}
	dirs, files := e.hidden()
	if len(files) != 1 || files[0] != env {
		t.Fatalf("hidden files: %q", files)
	}
	for _, d := range dirs {
		if d == ws.Root || d == filepath.Dir(ws.Root) {
			t.Fatalf("the workspace or its parent would be hidden: %q", dirs)
		}
	}
	// the sandbox-exec profile names it
	if prof := e.seatbeltProfile(); !strings.Contains(prof, "(deny file-read* file-write* (literal ") || !strings.Contains(prof, ".env") {
		t.Fatalf("the file is not in the profile:\n%s", prof)
	}
}
