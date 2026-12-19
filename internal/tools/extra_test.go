package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/policy"
	_ "modernc.org/sqlite"
)

func callX(t *testing.T, env *Env, name string, args any) (string, error) {
	t.Helper()
	for _, tool := range Extra() {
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

func actionX(t *testing.T, env *Env, name string, args any) policy.Action {
	t.Helper()
	for _, tool := range Extra() {
		if tool.Name() == name {
			b, _ := json.Marshal(args)
			act, err := tool.Action(env, b)
			if err != nil {
				t.Fatalf("%s action: %v", name, err)
			}
			return act
		}
	}
	t.Fatalf("no tool %s", name)
	return policy.Action{}
}

func TestRepoMapAndFindSymbol(t *testing.T) {
	env, root := newEnv(t)
	write(t, root, "cmd/main.go", "package main\n\nfunc main() { Greet(\"x\") }\n")
	write(t, root, "lib/greet.go", "package lib\n\ntype Greeter struct{}\n\n// Greet says hello.\nfunc Greet(name string) string { return \"hi \" + name }\n\nfunc (g Greeter) Greeting() string { return Greet(\"you\") }\n")
	write(t, root, "web/app.ts", "export function greetUser(n: string) { return n }\nclass Panel {}\nconst other = Greet\n")
	write(t, root, "node_modules/x/index.js", "function Greet() {}\n")
	write(t, root, "README.md", "Greet people\n")

	out, err := callX(t, env, "repo_map", map[string]any{})
	if err != nil || !strings.HasPrefix(out, "3 source files") || !strings.Contains(out, "lib/\n  greet.go (9 lines): Greeter, Greet, Greeting") ||
		!strings.Contains(out, "app.ts (4 lines): greetUser, Panel") || strings.Contains(out, "node_modules") {
		t.Fatalf("repo_map: %v\n%s", err, out)
	}
	if out, _ = callX(t, env, "repo_map", map[string]any{"path": "lib", "symbols": 1}); !strings.Contains(out, "greet.go (9 lines): Greeter +2") || strings.Contains(out, "main.go") {
		t.Fatalf("repo_map subdir: %s", out)
	}
	out, err = callX(t, env, "find_symbol", map[string]any{"name": "Greet"})
	if err != nil || !strings.Contains(out, "Definitions (1):\n  lib/greet.go:6:") || !strings.Contains(out, "References (4):") ||
		!strings.Contains(out, "cmd/main.go:3:") || !strings.Contains(out, "web/app.ts:3:") || strings.Contains(out, "Greeter struct") || strings.Contains(out, "node_modules") {
		t.Fatalf("find_symbol: %v\n%s", err, out)
	}
	if out, _ = callX(t, env, "find_symbol", map[string]any{"name": "Nope"}); !strings.HasPrefix(out, "no symbol named Nope") {
		t.Fatalf("find_symbol miss: %s", out)
	}
	if _, err = callX(t, env, "find_symbol", map[string]any{"name": "a b"}); err == nil {
		t.Fatal("find_symbol accepted a non-identifier")
	}
}

func TestGitTools(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	env, root := newEnv(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "Tester")
	run("config", "commit.gpgsign", "false")
	write(t, root, "a.txt", "one\n")
	run("add", "a.txt")
	run("commit", "-q", "-m", "first")
	write(t, root, "a.txt", "one\ntwo\n")
	write(t, root, "b.txt", "bee\n")
	write(t, root, "c.txt", "not this one\n")
	run("add", "c.txt") // staged by the user: git_commit must leave it alone

	act := actionX(t, env, "git_commit", map[string]any{"message": "second", "paths": []string{"a.txt", "b.txt"}})
	if act.Kind != policy.KindExec || act.Command != `git commit -m "second" -- a.txt b.txt` {
		t.Fatalf("commit action: %+v", act)
	}
	if out, err := callX(t, env, "git_commit", map[string]any{"message": "second\n\nbody", "paths": []string{"a.txt", "b.txt"}}); err != nil {
		t.Fatalf("git_commit: %v %s", err, out)
	}
	if _, err := callX(t, env, "git_commit", map[string]any{"message": "x", "paths": []string{"../outside.txt"}}); err == nil {
		t.Fatal("committed a path outside the workspace")
	}
	files, _ := git(context.Background(), env, "show", "--name-only", "--pretty=format:", "HEAD")
	if files != "a.txt\nb.txt" {
		t.Fatalf("commit contains %q", files)
	}
	if st, _ := git(context.Background(), env, "status", "--porcelain"); st != "A  c.txt" {
		t.Fatalf("status after commit: %q", st)
	}

	out, err := callX(t, env, "git_log", map[string]any{})
	if err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, "Tester  second") || !strings.Contains(out, "first") {
		t.Fatalf("git_log: %v %q", err, out)
	}
	if out, _ = callX(t, env, "git_log", map[string]any{"path": "b.txt"}); strings.Contains(out, "first") {
		t.Fatalf("git_log path: %q", out)
	}
	if out, _ = callX(t, env, "git_show", map[string]any{"path": "a.txt"}); !strings.Contains(out, "+two") {
		t.Fatalf("git_show: %q", out)
	}
	if out, _ = callX(t, env, "git_show", map[string]any{"rev": "HEAD~1", "path": "a.txt", "file_only": true}); out != "one" {
		t.Fatalf("git_show file: %q", out)
	}
	if _, err = callX(t, env, "git_show", map[string]any{"rev": "--output=/tmp/x"}); err == nil {
		t.Fatal("git_show accepted an option as rev")
	}
	if out, _ = callX(t, env, "git_blame", map[string]any{"path": "a.txt", "start": 2, "end": 2}); !strings.Contains(out, "two") || strings.Contains(out, "one") {
		t.Fatalf("git_blame: %q", out)
	}
	if act := actionX(t, env, "git_branch", map[string]any{}); act.Kind != policy.KindRead {
		t.Fatalf("listing branches should be a read: %+v", act)
	}
	if out, err = callX(t, env, "git_branch", map[string]any{"name": "feature/x"}); err != nil {
		t.Fatalf("git_branch: %v %s", err, out)
	}
	if cur, _ := git(context.Background(), env, "branch", "--show-current"); cur != "feature/x" {
		t.Fatalf("on branch %q", cur)
	}
	if _, err = callX(t, env, "git_branch", map[string]any{"name": "main"}); err != nil {
		t.Fatal(err)
	}
	if out, _ = callX(t, env, "git_branch", map[string]any{}); !strings.Contains(out, "* main") || !strings.Contains(out, "feature/x") {
		t.Fatalf("branch list: %q", out)
	}
}

func TestBackgroundProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	env, _ := newEnv(t)
	if _, err := callX(t, env, "start_process", map[string]any{"command": "sleep 30"}); err == nil {
		t.Fatal("start_process without a process table must fail")
	}
	env.Procs = NewProcs()
	out, err := callX(t, env, "start_process", map[string]any{"command": "echo ready; sleep 30", "wait_sec": 1})
	if err != nil || !strings.HasPrefix(out, "process p1: running") || !strings.Contains(out, "ready") {
		t.Fatalf("start: %v %q", err, out)
	}
	out, _ = callX(t, env, "start_process", map[string]any{"command": "echo bye; exit 3", "wait_sec": 5})
	if !strings.HasPrefix(out, "process p2: exited with code 3") || !strings.Contains(out, "bye") {
		t.Fatalf("short process: %q", out)
	}
	if l := env.Procs.List(); len(l) != 2 || !l[0].Running || l[1].Running || l[1].Exit != 3 {
		t.Fatalf("list: %+v", l)
	}
	if out, _ = callX(t, env, "process_output", map[string]any{"id": "p1"}); !strings.Contains(out, "running") {
		t.Fatalf("output: %q", out)
	}
	if _, err = callX(t, env, "process_output", map[string]any{"id": "p9"}); err == nil {
		t.Fatal("unknown id accepted")
	}
	began := time.Now()
	out, err = callX(t, env, "stop_process", map[string]any{"id": "p1"})
	if err != nil || !strings.Contains(out, "exited") || time.Since(began) > 4*time.Second {
		t.Fatalf("stop: %v %q", err, out)
	}
	for i := 0; i < maxProcs; i++ {
		if _, err := callX(t, env, "start_process", map[string]any{"command": "sleep 30", "wait_sec": 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = callX(t, env, "start_process", map[string]any{"command": "sleep 30"}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("limit: %v", err)
	}
	env.Procs.StopAll()
	for _, p := range env.Procs.List() {
		if p.Running {
			t.Fatalf("%s still running after StopAll", p.ID)
		}
	}
}

func TestWebSearchBackends(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/ddg":
			got = append(got, "ddg:"+r.PostForm.Get("q"))
			_, _ = w.Write([]byte(`<div class="result"><h2><a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F&amp;rut=abc">The <b>Go</b> docs</a></h2>
<a class="result__snippet" href="x">Learn <b>Go</b> &amp; more</a></div>
<div class="result"><a class="result__a" href="https://example.com/two">Second</a></div>`))
		case "/brave":
			got = append(got, "brave:"+r.URL.Query().Get("q")+":"+r.Header.Get("X-Subscription-Token"))
			_, _ = w.Write([]byte(`{"web":{"results":[{"title":"Brave hit","url":"https://b.example","description":"<strong>desc</strong>"}]}}`))
		case "/tavily":
			got = append(got, "tavily:"+r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"results":[{"title":"Tavily hit","url":"https://t.example","content":"body"}]}`))
		default:
			http.Error(w, "quota", http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	env, _ := newEnv(t)

	if act := actionX(t, env, "web_search", map[string]any{"query": "x"}); act.Kind != policy.KindNetwork || act.URL != "https://html.duckduckgo.com/html/" {
		t.Fatalf("default action: %+v", act)
	}
	env.Search = &SearchConfig{Provider: "brave", Key: "k"}
	if act := actionX(t, env, "web_search", map[string]any{"query": "x"}); act.URL != "https://api.search.brave.com/res/v1/web/search" {
		t.Fatalf("brave action: %+v", act)
	}

	env.Search = &SearchConfig{BaseURL: srv.URL + "/ddg"}
	out, err := callX(t, env, "web_search", map[string]any{"query": "go docs"})
	if err != nil || out != "1. The Go docs\n   https://go.dev/doc/\n   Learn Go & more\n2. Second\n   https://example.com/two\n" {
		t.Fatalf("ddg: %v %q", err, out)
	}
	if out, _ = callX(t, env, "web_search", map[string]any{"query": "go docs", "limit": 1}); strings.Contains(out, "Second") {
		t.Fatalf("limit ignored: %q", out)
	}
	env.Search = &SearchConfig{Provider: "brave", Key: "bkey", BaseURL: srv.URL + "/brave"}
	if out, err = callX(t, env, "web_search", map[string]any{"query": "q1"}); err != nil || !strings.Contains(out, "1. Brave hit\n   https://b.example\n   desc") {
		t.Fatalf("brave: %v %q", err, out)
	}
	env.Search = &SearchConfig{Provider: "tavily", Key: "tkey", BaseURL: srv.URL + "/tavily"}
	if out, err = callX(t, env, "web_search", map[string]any{"query": "q2"}); err != nil || !strings.Contains(out, "Tavily hit") {
		t.Fatalf("tavily: %v %q", err, out)
	}
	env.Search = &SearchConfig{BaseURL: srv.URL + "/down"}
	if _, err = callX(t, env, "web_search", map[string]any{"query": "q"}); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("error status: %v", err)
	}
	want := []string{"ddg:go docs", "ddg:go docs", "brave:q1:bkey", "tavily:Bearer tkey"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests: %v", got)
	}
}

func TestRenderPage(t *testing.T) {
	env, _ := newEnv(t)
	if _, err := callX(t, env, "render_page", map[string]any{"url": "file:///etc/passwd"}); err == nil {
		t.Fatal("render_page accepted a file URL")
	}
	if FindChrome() == "" {
		if p := "/opt/pw-browsers/chromium"; exists2(p) {
			if m, _ := filepath.Glob(p + "-*/chrome-linux*/chrome"); len(m) > 0 {
				t.Setenv("KITE_CHROME", m[0])
			}
		}
	}
	if FindChrome() == "" {
		t.Setenv("KITE_CHROME", "")
		if _, err := callX(t, env, "render_page", map[string]any{"url": "http://127.0.0.1:1/"}); err == nil || !strings.Contains(err.Error(), "no Chrome") {
			t.Fatalf("without a browser: %v", err)
		}
		t.Skip("no Chrome or Chromium on this machine")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><div id="app">loading</div><script>setTimeout(() => { document.getElementById("app").textContent = "rendered by " + (6 * 7); }, 50)</script></body></html>`))
	}))
	defer srv.Close()
	out, err := callX(t, env, "render_page", map[string]any{"url": srv.URL, "wait_ms": 1500})
	if err != nil && err.Error() == ErrBrowserSandbox {
		t.Skip("Chrome is installed, but this system does not let it start its sandbox")
	}
	if err != nil || !strings.Contains(out, "rendered by 42") || strings.Contains(out, "setTimeout") {
		t.Fatalf("render: %v %q", err, out)
	}
	if out, _ = callX(t, env, "render_page", map[string]any{"url": srv.URL, "html": true}); !strings.Contains(out, `<div id="app">rendered by 42</div>`) {
		t.Fatalf("render html: %q", out)
	}
}

