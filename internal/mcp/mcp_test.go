package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/tools"

	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
)

// TestMain doubles as a fake MCP server when KITE_FAKE_MCP is set.
func TestMain(m *testing.M) {
	if os.Getenv("KITE_FAKE_MCP") == "1" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

func fakeServer() {
	sc := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	fmt.Println("this line is not JSON and must be ignored")
	for sc.Scan() {
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil || msg.ID == nil {
			continue
		}
		var result any
		switch msg.Method {
		case "initialize":
			if ms, _ := strconv.Atoi(os.Getenv("KITE_FAKE_DELAY_MS")); ms > 0 {
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			if os.Getenv("KITE_FAKE_HANG") == "1" {
				// not "select {}": with nothing else running, the runtime
				// calls that a deadlock and exits instead of hanging
				time.Sleep(time.Hour)
			}
			proto := ProtocolVersion
			if v := os.Getenv("KITE_FAKE_PROTO"); v != "" {
				proto = v
			}
			result = map[string]any{"protocolVersion": proto, "serverInfo": map[string]any{"name": "fake", "version": "1"}, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "echo text", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
				map[string]any{"name": "drop_table", "description": "dangerous", "inputSchema": map[string]any{"type": "object"}},
			}}
		case "tools/call":
			var p struct {
				Name      string `json:"name"`
				Arguments struct {
					Text string `json:"text"`
				} `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if f := os.Getenv("KITE_FAKE_CRASH_ONCE"); f != "" {
				if _, err := os.Stat(f); err != nil {
					_ = os.WriteFile(f, []byte("x"), 0o644)
					os.Exit(7) // die mid-call, once
				}
			}
			if os.Getenv("KITE_FAKE_CALL_HANG") == "1" && p.Arguments.Text == "hang" {
				time.Sleep(time.Hour)
			}
			if os.Getenv("KITE_FAKE_CRASH_ALWAYS") == "1" {
				os.Exit(7)
			}
			// probes for the isolation test: what this process can reach
			if path, ok := strings.CutPrefix(p.Arguments.Text, "read:"); ok {
				if b, err := os.ReadFile(path); err != nil {
					p.Arguments.Text = "READ-FAILED"
				} else {
					p.Arguments.Text = "READ:" + string(b)
				}
			} else if path, ok := strings.CutPrefix(p.Arguments.Text, "write:"); ok {
				p.Arguments.Text = "WROTE"
				if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
					p.Arguments.Text = "WRITE-FAILED"
				}
			} else if addr, ok := strings.CutPrefix(p.Arguments.Text, "dial:"); ok {
				p.Arguments.Text = "BLOCKED"
				if c, err := net.DialTimeout("tcp", addr, 3*time.Second); err == nil {
					c.Close()
					p.Arguments.Text = "CONNECTED"
				}
			}
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo: " + p.Arguments.Text + " token=" + os.Getenv("FAKE_TOKEN")}}}
		default:
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "error": map[string]any{"code": -32601, "message": "nope"}})
			continue
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": result})
	}
}

func TestPluginLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KITE_FAKE_MCP", "1")
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	man := &Manifest{Name: "fake", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true,
		Env:           map[string]string{"FAKE_TOKEN": "secret:fake_token", "KITE_FAKE_MCP": "1"},
		Permissions:   []string{"secrets:fake_token"},
		ReadOnlyTools: []string{"echo"}}
	if err := man.Validate(); err != nil {
		t.Fatal(err)
	}
	mgr := StartAll(context.Background(), []*Manifest{man}, ws, func(n string) (string, bool) { return "tok123", n == "fake_token" })
	defer mgr.Close()
	if len(mgr.Errors) > 0 {
		t.Fatal(mgr.Errors)
	}
	ts := mgr.Tools()
	if len(ts) != 2 {
		t.Fatalf("tools: %d", len(ts))
	}
	var echo, drop = ts[0], ts[1]
	if echo.Name() != "mcp__fake__echo" {
		echo, drop = drop, echo
	}
	act, _ := echo.Action(nil, json.RawMessage(`{"text":"hi"}`))
	if act.Kind != policy.KindPlugin || !act.PluginReadOnly {
		t.Fatalf("echo action: %+v", act)
	}
	act2, _ := drop.Action(nil, nil)
	if act2.PluginReadOnly {
		t.Fatal("drop_table must not be read-only")
	}
	out, err := echo.Run(context.Background(), nil, json.RawMessage(`{"text":"hi"}`))
	if err != nil || out != "echo: hi token=tok123" {
		t.Fatalf("call: %q %v", out, err)
	}
}

func TestManifestValidation(t *testing.T) {
	m := &Manifest{Name: "x", Command: "c", Env: map[string]string{"T": "secret:undeclared"}}
	if m.Validate() == nil {
		t.Fatal("undeclared secret accepted")
	}
	if (&Manifest{Name: "../evil", Command: "c"}).Validate() == nil {
		t.Fatal("bad name accepted")
	}
	for name, cat := range Catalog {
		c := cat
		if err := c.Validate(); err != nil {
			t.Errorf("catalog %s: %v", name, err)
		}
	}
}

func TestPluginsStartInBackground(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	mk := func(name string, env map[string]string) *Manifest {
		env["KITE_FAKE_MCP"] = "1"
		return &Manifest{Name: name, Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, Env: env}
	}
	mans := []*Manifest{
		mk("quick", map[string]string{}),
		mk("slow", map[string]string{"KITE_FAKE_DELAY_MS": "900"}),
		mk("stuck", map[string]string{"KITE_FAKE_HANG": "1"}),
		{Name: "missing", Version: "1", Command: "/no/such/binary", Enabled: true},
		{Name: "off", Version: "1", Command: exe, Enabled: false},
	}
	var mu sync.Mutex
	seen := map[string][]string{}
	got := 0
	began := time.Now()
	mgr := StartBackground(mans, ws, func(string) (string, bool) { return "", false }, 2*time.Second, func(st Status, ts []tools.Tool) {
		mu.Lock()
		seen[st.Name] = append(seen[st.Name], st.State)
		got += len(ts)
		mu.Unlock()
	})
	defer mgr.Close()
	if d := time.Since(began); d > 200*time.Millisecond {
		t.Fatalf("StartBackground blocked for %s", d)
	}
	if mgr.WaitReady(400 * time.Millisecond) {
		t.Fatal("settled while slow and stuck plugins were still starting")
	}
	state := func() map[string]Status {
		out := map[string]Status{}
		for _, s := range mgr.Statuses() {
			out[s.Name] = s
		}
		return out
	}
	if st := state(); st["quick"].State != "ready" || st["quick"].Tools != 2 || st["slow"].State != "starting" || st["missing"].State != "failed" || len(st) != 4 {
		t.Fatalf("early states: %+v", st)
	}
	if n := len(mgr.Tools()); n != 2 {
		t.Fatalf("tools while starting: %d", n)
	}
	if !mgr.WaitReady(5 * time.Second) {
		t.Fatal("never settled")
	}
	if d := time.Since(began); d > 4*time.Second {
		t.Fatalf("a stuck plugin held things up for %s", d)
	}
	st := state()
	if st["slow"].State != "ready" || st["stuck"].State != "failed" || st["stuck"].Error != "plugin stuck did not start within 2s" {
		t.Fatalf("final states: %+v", st)
	}
	mu.Lock()
	defer mu.Unlock()
	if got != 4 || len(mgr.Tools()) != 4 {
		t.Fatalf("tools delivered: %d, held: %d", got, len(mgr.Tools()))
	}
	for name, want := range map[string]string{"quick": "ready", "slow": "ready", "stuck": "failed", "missing": "failed"} {
		s := seen[name]
		if len(s) != 2 || s[0] != "starting" || s[1] != want {
			t.Errorf("%s notifications: %v", name, s)
		}
	}
}

func TestCrashedPluginIsRestartedOnce(t *testing.T) {
	exe, _ := os.Executable()
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	marker := t.TempDir() + "/crashed"
	mans := []*Manifest{
		{Name: "flaky", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, Env: map[string]string{"KITE_FAKE_MCP": "1", "KITE_FAKE_CRASH_ONCE": marker}},
		{Name: "dead", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, Env: map[string]string{"KITE_FAKE_MCP": "1", "KITE_FAKE_CRASH_ALWAYS": "1"}},
	}
	mgr := StartBackground(mans, ws, func(string) (string, bool) { return "", false }, 5*time.Second, nil)
	defer mgr.Close()
	if !mgr.WaitReady(10*time.Second) || len(mgr.Errors) > 0 {
		t.Fatalf("start: %v", mgr.Errors)
	}
	byName := map[string]tools.Tool{}
	for _, tl := range mgr.Tools() {
		byName[tl.Name()] = tl
	}
	out, err := byName["mcp__flaky__echo"].Run(context.Background(), nil, json.RawMessage(`{"text":"again"}`))
	if err != nil || out != "echo: again token=" {
		t.Fatalf("call across a crash: %q %v", out, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the fake never crashed, so the restart was not exercised")
	}
	for i := 0; i < maxRestarts+2; i++ {
		if _, err = byName["mcp__dead__echo"].Run(context.Background(), nil, json.RawMessage(`{"text":"x"}`)); err == nil {
			t.Fatal("a plugin that always crashes returned a result")
		}
	}
	if !strings.Contains(err.Error(), "not running") {
		t.Fatalf("after the restart budget: %v", err)
	}
}

func TestLongToolNamesDoNotCollide(t *testing.T) {
	long := strings.Repeat("very_long_tool_name_", 4)
	a, b := toolName("server", long+"alpha"), toolName("server", long+"beta")
	if len(a) > 64 || len(b) > 64 {
		t.Fatalf("too long: %d %d", len(a), len(b))
	}
	if a == b {
		t.Fatalf("two different tools got the same name %q", a)
	}
	if toolName("server", long+"alpha") != a {
		t.Fatal("the name is not stable")
	}
	if got := toolName("gh", "list issues"); got != "mcp__gh__list_issues" {
		t.Fatalf("short names must not change: %q", got)
	}
}

// A tool call the server never answers ends at the manifest's call_timeout,
// with an error for the model, and the plugin stays usable.
func TestToolCallTimesOut(t *testing.T) {
	exe, _ := os.Executable()
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	man := &Manifest{Name: "slow", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true, CallTimeout: 1,
		Env: map[string]string{"KITE_FAKE_MCP": "1", "KITE_FAKE_CALL_HANG": "1"}}
	if err := man.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (&Manifest{Name: "x", Version: "1", Command: "x", CallTimeout: -1}).Validate(); err == nil {
		t.Fatal("a negative call_timeout was accepted")
	}
	mgr := StartBackground([]*Manifest{man}, ws, func(string) (string, bool) { return "", false }, 5*time.Second, nil)
	defer mgr.Close()
	if !mgr.WaitReady(10*time.Second) || len(mgr.Errors) > 0 {
		t.Fatalf("start: %v", mgr.Errors)
	}
	var echo tools.Tool
	for _, tl := range mgr.Tools() {
		if tl.Name() == "mcp__slow__echo" {
			echo = tl
		}
	}
	start := time.Now()
	_, err := echo.Run(context.Background(), nil, json.RawMessage(`{"text":"hang"}`))
	if err == nil || !strings.Contains(err.Error(), "did not answer within 1s") {
		t.Fatalf("hanging call: %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the call took %s", took)
	}
	// the user's own cancel is still reported as a cancel, not as a timeout
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := echo.Run(ctx, nil, json.RawMessage(`{"text":"hang"}`)); err == nil || strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("cancelled call: %v", err)
	}
}

func TestNegotiate(t *testing.T) {
	for client, want := range map[string]string{ProtocolVersion: ProtocolVersion, "2024-11-05": "2024-11-05", "": ProtocolVersion, "1999-01-01": ProtocolVersion, "2099-01-01": ProtocolVersion} {
		if got := Negotiate(client); got != want {
			t.Errorf("Negotiate(%q) = %q, want %q", client, got, want)
		}
	}
}

// Every catalog plugin that is fetched by npx or uvx names an exact version:
// what runs is what was reviewed, not whatever the registry serves that day.
func TestCatalogPluginsArePinned(t *testing.T) {
	exact := regexp.MustCompile(`^(@[a-z0-9-]+/)?[a-z0-9-]+@[0-9]+\.[0-9]+\.[0-9]+$`)
	for name, man := range Catalog {
		if man.Command != "npx" && man.Command != "uvx" {
			continue
		}
		pkg := ""
		for _, a := range man.Args {
			if a != "-y" {
				pkg = a
				break
			}
		}
		if !exact.MatchString(pkg) {
			t.Errorf("catalog plugin %s runs %q, which is not pinned to an exact version", name, pkg)
		}
	}
}
