package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/policy"
)

func runTool(t *testing.T, env *Env, name string, args any) string {
	t.Helper()
	all := append(append(Builtins(), More()...), Extra()...)
	for _, tool := range all {
		if tool.Name() == name {
			b, _ := json.Marshal(args)
			out, err := tool.Run(context.Background(), env, b)
			if err != nil {
				t.Fatalf("%s: %v (%s)", name, err, out)
			}
			return out
		}
	}
	t.Fatalf("no tool %s", name)
	return ""
}

// A read-only session must not learn the content of a protected file through
// a tool that was only approved for the directory around it.
func TestProtectedContentDoesNotLeakThroughTreeTools(t *testing.T) {
	env, root := newEnv(t)
	eng, err := policy.New("read-only", config.Default().Policy, env.WS)
	if err != nil {
		t.Fatal(err)
	}
	env.Protected = eng.IsProtected
	const secret = "abc-SECRET-9f3"
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "SECRET="+secret+"\n")
	write("id_rsa", "-----BEGIN KEY-----\n"+secret+"\n")
	write("secrets.go", "package x\n\nfunc "+"Leak"+secret[:3]+"() string { return \""+secret+"\" }\n")
	write("main.go", "package x\n\nfunc Main() {}\n")

	// a link that points out of the workspace must not be followed either
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("package y\n\nconst K = \""+secret+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := false
	if runtime.GOOS != "windows" {
		linked = os.Symlink(outside, filepath.Join(root, "link.go")) == nil
	}

	out := runTool(t, env, "search", map[string]any{"pattern": "SECRET"})
	if strings.Contains(out, secret) {
		t.Fatalf("search returned protected content:\n%s", out)
	}
	if !strings.Contains(out, ".env: skipped (protected)") {
		t.Fatalf("search does not say what it skipped:\n%s", out)
	}
	for _, name := range []string{"find_symbol", "repo_map"} {
		args := map[string]any{"name": "Leakabc"}
		if name == "repo_map" {
			args = map[string]any{}
		}
		out := runTool(t, env, name, args)
		if strings.Contains(out, secret) || strings.Contains(out, "secrets.go") {
			t.Fatalf("%s read a protected file:\n%s", name, out)
		}
		if linked && strings.Contains(out, "link.go") {
			t.Fatalf("%s followed a symlink:\n%s", name, out)
		}
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "first")
	write(".env", "SECRET="+secret+"-changed\n")
	write("main.go", "package x\n\nfunc Main() { println(1) }\n")

	diff := runTool(t, env, "git_diff", map[string]any{})
	if strings.Contains(diff, secret) || !strings.Contains(diff, "println(1)") {
		t.Fatalf("git_diff:\n%s", diff)
	}
	if !strings.Contains(diff, "diff for .env hidden (protected path)") {
		t.Fatalf("git_diff does not say what it hid:\n%s", diff)
	}
	show := runTool(t, env, "git_show", map[string]any{})
	if strings.Contains(show, secret) {
		t.Fatalf("git_show returned protected content:\n%s", show)
	}

	// asking for the protected file by name is a decision for the gate
	for _, tool := range Builtins() {
		if tool.Name() != "git_diff" {
			continue
		}
		act, err := tool.Action(env, json.RawMessage(`{"path":".env"}`))
		if err != nil {
			t.Fatal(err)
		}
		if v := eng.Evaluate(act); v.Decision == policy.Allow {
			t.Fatalf("git_diff on .env was allowed silently: %+v", v)
		}
	}
}

// run_command hands the words to the program as they are: no shell reads
// them, so nothing is expanded and nothing is chained.
func TestRunCommandUsesNoShell(t *testing.T) {
	env, root := newEnv(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses printf and sh")
	}
	out := runTool(t, env, "run_command", map[string]any{"program": "printf", "args": []string{"%s|", "$HOME", "a;b", "x > y.txt", "`id`"}})
	if !strings.Contains(out, "$HOME|a;b|x > y.txt|`id`|") {
		t.Fatalf("arguments were interpreted by a shell:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "y.txt")); err == nil {
		t.Fatal("a redirect inside an argument created a file")
	}

	eng, err := policy.New("workspace-write", config.Default().Policy, env.WS)
	if err != nil {
		t.Fatal(err)
	}
	decide := func(program string, args ...string) policy.Decision {
		b, _ := json.Marshal(map[string]any{"program": program, "args": args})
		for _, tool := range Builtins() {
			if tool.Name() == "run_command" {
				act, err := tool.Action(env, b)
				if err != nil {
					t.Fatal(err)
				}
				return eng.Evaluate(act).Decision
			}
		}
		t.Fatal("no run_command")
		return ""
	}
	// a "$" is only a character here, so an allow-listed program still runs
	if d := decide("grep", "-n", "$TODO", "main.go"); d != policy.Allow {
		t.Errorf("grep with a literal $ in an argument: %s", d)
	}
	// the same rules as for the shell otherwise
	for _, c := range [][]string{{"sh", "-c", "id"}, {"cat", "/etc/passwd"}, {"cat", ".env"}, {"curl", "https://example.com"}, {"make", "all"}, {"find", ".", "-delete"}} {
		if d := decide(c[0], c[1:]...); d != policy.Ask {
			t.Errorf("%v: %s, want ask", c, d)
		}
	}
	if d := decide("sudo", "ls"); d != policy.Deny {
		t.Errorf("sudo: %s, want deny", d)
	}
	if _, err := (runCommand{}).Action(env, json.RawMessage(`{"program":"go test ./..."}`)); err == nil {
		t.Error("a whole command line was accepted as the program")
	}
}
