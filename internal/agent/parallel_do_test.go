package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Under container isolation a writer's copy is made inside the workspace,
// the only part of the host its machine sees; copies of the workspace and
// git leave it out. Elsewhere it stays in the system's temp directory.
func TestWriterCopyIsInsideTheWorkspaceInAMachine(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.go"), []byte("package a"), 0o644)
	dir, err := writerDir(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, filepath.Join(root, ".kite", "tmp")+string(filepath.Separator)) {
		t.Fatalf("a writer's copy outside the workspace: %s", dir)
	}
	if ig, _ := os.ReadFile(filepath.Join(root, ".kite", "tmp", ".gitignore")); strings.TrimSpace(string(ig)) != "*" {
		t.Fatalf("git would see the copies: %q", ig)
	}
	snap, err := copyTree(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	for p := range snap {
		if strings.HasPrefix(p, ".kite/tmp") {
			t.Fatalf("the copy holds writers' copies: %s", p)
		}
	}
	if _, ok := snap["a.go"]; !ok {
		t.Fatalf("the copy misses the project: %v", snap)
	}
	other, err := writerDir(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(other)
	if strings.HasPrefix(other, root) {
		t.Fatalf("outside a machine the copy is in the workspace: %s", other)
	}
}
