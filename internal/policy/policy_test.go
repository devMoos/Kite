package policy

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
		{"npm run build", Ask}, // a project script: asks unless policy.allow_build_scripts is on
		{"npm test", Allow},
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

// Kite does not expand variables, so a word that holds one names an unknown path.
func TestVariablePathsAsk(t *testing.T) {
	e, _ := newEngine(t, "workspace-write")
	for _, cmd := range []string{
		"echo x > $HOME/f", "echo x > ${HOME}/f", "echo x > %APPDATA%\\f", `cp a "$DEST"`, "cat $SECRET_FILE",
		"find . -name x -exec rm {} ;", "find . -type f -delete", "find . -execdir sh -c id ;", "find . -fprint out.txt",
		"go run ./cmd/tool", "make test", "cmake --build .", "pnpm run lint", "yarn run build", "./gradlew test", "mvn test",
	} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Ask {
			t.Errorf("%q: got %s (%s), want ask", cmd, v.Decision, v.Reason)
		}
	}
	for _, cmd := range []string{"find . -name '*.go'", "echo hello > out.txt", "go test ./...", "pytest -q", "cargo test"} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Allow {
			t.Errorf("%q: got %s (%s), want allow", cmd, v.Decision, v.Reason)
		}
	}
	// the placeholder for a stored secret is Kite's own and is not a shell variable
	if w := variableWord(Segment{Words: []string{"curl", "-H", "Authorization: {{secret:API_KEY}}"}}); w != "" {
		t.Errorf("secret placeholder treated as a variable: %q", w)
	}

	cfg := config.Default().Policy
	cfg.AllowBuildScripts = true
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	on, err := New("workspace-write", cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	if v := on.Evaluate(Action{Kind: KindExec, Command: "make test"}); v.Decision != Allow {
		t.Errorf("allow_build_scripts on: make test got %s (%s)", v.Decision, v.Reason)
	}
}

// "Always allow" covers what was approved and nothing wider.
func TestGrantsAreScoped(t *testing.T) {
	e, root := newEngine(t, "ask")
	ask := func(a Action) Decision { return e.Evaluate(a).Decision }

	py := Action{Kind: KindExec, Command: "pytest tests"}
	if ask(py) != Ask {
		t.Fatal("ask mode should ask for pytest")
	}
	e.Grant(py)
	if ask(py) != Allow || ask(Action{Kind: KindExec, Command: "pytest tests -q"}) != Allow {
		t.Error("the granted command is not covered")
	}
	for _, cmd := range []string{"pytest tests ; sh -c id", "pytest tests && rm -r build", "pytest tests > $HOME/kite_test", "pytest tests > /tmp/out"} {
		if d := ask(Action{Kind: KindExec, Command: cmd}); d != Ask {
			t.Errorf("%q rode on the pytest grant: %s", cmd, d)
		}
	}
	// code given on the command line is approved as that line, not as the
	// program: one approved "sh -c" is not a shell for the rest of the session
	for _, pair := range [][2]string{
		{"sh -c 'echo hi'", "sh -c 'cat ~/.bashrc; id'"},
		{"python3 -c 'print(1)'", "python3 -c 'import os; os.system(\"id\")'"},
		{"node -e '1'", "node -e 'process.exit()'"},
		{"bash -lc 'make'", "bash -lc 'rm -r build'"},
	} {
		first := Action{Kind: KindExec, Command: pair[0]}
		e.Grant(first)
		if ask(first) != Allow {
			t.Errorf("%q: the approved line itself is not covered", pair[0])
		}
		if d := ask(Action{Kind: KindExec, Command: pair[1]}); d != Ask {
			t.Errorf("%q rode on the approval of %q: %s", pair[1], pair[0], d)
		}
	}
	// a command Kite cannot read fully is granted as exactly that text
	odd := Action{Kind: KindExec, Command: "cat $CONFIG"}
	e.Grant(odd)
	if ask(odd) != Allow {
		t.Error("exact grant not honoured")
	}
	if ask(Action{Kind: KindExec, Command: "cat $OTHER"}) != Ask {
		t.Error("an exact grant covered a different command")
	}

	src := Action{Kind: KindWrite, Paths: []string{filepath.Join(root, "src", "a.go")}}
	e.Grant(src)
	if ask(Action{Kind: KindWrite, Paths: []string{filepath.Join(root, "src", "b.go")}}) != Allow {
		t.Error("a write grant should cover the same directory")
	}
	for _, p := range []string{filepath.Join(root, ".env"), filepath.Join(root, "docs", "x.md"), filepath.Join(filepath.Dir(root), "outside.txt")} {
		if d := ask(Action{Kind: KindWrite, Paths: []string{p}}); d == Allow {
			t.Errorf("write to %s rode on the grant for src/", p)
		}
	}
	env := Action{Kind: KindWrite, Paths: []string{filepath.Join(root, ".env")}}
	e.Grant(env)
	if ask(env) != Allow || ask(Action{Kind: KindWrite, Paths: []string{filepath.Join(root, ".env.local")}}) == Allow {
		t.Error("a grant for one protected file must cover that file only")
	}
}

