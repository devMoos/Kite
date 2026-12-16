package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/tools"
)

// A server that answers initialize with a revision Kite does not speak is
// refused; every revision Kite supports is accepted.
func TestHandshakeRefusesUnknownProtocolVersion(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	start := func(proto string) *Manager {
		man := &Manifest{Name: "fake", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true,
			Env: map[string]string{"KITE_FAKE_MCP": "1", "KITE_FAKE_PROTO": proto}}
		return StartAll(context.Background(), []*Manifest{man}, ws, func(string) (string, bool) { return "", false })
	}
	for _, v := range SupportedVersions {
		mgr := start(v)
		if len(mgr.Errors) > 0 || len(mgr.Tools()) != 2 {
			t.Errorf("revision %s was not accepted: %v", v, mgr.Errors)
		}
		mgr.Close()
	}
	for _, v := range []string{"1999-01-01", "2099-01-01"} {
		mgr := start(v)
		if len(mgr.Errors) != 1 || !strings.Contains(mgr.Errors[0], "protocol version") || !strings.Contains(mgr.Errors[0], v) {
			t.Errorf("revision %s: want a clear refusal, got %v", v, mgr.Errors)
		}
		if n := len(mgr.Tools()); n != 0 {
			t.Errorf("revision %s: %d tools were offered", v, n)
		}
		mgr.Close()
	}
}

// Output cut at the limit stays valid UTF-8.
func TestPluginOutputIsCutOnACharacter(t *testing.T) {
	for _, tc := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 5, "abc"}, {"abc", 3, "abc"}, {"abc", 2, "ab"}, {"aé", 2, "a"}, {"aé", 3, "aé"},
		{"日本語", 4, "日"}, {"日本語", 2, ""}, {"a😀b", 4, "a"}, {"", 0, ""},
	} {
		if got := cutText(tc.s, tc.n); got != tc.want {
			t.Errorf("cutText(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
	if got := compact(json.RawMessage(`{"text":"日本語日本語"}`), 12); !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("compact cut a character: %q", got)
	}

	// through a tool call: "echo: " is 6 bytes, so 8 bytes end inside the first character
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	man := &Manifest{Name: "fake", Version: "1", Command: exe, Args: []string{"-test.run=^$"}, Enabled: true,
		Env: map[string]string{"KITE_FAKE_MCP": "1"}}
	mgr := StartAll(context.Background(), []*Manifest{man}, ws, func(string) (string, bool) { return "", false })
	defer mgr.Close()
	for _, tool := range mgr.Tools() {
		if tool.Name() != "mcp__fake__echo" {
			continue
		}
		out, err := tool.Run(context.Background(), &tools.Env{MaxOutput: 8}, json.RawMessage(`{"text":"日本語"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(out) || out != "echo: \n… [plugin output truncated]" {
			t.Fatalf("output: %q", out)
		}
		return
	}
	t.Fatal("no echo tool")
}

// One manifest that is not valid does not take the others with it.
func TestBadManifestIsSkipped(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"alpha", "omega"} {
		if err := SaveManifest(dir, &Manifest{Name: name, Version: "1", Command: "true", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(PluginDir(dir), "broken.yaml"), []byte("name: [not, a, name\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(PluginDir(dir), "nameless.yaml"), []byte("version: \"1\"\ncommand: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ms, bad, err := LoadUsableManifests(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Name != "alpha" || ms[1].Name != "omega" {
		t.Fatalf("loaded: %+v", ms)
	}
	if len(bad) != 2 || !strings.Contains(bad[0].Error(), "broken.yaml") || !strings.Contains(bad[1].Error(), "nameless.yaml") {
		t.Fatalf("reported: %v", bad)
	}
	// the strict reader still refuses the directory, and names the file
	if _, err := LoadManifests(dir); err == nil || !strings.Contains(err.Error(), "broken.yaml") {
		t.Fatalf("LoadManifests: %v", err)
	}
	// no directory at all is not an error
	if ms, bad, err := LoadUsableManifests(t.TempDir()); err != nil || len(ms) != 0 || len(bad) != 0 {
		t.Fatalf("empty: %v %v %v", ms, bad, err)
	}
}
