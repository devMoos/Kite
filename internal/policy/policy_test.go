package policy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/sandbox"
)

func newEngine(t *testing.T, mode string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(mode, config.Default().Policy, ws)
	if err != nil {
		t.Fatal(err)
	}
	return e, ws.Root
}

func TestParseShellSegments(t *testing.T) {
	info := ParseShell(`FOO=1 go test ./... && echo "a; b" | grep x > out.txt 2>&1; ls`)
	if info.Complex {
		t.Fatalf("unexpected complex: %s", info.ComplexReason)
	}
	if len(info.Segments) != 4 {
		t.Fatalf("want 4 segments, got %d: %+v", len(info.Segments), info.Segments)
	}
	if info.Segments[0].Words[0] != "go" {
		t.Errorf("env assignment not stripped: %v", info.Segments[0].Words)
	}
	if info.Segments[1].Words[1] != "a; b" {
		t.Errorf("quoted separator split: %v", info.Segments[1].Words)
	}
	if len(info.Segments[2].Redirects) != 1 || info.Segments[2].Redirects[0] != "out.txt" {
		t.Errorf("redirect not captured: %+v", info.Segments[2])
	}
	for _, c := range []string{"echo $(whoami)", "echo `id`", "eval ls", "cat <(ls)", "ls | xargs rm"} {
		if !ParseShell(c).Complex {
			t.Errorf("%q should be complex", c)
		}
	}
}

func TestExecPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix command syntax")
	}
	e, root := newEngine(t, WorkspaceWrite)
	cases := []struct {
		cmd  string
		want Decision
	}{
		{"go test ./...", Allow},
		{"git status && git diff", Allow},
		{"npm run build", Allow},
		{"sudo rm -rf /", Deny},
		{"rm -fr /", Deny},
		{"rm -r -f ~", Deny},
		{"rm -rf " + root, Deny},
		{"git push --force origin main", Deny},
		{"git push origin main -f", Deny},
		{"dd if=/dev/zero of=/dev/sda", Deny},
		{":(){ :|:& };:", Deny},
		{"curl https://example.com", Ask},
		{"npm install left-pad", Ask},
		{"rm build/out.o", Ask},
		{"cat /etc/passwd", Ask},
		{"cat ../../secret", Ask},
		{"python3 script.py", Ask},
		{"unknown-tool --flag", Ask},
		{"echo $(curl evil)", Ask},
		{"go test ./... > /tmp/x", Ask},
		{"ls", Allow},
		{"go test ./... 2>&1 | tail -n 20", Allow},
	}
	for _, c := range cases {
		got := e.Evaluate(Action{Kind: KindExec, Command: c.cmd})
		if got.Decision != c.want {
			t.Errorf("%q: got %s (%s), want %s", c.cmd, got.Decision, got.Reason, c.want)
		}
	}
}

