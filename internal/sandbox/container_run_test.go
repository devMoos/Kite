package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real commands in a real machine. It needs Docker and the kite-box image,
// so it runs only where KITE_TEST_CONTAINER=1 says both are there.
func TestMachineRunsCommands(t *testing.T) {
	if os.Getenv("KITE_TEST_CONTAINER") != "1" {
		t.Skip("set KITE_TEST_CONTAINER=1 on a machine with Docker and the kite-box image")
	}
	dir, err := os.MkdirTemp(os.Getenv("KITE_TEST_CONTAINER_DIR"), "kite-box-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, Isolation: IsolationContainer, Box: "test-" + filepath.Base(dir), AllowNetwork: true, MaxOutput: 64 << 10}
	name := e.boxName()
	defer RemoveBox(name)
	ctx := context.Background()
	run := func(command string, timeout time.Duration) *Result {
		t.Helper()
		res, err := e.Run(ctx, command, timeout)
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		return res
	}

	// the machine is not this computer, and the workspace is at its own path
	res := run("hostname; pwd; echo made > note.txt; id -u", time.Minute)
	host, _ := os.Hostname()
	if res.ExitCode != 0 || !strings.Contains(res.Output, name) || strings.Contains(res.Output, host+"\n") || !strings.Contains(res.Output, ws.Root) {
		t.Fatalf("first command: %d %q", res.ExitCode, res.Output)
	}
	// the file is in the workspace and belongs to the user Kite runs as
	st, err := os.Stat(filepath.Join(ws.Root, "note.txt"))
	if err != nil {
		t.Fatalf("the file did not reach the workspace: %v", err)
	}
	_ = st
	if err := os.WriteFile(filepath.Join(ws.Root, "note.txt"), []byte("changed outside\n"), 0o644); err != nil {
		t.Fatalf("Kite cannot change a file a command made: %v", err)
	}
	// the rest of this computer is not there: a file next to the workspace
	// exists here and not in the machine
	outside := dir + ".outside"
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)
	if res := run("test -e "+outside+" && echo SEEN || echo hidden", time.Minute); !strings.Contains(res.Output, "hidden") {
		t.Fatalf("the machine sees files outside the workspace: %q", res.Output)
	}
	// sudo works inside, and what it installs stays in the machine
	if res := run("sudo -n id -u && sudo -n sh -c 'echo tool > /usr/local/share/kite-test' && cat /usr/local/share/kite-test", time.Minute); res.ExitCode != 0 || !strings.Contains(res.Output, "0\n") || !strings.Contains(res.Output, "tool") {
		t.Fatalf("sudo: %d %q", res.ExitCode, res.Output)
	}
	if _, err := os.Stat("/usr/local/share/kite-test"); err == nil {
		t.Fatal("a file written in the machine is on this computer")
	}
	// exit codes come back
	if res := run("exit 7", time.Minute); res.ExitCode != 7 {
		t.Fatalf("exit code: %d %q", res.ExitCode, res.Output)
	}
	// a secret handed to one command arrives, and is not in the arguments
	out, err := e.RunArgv(ctx, []string{"sh", "-c", "echo got-$KITE_TEST_TOKEN"}, time.Minute, "KITE_TEST_TOKEN=s3cret")
	if err != nil || !strings.Contains(out.Output, "got-s3cret") {
		t.Fatalf("environment: %v %+v", err, out)
	}
	// a command that runs too long is ended inside the machine as well
	start := time.Now()
	res = run("sleep 300 & sleep 300", 3*time.Second)
	if !res.TimedOut || time.Since(start) > 40*time.Second {
		t.Fatalf("timeout: %+v after %s", res, time.Since(start))
	}
	time.Sleep(time.Second)
	if res := run("pgrep -c sleep || true", time.Minute); !strings.HasPrefix(strings.TrimSpace(res.Output), "1") {
		// the machine's own "sleep infinity" is the one that may remain
		t.Fatalf("processes of the ended command are still running: %q", res.Output)
	}
	// a second session has a machine of its own
	other := &Executor{Workspace: ws, Isolation: IsolationContainer, Box: "test-other-" + filepath.Base(dir), AllowNetwork: false}
	defer RemoveBox(other.boxName())
	res2, err := other.Run(ctx, "cat /usr/local/share/kite-test 2>&1; ls /sys/class/net", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res2.Output, "tool") {
		t.Fatalf("one session sees what another installed: %q", res2.Output)
	}
	if strings.Contains(res2.Output, "eth0") {
		t.Fatalf("a session without the network has one: %q", res2.Output)
	}
	// the permission changes and the machine follows: it is not left on the
	// network it was made with
	online := &Executor{Workspace: ws, Isolation: IsolationContainer, Box: other.Box, AllowNetwork: true}
	if res, err := online.Run(ctx, "ls /sys/class/net", time.Minute); err != nil || !strings.Contains(res.Output, "eth") {
		t.Fatalf("a machine given the network has none: %v %+v", err, res)
	}
	if res, err := online.Run(ctx, "sudo -n true && echo root-ok; sudo -n mknod /tmp/kite-node b 7 0 2>&1 || echo no-node", time.Minute); err != nil || !strings.Contains(res.Output, "root-ok") || !strings.Contains(res.Output, "no-node") {
		t.Fatalf("root in the machine: %v %+v", err, res)
	}
	offline := &Executor{Workspace: ws, Isolation: IsolationContainer, Box: other.Box, AllowNetwork: false}
	if res, err := offline.Run(ctx, "ls /sys/class/net", time.Minute); err != nil || strings.Contains(res.Output, "eth") {
		t.Fatalf("a machine that lost the network kept it: %v %+v", err, res)
	}
	// a stopped machine wakes with what was installed
	if _, err := boxDo(time.Minute, "stop", "-t", "2", name); err != nil {
		t.Fatal(err)
	}
	boxMu.Lock()
	delete(boxSeen, name)
	boxMu.Unlock()
	if res := run("cat /usr/local/share/kite-test", time.Minute); !strings.Contains(res.Output, "tool") {
		t.Fatalf("after waking: %q", res.Output)
	}

	// what a person can do with the machine: see it, put it to sleep, wake it
	if st, _ := BoxState(name); st != "running" {
		t.Fatalf("state of a machine in use: %q", st)
	}
	if n := BoxMemory(name); n <= 0 {
		t.Fatalf("memory of a running machine: %d", n)
	}
	listed := func() (found, running bool) {
		for _, b := range Boxes() {
			if b.Name == name {
				return true, b.Running
			}
		}
		return false, false
	}
	if found, running := listed(); !found || !running {
		t.Fatalf("the machine is not listed as running: %v %v", found, running)
	}
	if err := StopBox(name); err != nil {
		t.Fatal(err)
	}
	if st, _ := BoxState(name); st != "asleep" {
		t.Fatalf("state after sleep: %q", st)
	}
	if found, running := listed(); !found || running {
		t.Fatalf("a sleeping machine is listed wrongly: %v %v", found, running)
	}
	if err := StartBox(name); err != nil {
		t.Fatal(err)
	}
	if st, _ := BoxState(name); st != "running" {
		t.Fatalf("state after waking: %q", st)
	}
	// a reset gives a fresh machine: what was installed is gone, the workspace is not
	RemoveBox(name)
	if st, _ := BoxState(name); st != "none" {
		t.Fatalf("state after a reset: %q", st)
	}
	if res := run("cat /usr/local/share/kite-test 2>&1; ls", time.Minute); strings.Contains(res.Output, "tool") {
		t.Fatalf("a fresh machine has what the old one installed: %q", res.Output)
	}
}
