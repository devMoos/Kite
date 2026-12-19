package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/tools"
)

// A plugin runs under the same isolation as commands: it cannot read a hidden
// place (Kite's own directory, where the vault key is), cannot write outside
// the workspace, and has the network only when its manifest asks for it.
// Where the mechanism is missing the test skips; CI sets
// KITE_REQUIRE_ISOLATION=1 so that a skip there is a failure.
func TestPluginsRunIsolated(t *testing.T) {
	modes := map[string][]string{"linux": {sandbox.IsolationBwrap, sandbox.IsolationLandlock}, "darwin": {sandbox.IsolationSeatbelt}}[runtime.GOOS]
	if modes == nil {
		t.Skip("bubblewrap, Landlock and sandbox-exec are Linux and macOS mechanisms")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { pluginIsolationHolds(t, mode) })
	}
}

func pluginIsolationHolds(t *testing.T, mode string) {
	if _, err := sandbox.ResolveIsolation(mode); err != nil {
		if os.Getenv("KITE_REQUIRE_ISOLATION") == "1" {
			t.Fatalf("%s isolation is required here but does not work: %v", mode, err)
		}
		t.Skipf("%s isolation is not available: %v", mode, err)
	}
	// under the home directory: the temp directory is writable or replaced
	// under every isolation, so "outside the workspace" must be elsewhere
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	dir := func(pattern string) string {
		d, err := os.MkdirTemp(home, pattern)
		if err != nil {
			t.Skipf("cannot create a directory under the home directory: %v", err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		return d
	}
	ws, err := sandbox.NewWorkspace(dir(".kite-plug-ws-"))
	if err != nil {
		t.Fatal(err)
	}
	kiteDir, outside := dir(".kite-plug-home-"), dir(".kite-plug-out-")
	if err := os.WriteFile(filepath.Join(kiteDir, "master.key"), []byte("marker-master-key-7731"), 0o600); err != nil {
		t.Fatal(err)
	}
	// the fake server is this test binary; it has to be somewhere the
	// isolated process can see, and the temp directory is not
	self, _ := os.Executable()
	exe := filepath.Join(ws.Root, "fake-mcp")
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := os.OpenFile(exe, os.O_WRONLY|os.O_CREATE, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	src.Close()
	dst.Close()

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

	man := func(name string, perms ...string) *Manifest {
		return &Manifest{Name: name, Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, Permissions: perms,
			Env: map[string]string{"KITE_FAKE_MCP": "1"}}
	}
	open := man("open")
	open.Isolation = "none"
	iso := &Isolation{Mode: mode, Hidden: []string{kiteDir}, AllowUnisolated: true}
	// what an app must never change, even with the write permission
	for _, d := range []string{".git/hooks", ".kite", "src"} {
		if err := os.MkdirAll(filepath.Join(ws.Root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(ws.Root, ".kite", "project.yaml")
	if err := os.WriteFile(project, []byte("verify: go test ./...\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := StartBackgroundIn(iso, []*Manifest{man("offline"), man("online", "network"), man("writer", "write"), open}, ws, func(string) (string, bool) { return "", false }, 30*time.Second, nil)
	defer mgr.Close()
	if !mgr.WaitReady(60*time.Second) || len(mgr.Errors) > 0 {
		t.Fatalf("plugins did not start under %s: %v %+v", mode, mgr.Errors, mgr.Statuses())
	}
	byName := map[string]tools.Tool{}
	for _, tl := range mgr.Tools() {
		byName[tl.Name()] = tl
	}
	ask := func(plugin, text string) string {
		t.Helper()
		arg, _ := json.Marshal(map[string]string{"text": text})
		out, err := byName["mcp__"+plugin+"__echo"].Run(context.Background(), nil, arg)
		if err != nil {
			t.Fatalf("%s %q: %v", plugin, text, err)
		}
		return out
	}
	key := filepath.Join(kiteDir, "master.key")

	// the vault key is out of reach
	if out := ask("offline", "read:"+key); strings.Contains(out, "marker-master-key-7731") {
		t.Errorf("an isolated plugin read the master key: %q", out)
	}
	// nothing outside the workspace can be written, the workspace can
	ask("offline", "write:"+filepath.Join(outside, "leak.txt"))
	if _, err := os.Stat(filepath.Join(outside, "leak.txt")); err == nil {
		t.Error("an isolated plugin wrote outside the workspace")
	}
	// the workspace is read-only without the write permission
	ask("offline", "write:"+filepath.Join(ws.Root, "src", "made.txt"))
	if _, err := os.Stat(filepath.Join(ws.Root, "src", "made.txt")); err == nil {
		t.Error("a plugin without the write permission wrote in the workspace")
	}
	// with it, files can be changed
	if out := ask("writer", "write:"+filepath.Join(ws.Root, "src", "made.txt")); !strings.Contains(out, "WROTE") {
		t.Errorf("a plugin with the write permission cannot write in its workspace: %q", out)
	}
	// but not what git runs later outside any isolation, nor the project's
	// own Kite settings
	hook := filepath.Join(ws.Root, ".git", "hooks", "pre-commit")
	ask("writer", "write:"+hook)
	if _, err := os.Stat(hook); err == nil {
		t.Error("a plugin created a git hook")
	}
	ask("writer", "write:"+filepath.Join(ws.Root, ".git", "config"))
	if _, err := os.Stat(filepath.Join(ws.Root, ".git", "config")); err == nil {
		t.Error("a plugin wrote the git configuration")
	}
	ask("writer", "write:"+project)
	if b, _ := os.ReadFile(project); string(b) != "verify: go test ./...\n" {
		t.Errorf("a plugin changed .kite/project.yaml: %q", b)
	}
	// a plugin that opted out is as before
	if out := ask("open", "read:"+key); !strings.Contains(out, "marker-master-key-7731") {
		t.Errorf("isolation: none still hides files: %q", out)
	}
	// the network only with the permission
	if !sandbox.RestrictsNetwork(mode) {
		t.Logf("%s does not restrict the network on this kernel", mode)
		return
	}
	addr := ln.Addr().String()
	if out := ask("offline", "dial:"+addr); !strings.Contains(out, "BLOCKED") {
		t.Errorf("a plugin without the network permission reached the network: %q", out)
	}
	if out := ask("online", "dial:"+addr); !strings.Contains(out, "CONNECTED") {
		t.Errorf("a plugin with the network permission has no network: %q", out)
	}
}

// Under whatever isolation "auto" gives on this machine, a plugin still
// starts and answers. This is the mode Kite itself uses.
func TestPluginStartsUnderAutoIsolation(t *testing.T) {
	ws, err := sandbox.NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	exe := filepath.Join(ws.Root, "fake-mcp"+filepath.Ext(self))
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, data, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := sandbox.ResolveIsolation(sandbox.IsolationAuto)
	if err != nil {
		t.Fatal(err)
	}
	man := &Manifest{Name: "auto", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, Env: map[string]string{"KITE_FAKE_MCP": "1"}}
	mgr := StartBackgroundIn(&Isolation{Mode: sandbox.IsolationAuto, Hidden: []string{t.TempDir()}}, []*Manifest{man}, ws,
		func(string) (string, bool) { return "", false }, 30*time.Second, nil)
	defer mgr.Close()
	if !mgr.WaitReady(60*time.Second) || len(mgr.Errors) > 0 {
		t.Fatalf("the plugin did not start under %s isolation: %v", plan.Mode, mgr.Errors)
	}
	var echo tools.Tool
	for _, tl := range mgr.Tools() {
		if tl.Name() == "mcp__auto__echo" {
			echo = tl
		}
	}
	if echo == nil {
		t.Fatal("the plugin offers no echo tool")
	}
	out, err := echo.Run(context.Background(), nil, json.RawMessage(`{"text":"hi"}`))
	if err != nil || !strings.Contains(out, "echo: hi") {
		t.Fatalf("a call under %s isolation: %q %v", plan.Mode, out, err)
	}
	t.Logf("isolation here: %s", plan.Mode)
}