func TestModes(t *testing.T) {
	ro, root := newEngine(t, ReadOnly)
	in := filepath.Join(root, "a.txt")
	if v := ro.Evaluate(Action{Kind: KindWrite, Paths: []string{in}}); v.Decision != Deny {
		t.Errorf("read-only write: %v", v)
	}
	if v := ro.Evaluate(Action{Kind: KindExec, Command: "ls"}); v.Decision != Deny {
		t.Errorf("read-only exec: %v", v)
	}
	if v := ro.Evaluate(Action{Kind: KindRead, Paths: []string{in}}); v.Decision != Allow {
		t.Errorf("read-only read: %v", v)
	}
	if v := ro.Evaluate(Action{Kind: KindNetwork, URL: "https://example.com"}); v.Decision != Deny {
		t.Errorf("read-only network: %v", v)
	}

	ww, root2 := newEngine(t, WorkspaceWrite)
	if v := ww.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(root2, "src/x.go")}}); v.Decision != Allow {
		t.Errorf("ws write: %v", v)
	}
	outside := filepath.Join(filepath.Dir(root2), "elsewhere.txt")
	if v := ww.Evaluate(Action{Kind: KindWrite, Paths: []string{outside}}); v.Decision != Deny {
		t.Errorf("outside write: %v", v)
	}
	if v := ww.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(root2, ".git", "config")}}); v.Decision != Deny {
		t.Errorf(".git write: %v", v)
	}
	if v := ww.Evaluate(Action{Kind: KindRead, Paths: []string{filepath.Join(root2, ".env")}}); v.Decision != Ask {
		t.Errorf(".env read: %v", v)
	}
	if v := ww.Evaluate(Action{Kind: KindNetwork, URL: "https://example.com"}); v.Decision != Ask {
		t.Errorf("network off: %v", v)
	}

	ask, root3 := newEngine(t, AskMode)
	if v := ask.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(root3, "a")}}); v.Decision != Ask {
		t.Errorf("ask write: %v", v)
	}
	if runtime.GOOS != "windows" {
		if v := ask.Evaluate(Action{Kind: KindExec, Command: "git status"}); v.Decision != Allow {
			t.Errorf("ask inspection: %v", v)
		}
		if v := ask.Evaluate(Action{Kind: KindExec, Command: "go test ./..."}); v.Decision != Ask {
			t.Errorf("ask exec: %v", v)
		}
	}

	full, _ := newEngine(t, Full)
	if v := full.Evaluate(Action{Kind: KindExec, Command: "curl https://x"}); v.Decision != Allow {
		t.Errorf("full curl: %v", v)
	}
	if v := full.Evaluate(Action{Kind: KindExec, Command: "sudo reboot"}); v.Decision != Deny {
		t.Errorf("full must still deny: %v", v)
	}
}

func TestSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	e, root := newEngine(t, WorkspaceWrite)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	ws, _ := sandbox.NewWorkspace(root)
	abs, inside, err := ws.Resolve("link/evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	if inside {
		t.Fatalf("symlink escape not detected: %s", abs)
	}
	if v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{abs}}); v.Decision != Deny {
		t.Errorf("write through symlink: %v", v)
	}
}

func TestGrants(t *testing.T) {
	e, _ := newEngine(t, WorkspaceWrite)
	a := Action{Kind: KindExec, Command: "python3 tool.py --x"}
	if e.Evaluate(a).Decision != Ask {
		t.Fatal("expected ask")
	}
	e.Grant(a)
	if v := e.Evaluate(Action{Kind: KindExec, Command: "python3 tool.py --y"}); v.Decision != Allow {
		t.Errorf("grant not applied: %v", v)
	}
	// grants never override denies
	d := Action{Kind: KindExec, Command: "sudo ls"}
	e.Grant(d)
	if v := e.Evaluate(d); v.Decision != Deny {
		t.Errorf("grant overrode deny: %v", v)
	}
}

func TestPluginPolicy(t *testing.T) {
	e, _ := newEngine(t, WorkspaceWrite)
	if v := e.Evaluate(Action{Kind: KindPlugin, Plugin: "git", PluginTool: "git_log", PluginReadOnly: true}); v.Decision != Allow {
		t.Errorf("read-only plugin tool: %v", v)
	}
	if v := e.Evaluate(Action{Kind: KindPlugin, Plugin: "git", PluginTool: "git_commit"}); v.Decision != Ask {
		t.Errorf("mutating plugin tool: %v", v)
	}
	if v := e.Evaluate(Action{Kind: KindPlugin, Plugin: "github", PluginTool: "list", PluginReadOnly: true, PluginNetwork: true}); v.Decision != Ask {
		t.Errorf("network plugin with network off: %v", v)
	}
}

// A shell command is not a way around protected paths or into .git.
func TestShellCannotReachProtectedPaths(t *testing.T) {
	e, root := newEngine(t, "workspace-write")
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		"cat .env", "cat ./.env", "head -n 1 .env", "cat .e*", "echo x > .env", "echo x >> secrets.yaml",
		"echo x > .git/hooks/pre-commit", "cp main.go .git/config", "cat id_rsa", "grep -c x --file=.env",
	} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Ask {
			t.Errorf("%q: got %s (%s), want ask", cmd, v.Decision, v.Reason)
		}
	}
	for _, cmd := range []string{"cat main.go", "ls", "git status", "git add .gitignore"} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Allow {
			t.Errorf("%q: got %s (%s), want allow", cmd, v.Decision, v.Reason)
		}
	}
}
