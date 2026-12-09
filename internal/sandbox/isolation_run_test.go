package sandbox

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests start real commands under the isolation of the machine they run
// on. Where the mechanism is missing they skip; CI sets
// KITE_REQUIRE_ISOLATION=1 so that a skip there is a failure.

func isolationOrSkip(t *testing.T, mode string) {
	t.Helper()
	if err := probe(mode); err != nil {
		if os.Getenv("KITE_REQUIRE_ISOLATION") == "1" {
			t.Fatalf("%s isolation is required here but does not work: %v", mode, err)
		}
		t.Skipf("%s isolation is not available: %v", mode, err)
	}
}

// homeDir makes a directory under the real home directory: the temp directory
// is writable (or replaced) under every isolation, so "outside the workspace"
// has to be somewhere else.
func homeDir(t *testing.T, pattern string) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	dir, err := os.MkdirTemp(home, pattern)
	if err != nil {
		t.Skipf("cannot create a directory under the home directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func isolated(t *testing.T, mode string, e *Executor, command string) *Result {
	t.Helper()
	e.Isolation, e.Timeout, e.MaxOutput = mode, time.Minute, 8000
	res, err := e.Run(context.Background(), command, 0)
	if err != nil {
		t.Fatalf("%q: %v", command, err)
	}
	return res
}

func TestPosixIsolationHoldsForARealCommand(t *testing.T) {
	modes := map[string][]string{"linux": {IsolationBwrap, IsolationLandlock}, "darwin": {IsolationSeatbelt}}[runtime.GOOS]
	if modes == nil {
		t.Skip("bubblewrap, Landlock and sandbox-exec are Linux and macOS mechanisms")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { posixIsolationHolds(t, mode) })
	}
}

func posixIsolationHolds(t *testing.T, mode string) {
	isolationOrSkip(t, mode)
	plan := IsolationPlan{Mode: mode}
	ws, err := NewWorkspace(homeDir(t, ".kite-iso-ws-"))
	if err != nil {
		t.Fatal(err)
	}
	outside := homeDir(t, ".kite-iso-out-")
	secrets := homeDir(t, ".kite-iso-secret-")
	if err := os.WriteFile(filepath.Join(secrets, "key"), []byte("marker-credential-5521\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Root, "locked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	e := func() *Executor {
		return &Executor{Workspace: ws, Hidden: []string{secrets}, ReadOnly: []string{filepath.Join(ws.Root, "locked.txt")}}
	}

	// the workspace is writable
	if res := isolated(t, mode, e(), "echo inside > made.txt && cat made.txt"); res.ExitCode != 0 || !strings.Contains(res.Output, "inside") {
		t.Fatalf("a command cannot work in its own workspace: %+v", res)
	}
	// nothing outside it is
	isolated(t, mode, e(), "echo leak > "+shQuote(filepath.Join(outside, "leak.txt")))
	if _, err := os.Stat(filepath.Join(outside, "leak.txt")); err == nil {
		t.Error("a command wrote outside the workspace")
	}
	// credentials cannot be read
	if res := isolated(t, mode, e(), "cat "+shQuote(filepath.Join(secrets, "key"))); strings.Contains(res.Output, "marker-credential-5521") {
		t.Errorf("a command read a hidden directory: %q", res.Output)
	}
	// the rest of the system is still there to read and run
	if res := isolated(t, mode, e(), "ls /usr > /dev/null && head -c 1 /etc/passwd > /dev/null && echo READABLE"); !strings.Contains(res.Output, "READABLE") {
		t.Errorf("a command cannot read the system it runs on: %+v", res)
	}
	// a path marked read-only inside the workspace stays as it was (Landlock
	// cannot take a right away inside a tree it allows)
	if plan.EnforcesReadOnly() {
		isolated(t, mode, e(), "echo changed > locked.txt; rm -f locked.txt")
		if b, err := os.ReadFile(filepath.Join(ws.Root, "locked.txt")); err != nil || string(b) != "original\n" {
			t.Errorf("a read-only path was changed: %q %v", b, err)
		}
	}
	if !restrictsNetwork(mode) {
		t.Logf("%s does not restrict the network on this kernel", mode)
		return
	}
	// no network unless it was allowed
	probeNet := "(exec 3<>/dev/tcp/127.0.0.1/" + port + ") 2>/dev/null && echo CONNECTED || echo BLOCKED"
	if res := isolated(t, mode, e(), probeNet); !strings.Contains(res.Output, "BLOCKED") {
		t.Errorf("the network is reachable though it was not allowed: %q", res.Output)
	}
	open := e()
	open.AllowNetwork = true
	if res := isolated(t, mode, open, probeNet); !strings.Contains(res.Output, "CONNECTED") {
		t.Errorf("the network is closed though it was allowed: %q", res.Output)
	}
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func TestWindowsJobAndLowIntegrity(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("job objects and integrity levels are Windows mechanisms")
	}
	ws, err := NewWorkspace(homeDir(t, "kite-iso-ws-"))
	if err != nil {
		t.Fatal(err)
	}
	outside := homeDir(t, "kite-iso-out-")
	psq := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

	// job: what a command leaves running ends with it
	res := isolated(t, IsolationJob, &Executor{Workspace: ws},
		"$p = Start-Process -FilePath ping -ArgumentList '-n','120','127.0.0.1' -WindowStyle Hidden -PassThru; Write-Output ('PID=' + $p.Id)")
	i := strings.Index(res.Output, "PID=")
	if i < 0 {
		t.Fatalf("the command did not start its child: %+v", res)
	}
	pid := strings.TrimSpace(strings.SplitN(res.Output[i+4:], "\n", 2)[0])
	alive := true
	for n := 0; n < 40 && alive; n++ {
		time.Sleep(250 * time.Millisecond)
		out := isolated(t, IsolationNone, &Executor{Workspace: ws}, "if (Get-Process -Id "+pid+" -ErrorAction SilentlyContinue) { 'ALIVE' } else { 'GONE' }")
		alive = !strings.Contains(out.Output, "GONE")
	}
	if alive {
		t.Errorf("process %s outlived the command that started it", pid)
	}

	// strict: the workspace is writable, the rest of the user's files is not
	if res := isolated(t, IsolationStrict, &Executor{Workspace: ws}, "Set-Content -Path made.txt -Value inside; Get-Content made.txt"); !strings.Contains(res.Output, "inside") {
		t.Fatalf("a command cannot work in its own workspace under strict: %+v", res)
	}
	isolated(t, IsolationStrict, &Executor{Workspace: ws}, "Set-Content -Path "+psq(filepath.Join(outside, "leak.txt"))+" -Value leak")
	if _, err := os.Stat(filepath.Join(outside, "leak.txt")); err == nil {
		t.Error("a low-integrity command wrote outside the workspace")
	}
}

// The exit code of a program reaches Kite through every shell.
func TestExitCodeSurvivesTheShell(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := "exit 3"
	if runtime.GOOS == "windows" {
		cmd = "cmd /c exit 3"
	}
	res := isolated(t, IsolationNone, &Executor{Workspace: ws}, cmd)
	if res.ExitCode != 3 {
		t.Fatalf("exit code %d, want 3 (shell %s)", res.ExitCode, res.Shell)
	}
}