func TestDriveRootedWords(t *testing.T) {
	for _, c := range []struct {
		w        string
		redirect bool
		want     bool
	}{
		{"/tmp/out", false, true}, {`\Windows\x`, false, true}, {`\secret.txt`, false, true}, {"/out", true, true},
		{"/b", false, false}, {"/S", false, false}, {"src/a.go", false, false}, {"/", false, false},
	} {
		if got := driveRooted("windows", c.w, c.redirect); got != c.want {
			t.Errorf("driveRooted(%q, redirect=%v) = %v, want %v", c.w, c.redirect, got, c.want)
		}
	}
	if driveRooted("linux", "/tmp/out", true) {
		t.Error("only Windows has drive-rooted paths")
	}
}

// "Network on" is the internet. This machine, its local network and metadata
// services are asked about unless they are on the allow list.
func TestNetworkOnDoesNotCoverLocalTargets(t *testing.T) {
	dir := t.TempDir()
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Policy
	cfg.Network = true
	e, err := New("workspace-write", cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(e *Engine, u string) Decision { return e.Evaluate(Action{Kind: KindNetwork, URL: u}).Decision }
	if d := fetch(e, "https://example.com/page"); d != Allow {
		t.Fatalf("a public address with the network on: %s", d)
	}
	for _, u := range []string{
		"http://127.0.0.1:7878/secrets", "http://localhost:3000/", "http://[::1]:8080/", "http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/", "http://10.0.0.5/admin", "http://192.168.1.1/", "http://172.16.4.4/", "http://0.0.0.0:9000/",
		"http://printer.local/", "http://intranet/", "http://[fe80::1]/",
	} {
		if d := fetch(e, u); d != Ask {
			t.Errorf("%s was fetched without asking: %s", u, d)
		}
	}
	// an allow list is the user's word: what is on it is fetched
	cfg.NetworkAllow = []string{"localhost", "example.com"}
	listed, err := New("workspace-write", cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	if d := fetch(listed, "http://localhost:3000/"); d != Allow {
		t.Errorf("localhost on the allow list: %s", d)
	}
	if d := fetch(listed, "http://127.0.0.1:3000/"); d != Ask {
		t.Errorf("an address that is not on the allow list: %s", d)
	}
}

// A command on the allow list must not become a way to start any program:
// ripgrep's preprocessor and git's program-naming options are asked about in
// every mode, and a grant for "rg" does not cover them.
func TestFlagsThatRunProgramsAsk(t *testing.T) {
	for _, mode := range []string{"ask", "workspace-write"} {
		e, _ := newEngine(t, mode)
		for _, cmd := range []string{
			"rg --pre='sh -c id' .", "rg --pre ./tool.sh hello", "rg --hostname-bin=./x foo",
			"git -c core.pager=./x log", "git -ccore.fsmonitor=./x status", "git --exec-path=./bin status",
			"git diff --ext-diff", "git log --output=out.txt", "git --config-env=core.pager=X log",
		} {
			if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Ask {
				t.Errorf("%s: %q: got %s (%s), want ask", mode, cmd, v.Decision, v.Reason)
			}
		}
	}
	e, _ := newEngine(t, "workspace-write")
	for _, cmd := range []string{"rg hello", "rg -n --glob '*.go' pre", "git status", "git log -c --oneline", "git diff --stat", "git log -5"} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != Allow {
			t.Errorf("%q: got %s (%s), want allow", cmd, v.Decision, v.Reason)
		}
	}
}

// The file that says how a project's work is checked is not changed without
// a person, by a tool or by a command; reading it is as free as any file.
// An engine narrowed for a read-only agent refuses every write.
func TestProjectFileAndReadOnlyAgents(t *testing.T) {
	e, ws := newEngine(t, WorkspaceWrite)
	file := filepath.Join(ws, ".kite", "project.yaml")
	if v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{file}}); v.Decision != Ask {
		t.Errorf("a write to the project file: %+v", v)
	}
	if v := e.Evaluate(Action{Kind: KindRead, Paths: []string{file}}); v.Decision != Allow {
		t.Errorf("a read of the project file: %+v", v)
	}
	if v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(ws, ".kite", "progress.md")}}); v.Decision != Allow {
		t.Errorf("a write to another file of the project: %+v", v)
	}
	for cmd, want := range map[string]Decision{
		"cat .kite/project.yaml":                 Allow,
		"grep verify .kite/project.yaml":         Allow,
		"echo verify: > .kite/project.yaml":      Ask,
		"git add .kite/project.yaml":             Ask,
		"gofmt -w .kite/project.yaml":            Ask,
		"echo done >> .kite/progress.md":         Allow,
		"git checkout -b x ./.kite/project.yaml": Ask,
	} {
		if v := e.Evaluate(Action{Kind: KindExec, Command: cmd}); v.Decision != want {
			t.Errorf("%s: %s (%s), want %s", cmd, v.Decision, v.Reason, want)
		}
	}
	e.NoWrites("@reviewer")
	v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(ws, "a.go")}})
	if v.Decision != Deny || !strings.Contains(v.Reason, "@reviewer works read-only") {
		t.Errorf("a write for a read-only agent: %+v", v)
	}
	if v := e.Evaluate(Action{Kind: KindRead, Paths: []string{filepath.Join(ws, "a.go")}}); v.Decision != Allow {
		t.Errorf("a read for a read-only agent: %+v", v)
	}
	e.NoWrites("")
	if v := e.Evaluate(Action{Kind: KindWrite, Paths: []string{filepath.Join(ws, "a.go")}}); v.Decision != Allow {
		t.Errorf("a write after the limit is lifted: %+v", v)
	}
}

// In a machine made for the session a command may become root; every other
// deny rule still holds there, and nothing changes on this computer.
func TestRootInOwnMachine(t *testing.T) {
	e, _ := newEngine(t, Full)
	if got := e.Evaluate(Action{Kind: KindExec, Command: "sudo apt-get install -y cowsay"}); got.Decision != Deny {
		t.Fatalf("sudo on this computer: %v (%s)", got.Decision, got.Reason)
	}
	e.InOwnMachine(true)
	if got := e.Evaluate(Action{Kind: KindExec, Command: "sudo apt-get install -y cowsay"}); got.Decision == Deny {
		t.Fatalf("sudo in a machine of its own is refused: %s", got.Reason)
	}
	for _, cmd := range []string{"git push --force", "mkfs /dev/sda1", "sudo mkfs /dev/sda1", "sudo -n -u root mkfs /dev/sda1", "sudo sudo rm -rf /",
		"sudo DEBIAN_FRONTEND=noninteractive shutdown now", "doas -- reboot", "shutdown now", "su -c 'apt-get install x'"} {
		if got := e.Evaluate(Action{Kind: KindExec, Command: cmd}); got.Decision != Deny {
			t.Fatalf("%q in a machine of its own: %v", cmd, got.Decision)
		}
	}
}
