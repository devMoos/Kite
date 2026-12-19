package sandbox

import (
	"errors"
	"strings"
	"testing"
)

// stubBoxNetwork stands in for Docker making the machines' network.
func stubBoxNetwork(t *testing.T, err error) {
	t.Helper()
	old := ensureBoxNetwork
	ensureBoxNetwork = func() error { return err }
	boxNetMu.Lock()
	boxNetOK = false
	boxNetMu.Unlock()
	t.Cleanup(func() {
		ensureBoxNetwork = old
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