func exists2(p string) bool { _, err := os.Stat(p); return err == nil }

func TestSQLiteQueryIsReadOnly(t *testing.T) {
	env, root := newEnv(t)
	path := filepath.Join(root, "data.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE users(id INTEGER PRIMARY KEY, name TEXT, note TEXT); INSERT INTO users(name, note) VALUES('ann', NULL), ('bob', 'two' || char(10) || 'lines'), ('cy', 'x')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	out, err := callX(t, env, "sqlite_query", map[string]any{"path": "data.db"})
	if err != nil || out != "table | columns\nusers | id INTEGER, name TEXT, note TEXT\n" {
		t.Fatalf("schema: %v %q", err, out)
	}
	out, err = callX(t, env, "sqlite_query", map[string]any{"path": "data.db", "sql": "select name, note from users order by id", "limit": 2})
	if err != nil || out != "name | note\nann | NULL\nbob | two\\nlines\n… more rows (limit 2)\n" {
		t.Fatalf("select: %v %q", err, out)
	}
	for _, bad := range []string{"DELETE FROM users", "insert into users(name) values('x')", "  drop table users"} {
		if _, err := callX(t, env, "sqlite_query", map[string]any{"path": "data.db", "sql": bad}); err == nil {
			t.Fatalf("%q ran", bad)
		}
	}
	// a write hidden behind an allowed keyword is stopped by the read-only connection
	if _, err := callX(t, env, "sqlite_query", map[string]any{"path": "data.db", "sql": "WITH x AS (SELECT 1) DELETE FROM users"}); err == nil {
		t.Fatal("a CTE delete ran")
	}
	if out, _ = callX(t, env, "sqlite_query", map[string]any{"path": "data.db", "sql": "select count(*) as n from users"}); out != "n\n3\n" {
		t.Fatalf("rows after write attempts: %q", out)
	}
	if _, err := callX(t, env, "sqlite_query", map[string]any{"path": "missing.db"}); err == nil {
		t.Fatal("missing database accepted")
	}
}

func TestCheckpoints(t *testing.T) {
	env, root := newEnv(t)
	write(t, root, "a.txt", "a0\n")
	edit := func(rel, content string) {
		abs := filepath.Join(root, rel)
		env.Changes.Before(abs)
		write(t, root, rel, content)
	}
	if _, err := callX(t, env, "restore_checkpoint", map[string]any{"name": "none"}); err == nil {
		t.Fatal("restored an unknown checkpoint")
	}
	edit("a.txt", "a1\n")
	edit("new.txt", "n1\n")
	if out, err := callX(t, env, "checkpoint", map[string]any{"name": "safe"}); err != nil || out != `checkpoint "safe" saved (2 changed files)` {
		t.Fatalf("checkpoint: %v %q", err, out)
	}
	edit("a.txt", "a2\n")
	edit("late.txt", "late\n") // first touched after the checkpoint
	env.Changes.Before(filepath.Join(root, "new.txt"))
	_ = os.Remove(filepath.Join(root, "new.txt"))

	act := actionX(t, env, "restore_checkpoint", map[string]any{"name": "safe"})
	if act.Kind != policy.KindWrite || len(act.Paths) != 3 {
		t.Fatalf("restore action: %+v", act)
	}
	out, err := callX(t, env, "restore_checkpoint", map[string]any{"name": "safe"})
	if err != nil || out != `restored checkpoint "safe" (3 files rewritten)` {
		t.Fatalf("restore: %v %q", err, out)
	}
	if read(root, "a.txt") != "a1\n" || read(root, "new.txt") != "n1\n" || exists2(filepath.Join(root, "late.txt")) {
		t.Fatalf("after restore: a=%q new=%q late=%v", read(root, "a.txt"), read(root, "new.txt"), exists2(filepath.Join(root, "late.txt")))
	}
	// undo still returns to the very beginning
	if err := env.Changes.Undo(); err != nil {
		t.Fatal(err)
	}
	if read(root, "a.txt") != "a0\n" || exists2(filepath.Join(root, "new.txt")) {
		t.Fatal("undo after a restore did not return to the original state")
	}
}

func TestCalc(t *testing.T) {
	for expr, want := range map[string]string{
		"0.1 + 0.2":              "0.3",
		"2 * (3 + 4) - 5":        "9",
		"1234567890123 * 987654": "1219325914951541442",
		"10 / 4":                 "2.5",
		"1 / 3":                  "0.333333333333… (1/3)",
		"17 % 5":                 "2",
		"-3 + +5":                "2",
		"pow(2, 100)":            "1267650600228229401496703205376",
		"pow(2, -2)":             "0.25",
		"sqrt(144) + abs(-2)":    "14",
		"max(1, 7.5, 3)":         "7.5",
		"round(3.14159, 2)":      "3.14",
		"19.99 * 3":              "59.97",
	} {
		if got, err := Calc(expr); err != nil || got != want {
			t.Errorf("Calc(%q) = %q, %v; want %q", expr, got, err, want)
		}
	}
	for _, bad := range []string{"1 / 0", "5 % 0", "foo + 1", "os.Exit(1)", "1 +", `"a" + "b"`, "sqrt(-1)", "pow(0, -1)", "1 << 3"} {
		if got, err := Calc(bad); err == nil {
			t.Errorf("Calc(%q) = %q, want an error", bad, got)
		}
	}
}

// Kite's own git calls run no hook and no fsmonitor program: either could
// have been written into .git by something that ran isolated, to be run later
// without isolation.
func TestGitRunsNoHooks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	env, root := newEnv(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "Tester")
	run("config", "commit.gpgsign", "false")
	hook := "#!/bin/sh\necho ran > hook-ran.txt\n"
	for _, name := range []string{"pre-commit", "post-commit"} {
		if err := os.WriteFile(filepath.Join(root, ".git", "hooks", name), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run("config", "core.fsmonitor", filepath.ToSlash(filepath.Join(root, ".git", "hooks", "pre-commit")))
	write(t, root, "a.txt", "one\n")
	if _, err := git(context.Background(), env, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if out, err := git(context.Background(), env, "commit", "-q", "-m", "first"); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	if _, err := git(context.Background(), env, "status", "--short"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "hook-ran.txt")); err == nil {
		t.Error("a git call of Kite's ran a program named by the repository")
	}
	// the same commit by plain git does run the hook: the test would notice
	// if hooks never ran here at all
	write(t, root, "b.txt", "two\n")
	run("-c", "core.fsmonitor=false", "add", "b.txt")
	run("-c", "core.fsmonitor=false", "commit", "-q", "-m", "second")
	if _, err := os.Stat(filepath.Join(root, "hook-ran.txt")); err != nil {
		t.Skip("hooks do not run on this machine, so the first half proved nothing")
	}
}
