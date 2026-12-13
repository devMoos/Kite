package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
)

func newEnv(t *testing.T) (*Env, string) {
	t.Helper()
	dir := t.TempDir()
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{WS: ws, Changes: NewChangeTracker(ws), Plan: &Plan{}, MaxOutput: 20000,
		Exec: &sandbox.Executor{Workspace: ws, Timeout: time.Minute, MaxOutput: 20000}}, ws.Root
}

func call(t *testing.T, env *Env, name string, args any) (string, error) {
	t.Helper()
	for _, tool := range More() {
		if tool.Name() == name {
			b, _ := json.Marshal(args)
			if _, err := tool.Action(env, b); err != nil {
				return "", err
			}
			return tool.Run(context.Background(), env, b)
		}
	}
	t.Fatalf("no tool %s", name)
	return "", nil
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(root, rel string) string {
	b, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return string(b)
}

func TestFindAndReadTools(t *testing.T) {
	env, root := newEnv(t)
	write(t, root, "src/a.go", "package a\n\ntype Box struct{}\n\nfunc (b *Box) Open() {}\n\nfunc Top() {}\n")
	write(t, root, "src/deep/b.go", "package deep\n")
	write(t, root, "web/app.py", "import os\n\nclass App:\n    def run(self):\n        pass\n\nasync def main():\n    pass\n")
	write(t, root, "node_modules/x/c.go", "package x\n")
	write(t, root, "package.json", `{"name":"demo","scripts":{"test":"echo ok"},"items":[{"id":7}]}`)
	write(t, root, "conf.yaml", "server:\n  port: 8080\n")

	out, err := call(t, env, "glob", map[string]any{"pattern": "src/**/*.go"})
	if err != nil || !strings.Contains(out, "src/a.go") || !strings.Contains(out, "src/deep/b.go") || strings.Contains(out, "node_modules") {
		t.Fatalf("glob: %q %v", out, err)
	}
	if out, _ = call(t, env, "glob", map[string]any{"pattern": "*.go"}); !strings.Contains(out, "src/deep/b.go") || strings.Contains(out, "node_modules") {
		t.Fatalf("bare glob: %q", out)
	}
	if out, _ = call(t, env, "glob", map[string]any{"pattern": "*.rs"}); !strings.HasPrefix(out, "no files match") {
		t.Fatalf("glob miss: %q", out)
	}
	out, err = call(t, env, "read_many", map[string]any{"paths": []string{"src/a.go", "missing.txt", "conf.yaml"}})
	if err != nil || !strings.Contains(out, "=== src/a.go ===") || !strings.Contains(out, "func Top()") || !strings.Contains(out, "ERROR") || !strings.Contains(out, "port: 8080") {
		t.Fatalf("read_many: %q %v", out, err)
	}
	if _, err = call(t, env, "read_many", map[string]any{"paths": []string{"../outside.txt"}}); err == nil {
		// outside paths are allowed to resolve; the policy gate decides. Reading must still not panic.
		_ = err
	}
	out, _ = call(t, env, "outline", map[string]any{"path": "src/a.go"})
	if !strings.Contains(out, "type Box") || !strings.Contains(out, "func (*Box) Open") || !strings.Contains(out, "func Top") {
		t.Fatalf("go outline: %q", out)
	}
	out, _ = call(t, env, "outline", map[string]any{"path": "web/app.py"})
	if !strings.Contains(out, "class App") || !strings.Contains(out, "def run") || !strings.Contains(out, "async def main") {
		t.Fatalf("py outline: %q", out)
	}
	if out, _ = call(t, env, "json_query", map[string]any{"path": "package.json", "query": "scripts.test"}); out != `"echo ok"` {
		t.Fatalf("json_query: %q", out)
	}
	if out, _ = call(t, env, "json_query", map[string]any{"path": "package.json", "query": "items[0].id"}); out != "7" {
		t.Fatalf("json_query index: %q", out)
	}
	if out, _ = call(t, env, "json_query", map[string]any{"path": "conf.yaml", "query": "server.port"}); out != "8080" {
		t.Fatalf("yaml query: %q", out)
	}
	if out, _ = call(t, env, "json_query", map[string]any{"path": "package.json"}); out != "keys: items, name, scripts" {
		t.Fatalf("keys: %q", out)
	}
	if _, err = call(t, env, "json_query", map[string]any{"path": "package.json", "query": "nope"}); err == nil || !strings.Contains(err.Error(), "keys here") {
		t.Fatalf("missing key: %v", err)
	}
}

func TestEditPatchMoveDeleteAndUndo(t *testing.T) {
	env, root := newEnv(t)
	write(t, root, "a.txt", "one\ntwo\nthree\n")
	write(t, root, "b.txt", "alpha\nbeta\n")
	write(t, root, "gone.txt", "bye\n")
	write(t, root, "dir/x.txt", "x\n")
	write(t, root, "dir/sub/y.txt", "y\n")

	if _, err := call(t, env, "multi_edit", map[string]any{"path": "a.txt", "edits": []map[string]any{
		{"old_string": "one", "new_string": "1"}, {"old_string": "missing", "new_string": "x"}}}); err == nil {
		t.Fatal("multi_edit with a missing string must fail")
	}
	if read(root, "a.txt") != "one\ntwo\nthree\n" {
		t.Fatal("a failed multi_edit changed the file")
	}
	if _, err := call(t, env, "multi_edit", map[string]any{"path": "a.txt", "edits": []map[string]any{
		{"old_string": "one", "new_string": "1"}, {"old_string": "three", "new_string": "3"}}}); err != nil || read(root, "a.txt") != "1\ntwo\n3\n" {
		t.Fatalf("multi_edit: %v %q", err, read(root, "a.txt"))
	}

	patch := `diff --git a/a.txt b/a.txt
--- a/a.txt
+++ b/a.txt
@@ -1,3 +1,3 @@
 1
-two
+2
 3
--- a/b.txt
+++ b/b.txt
@@ -1,2 +1,3 @@
 alpha
+middle
 beta
--- /dev/null
+++ b/new/c.txt
@@ -0,0 +1,2 @@
+created
+here
--- a/gone.txt
+++ /dev/null
`
	out, err := call(t, env, "apply_patch", map[string]any{"patch": patch})
	if err != nil {
		t.Fatalf("apply_patch: %v", err)
	}
	if read(root, "a.txt") != "1\n2\n3\n" || read(root, "b.txt") != "alpha\nmiddle\nbeta\n" || read(root, "new/c.txt") != "created\nhere\n" {
		t.Fatalf("patch result: %q %q %q (%s)", read(root, "a.txt"), read(root, "b.txt"), read(root, "new/c.txt"), out)
	}
	if _, err := os.Stat(filepath.Join(root, "gone.txt")); !os.IsNotExist(err) {
		t.Fatal("the patch did not delete gone.txt")
	}
	// one bad hunk: nothing changes, not even the good file before it
	bad := "--- a/a.txt\n+++ b/a.txt\n@@\n-1\n+ONE\n--- a/b.txt\n+++ b/b.txt\n@@\n-not there\n+x\n"
	if _, err := call(t, env, "apply_patch", map[string]any{"patch": bad}); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("bad patch: %v", err)
	}
	if read(root, "a.txt") != "1\n2\n3\n" {
		t.Fatal("a failed patch changed a file")
	}
	if _, err := call(t, env, "apply_patch", map[string]any{"patch": "just text"}); err == nil {
		t.Fatal("a patch without headers must fail")
	}

	if _, err := call(t, env, "move_path", map[string]any{"from": "b.txt", "to": "moved/b2.txt"}); err != nil || read(root, "moved/b2.txt") != "alpha\nmiddle\nbeta\n" {
		t.Fatalf("move: %v", err)
	}
	if _, err := call(t, env, "move_path", map[string]any{"from": "a.txt", "to": "moved/b2.txt"}); err == nil {
		t.Fatal("move onto an existing file must fail")
	}
	if out, err := call(t, env, "delete_path", map[string]any{"path": "dir"}); err != nil || !strings.Contains(out, "2 files") {
		t.Fatalf("delete dir: %q %v", out, err)
	}
	if _, err := call(t, env, "delete_path", map[string]any{"path": "."}); err == nil {
		t.Fatal("deleting the workspace must be refused")
	}

	// undo puts everything back, including deleted directories
	if err := env.Changes.Undo(); err != nil {
		t.Fatal(err)
	}
	if read(root, "a.txt") != "one\ntwo\nthree\n" || read(root, "b.txt") != "alpha\nbeta\n" || read(root, "gone.txt") != "bye\n" || read(root, "dir/sub/y.txt") != "y\n" {
		t.Fatalf("undo: a=%q b=%q gone=%q y=%q", read(root, "a.txt"), read(root, "b.txt"), read(root, "gone.txt"), read(root, "dir/sub/y.txt"))
	}
	if _, err := os.Stat(filepath.Join(root, "new", "c.txt")); !os.IsNotExist(err) {
		t.Fatal("undo left the created file")
	}
	if _, err := os.Stat(filepath.Join(root, "moved", "b2.txt")); !os.IsNotExist(err) {
		t.Fatal("undo left the moved file")
	}
}

