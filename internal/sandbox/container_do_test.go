package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubBoxNetwork stands in for Docker making the machines' network.
func stubBoxNetwork(t *testing.T, err error) {
	t.Helper()
	old, oldRoot := ensureBoxNetwork, isRoot
	ensureBoxNetwork = func() error { return err }
	isRoot = func() bool { return false } // no firewall rules on the test machine
	boxNetMu.Lock()
	boxNetOK = false
	boxNetMu.Unlock()
	t.Cleanup(func() {
		ensureBoxNetwork, isRoot = old, oldRoot
		boxNetMu.Lock()
		boxNetOK = false
		boxNetMu.Unlock()
	})
}

// Root in a machine keeps only what sudo apt-get needs, may give up sudo
// altogether, and can run in a user namespace.
func TestMachineDropsCapabilities(t *testing.T) {
	ws, _ := NewWorkspace(t.TempDir())
	stubBoxNetwork(t, nil)
	e := &Executor{Workspace: ws, Box: "s", BoxNoSudo: true, BoxUserNS: "keep-id"}
	args, err := e.boxCreateArgs("kite-s")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--cap-drop ALL", "--cap-add SETUID", "--cap-add CHOWN", "--security-opt no-new-privileges", "--userns keep-id"} {
		if !strings.Contains(joined, want) {
			t.Errorf("%q is not in: %s", want, joined)
		}
	}
	for _, bad := range []string{"NET_RAW", "MKNOD", "SYS_ADMIN", "NET_ADMIN"} {
		if strings.Contains(joined, "--cap-add "+bad) {
			t.Errorf("%s was given back", bad)
		}
	}
}

// When the machines' network cannot be made, a machine that should have a
// network is not made at all: the default bridge is no stand-in. The
// failure is not remembered, so the next try makes the network.
func TestMachineNetworkFailureIsAnError(t *testing.T) {
	ws, _ := NewWorkspace(t.TempDir())
	stubBoxNetwork(t, errors.New("permission denied"))
	e := &Executor{Workspace: ws, Box: "s", AllowNetwork: true}
	args, err := e.boxCreateArgs("kite-s")
	if err == nil || strings.Contains(strings.Join(args, " "), "bridge") {
		t.Fatalf("a machine was made without its network: %v %v", args, err)
	}
	ensureBoxNetwork = func() error { return nil }
	if args, err := e.boxCreateArgs("kite-s"); err != nil || !strings.Contains(strings.Join(args, " "), "--network "+BoxNetwork) {
		t.Fatalf("the failure was remembered: %v %v", args, err)
	}
}

// What is protected inside the workspace is laid over its mount: the
// project's checks and git's hooks and config read-only, hidden files empty.
func TestMachineMountsProtectedPathsReadOnly(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{".git/hooks", ".kite", "secrets"} {
		_ = os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	for _, f := range []string{".git/config", ".kite/project.yaml", ".env"} {
		_ = os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	ws, _ := NewWorkspace(root)
	stubBoxNetwork(t, nil)
	r := ws.Root
	e := &Executor{Workspace: ws, Box: "s", Hidden: []string{filepath.Join(r, ".env"), filepath.Join(r, "secrets")}, ReadOnly: []string{filepath.Join(r, "secrets")}}
	args, err := e.boxCreateArgs("kite-s")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-v " + filepath.Join(r, ".git/hooks") + ":" + filepath.Join(r, ".git/hooks") + ":ro",
		"-v " + filepath.Join(r, ".git/config") + ":" + filepath.Join(r, ".git/config") + ":ro",
		"-v " + filepath.Join(r, ".kite/project.yaml") + ":" + filepath.Join(r, ".kite/project.yaml") + ":ro",
		"-v /dev/null:" + filepath.Join(r, ".env") + ":ro",
		"--tmpfs " + filepath.Join(r, "secrets") + ":ro",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("%q is not in: %s", want, joined)
		}
	}
	// the overlays come after the workspace, so they win over it
	if strings.Index(joined, ":ro") < strings.Index(joined, "-v "+r+":"+r) {
		t.Error("an overlay comes before the workspace mount")
	}
}
