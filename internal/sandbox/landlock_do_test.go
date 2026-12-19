//go:build linux

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Under Landlock, a protected file inside a workspace the command only reads
// cannot be read; the rest of the workspace can.
func TestLandlockHidesProtectedFilesOfAReadOnlyWorkspace(t *testing.T) {
	isolationOrSkip(t, IsolationLandlock)
	ws, err := NewWorkspace(homeDir(t, ".kite-ll-ws-"))
	if err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(ws.Root, ".env")
	if err := os.WriteFile(env, []byte("TOKEN=marker-env-7731\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Root, "main.go"), []byte("package main // visible\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, Hidden: []string{env}, WorkspaceReadOnly: true}
	if res := isolated(t, IsolationLandlock, e, "cat .env"); strings.Contains(res.Output, "marker-env-7731") {
		t.Fatalf("a protected file was read: %q", res.Output)
	}
	e = &Executor{Workspace: ws, Hidden: []string{env}, WorkspaceReadOnly: true}
	if res := isolated(t, IsolationLandlock, e, "cat main.go"); !strings.Contains(res.Output, "visible") {
		t.Fatalf("the rest of the workspace cannot be read: %+v", res)
	}
}