func TestProjectCommandsHTTPAndAsk(t *testing.T) {
	env, root := newEnv(t)
	if _, err := call(t, env, "run_tests", map[string]any{}); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("no project: %v", err)
	}
	write(t, root, "Makefile", "test:\n\t@echo all good\n")
	if out, err := call(t, env, "run_tests", map[string]any{}); err != nil || !strings.HasPrefix(out, "PASS: make test") || !strings.Contains(out, "all good") {
		t.Fatalf("make test: %q %v", out, err)
	}
	write(t, root, "Makefile", "test:\n\t@echo broken; exit 3\n")
	if out, err := call(t, env, "run_tests", map[string]any{}); err == nil || !strings.HasPrefix(out, "FAIL: make test (exit code 2") {
		t.Fatalf("failing tests: %q %v", out, err)
	}
	write(t, root, "go.mod", "module demo\n\ngo 1.24\n")
	if _, err := call(t, env, "run_tests", map[string]any{"target": "./... ; rm -rf /"}); err == nil {
		t.Fatal("a target with shell characters must be refused")
	}
	for _, tool := range More() {
		if tool.Name() == "diagnostics" {
			act, err := tool.Action(env, []byte(`{"target":"./pkg/..."}`))
			if err != nil || act.Command != "go vet ./pkg/..." {
				t.Fatalf("diagnostics action: %+v %v", act, err)
			}
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.Error(w, "nope", 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"method":"` + r.Method + `","auth":"` + r.Header.Get("Authorization") + `","ct":"` + r.Header.Get("Content-Type") + `"}`))
	}))
	defer srv.Close()
	out, err := call(t, env, "http_request", map[string]any{"method": "post", "url": srv.URL + "/x", "headers": map[string]string{"Authorization": "Bearer abc"}, "json": map[string]int{"a": 1}})
	if err != nil || !strings.Contains(out, "HTTP 200") || !strings.Contains(out, `"method":"POST"`) || !strings.Contains(out, `"auth":"Bearer abc"`) || !strings.Contains(out, `"ct":"application/json"`) {
		t.Fatalf("http_request: %q %v", out, err)
	}
	if out, err = call(t, env, "http_request", map[string]any{"url": srv.URL + "/missing"}); err == nil || !strings.Contains(out, "HTTP 404") {
		t.Fatalf("http 404: %q %v", out, err)
	}
	if _, err = call(t, env, "http_request", map[string]any{"url": "file:///etc/passwd"}); err == nil {
		t.Fatal("a non-http URL must be refused")
	}

	if _, err = call(t, env, "ask_user", map[string]any{"question": "A or B?"}); err == nil {
		t.Fatal("ask_user with nobody to ask must fail with guidance")
	}
	env.Ask = func(ctx context.Context, q string, opts []string) (string, error) { return opts[1], nil }
	if out, err = call(t, env, "ask_user", map[string]any{"question": "A or B?", "options": []string{"A", "B"}}); err != nil || out != "The user answered: B" {
		t.Fatalf("ask_user: %q %v", out, err)
	}
}

func TestMatchGlob(t *testing.T) {
	for _, c := range []struct {
		p, n string
		want bool
	}{{"**/*.go", "a.go", true}, {"**/*.go", "x/y/a.go", true}, {"src/**", "src/a/b.txt", true}, {"src/**/*.js", "src/a.js", true},
		{"src/*.js", "src/a/b.js", false}, {"*.go", "x/a.go", false}, {"docs/**/img/*.png", "docs/a/b/img/x.png", true}} {
		if got := MatchGlob(c.p, c.n); got != c.want {
			t.Errorf("MatchGlob(%q, %q) = %v", c.p, c.n, got)
		}
	}
}

// The permission lookup used by the edit tools must not assume the file is
// still there: it can be removed between the read and the write.
func TestPermOfMissingFile(t *testing.T) {
	_, root := newEnv(t)
	if got := permOf(filepath.Join(root, "gone.txt")); got != 0o644 {
		t.Fatalf("missing file: %v", got)
	}
	p := filepath.Join(root, "x.sh")
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := permOf(p); runtime.GOOS != "windows" && got != 0o755 {
		t.Fatalf("existing file: %v", got)
	}
}

// http_request was approved for one host. It must not carry the request,
// with whatever secret is in its headers, to another host on a redirect.
func TestHTTPRequestDoesNotFollowCrossHostRedirect(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.Write([]byte("other host"))
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			w.Write([]byte("same host"))
			return
		}
		if r.URL.Path == "/local" {
			http.Redirect(w, r, "/same", http.StatusFound)
			return
		}
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer first.Close()
	env, _ := newEnv(t)
	hdr := map[string]string{"Authorization": "Bearer token-123"}
	out, err := call(t, env, "http_request", map[string]any{"url": first.URL + "/go", "method": "GET", "headers": hdr})
	if err != nil {
		t.Fatal(err)
	}
	if got != "" || strings.Contains(out, "other host") {
		t.Fatalf("followed a redirect to another host (Authorization there: %q):\n%s", got, out)
	}
	if !strings.Contains(out, "302") {
		t.Fatalf("the redirect answer is not shown:\n%s", out)
	}
	out, err = call(t, env, "http_request", map[string]any{"url": first.URL + "/local", "method": "GET"})
	if err != nil || !strings.Contains(out, "same host") {
		t.Fatalf("a redirect on the same host should be followed: %v\n%s", err, out)
	}
}

// run_tests and diagnostics know the build tools of Java, Scala, C#, C++ and
// shell projects, and a target still cannot carry shell text.
func TestProjectCommandsForMoreLanguages(t *testing.T) {
	action := func(root, tool, args string) (string, error) {
		t.Helper()
		env, dir := newEnv(t)
		for _, f := range strings.Fields(root) {
			write(t, dir, f, "x\n")
		}
		for _, tl := range More() {
			if tl.Name() == tool {
				act, err := tl.Action(env, []byte(args))
				return act.Command, err
			}
		}
		t.Fatalf("no tool %s", tool)
		return "", nil
	}
	for _, c := range []struct{ files, tool, args, want string }{
		{"pom.xml", "run_tests", `{}`, "mvn -q test"},
		{"pom.xml", "run_tests", `{"target":"OrderTest"}`, "mvn -q test -Dtest=OrderTest"},
		{"pom.xml", "diagnostics", `{}`, "mvn -q -DskipTests compile"},
		{"build.gradle gradlew", "run_tests", `{"target":"com.x.OrderTest"}`, "./gradlew test --tests com.x.OrderTest"},
		{"build.sbt", "run_tests", `{"target":"x.OrderSpec"}`, `sbt "testOnly x.OrderSpec"`},
		{"App.sln", "run_tests", `{}`, "dotnet test --nologo"},
		{"App.sln", "diagnostics", `{}`, "dotnet build --nologo"},
		{"CMakeLists.txt", "run_tests", `{"target":"unit"}`, "cmake -S . -B build && cmake --build build && ctest --test-dir build --output-on-failure -R unit"},
		{"deploy.sh", "diagnostics", `{}`, `for f in *.sh; do bash -n "$f" || exit 1; done`},
	} {
		if got, err := action(c.files, c.tool, c.args); err != nil || got != c.want {
			t.Errorf("%s %s %s: %q %v, want %q", c.files, c.tool, c.args, got, err, c.want)
		}
	}
	if _, err := action("deploy.sh", "run_tests", `{}`); err == nil || !strings.Contains(err.Error(), "shell scripts") {
		t.Errorf("tests of a folder of scripts: %v", err)
	}
	if _, err := action("pom.xml", "run_tests", `{"target":"X; rm -rf /"}`); err == nil {
		t.Error("a target with shell text was accepted")
	}
}
