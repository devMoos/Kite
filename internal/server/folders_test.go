package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestFolders(t *testing.T) {
	home := t.TempDir()
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(parts ...string) string {
		p := filepath.Join(append([]string{real}, parts...)...)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write := func(path string) {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("Documents")
	app := mk("code", "app")
	write(filepath.Join(app, "go.mod"))
	mk("code", "app", "internal") // inside a project: not a project of its own
	web := mk("code", "deep", "er", "web")
	os.MkdirAll(filepath.Join(web, ".git"), 0o755)
	mk("code", "node_modules", "pkg")
	write(filepath.Join(real, "code", "node_modules", "pkg", "package.json"))
	mk(".hidden", "secret")
	write(filepath.Join(real, ".hidden", "secret", "go.mod"))
	mk("notes")

	cfg := config.Default()
	cfg.Server.WorkspaceRoots = []string{real}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})

	// the root, with familiar places
	code, got := setupCall(t, s.listFolders, "GET", "/folders", "", false)
	if code != 200 || got["path"] != real {
		t.Fatalf("root: %d %v", code, got)
	}
	names := func(list any) string {
		var out []string
		for _, d := range list.([]any) {
			out = append(out, d.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	if n := names(got["dirs"]); n != "code,Documents,notes" {
		t.Fatalf("root folders: %q", n)
	}
	if !strings.Contains(names(got["places"]), "Documents") {
		t.Fatalf("places: %v", got["places"])
	}

	// a project is marked and listed first
	code, got = setupCall(t, s.listFolders, "GET", "/folders?path="+filepath.Join(real, "code"), "", false)
	if code != 200 || names(got["dirs"]) != "app,deep" || got["parent"] != real {
		t.Fatalf("code: %d %v", code, got)
	}
	if d := got["dirs"].([]any)[0].(map[string]any); d["project"] != true {
		t.Fatalf("app not marked: %v", d)
	}

	// nothing outside the roots
	outside := t.TempDir()
	if code, _ := setupCall(t, s.listFolders, "GET", "/folders?path="+outside, "", false); code != 403 {
		t.Fatalf("outside: %d", code)
	}
	if code, _ := setupCall(t, s.listFolders, "GET", "/folders?path="+filepath.Join(real, "code", "..", ".."), "", false); code != 403 {
		t.Fatalf("climbing out: %d", code)
	}

	// projects found without looking: not hidden ones, not dependencies, not a project's own folders
	code, got = setupCall(t, s.findProjects, "GET", "/folders/projects", "", false)
	if code != 200 {
		t.Fatalf("projects: %d %v", code, got)
	}
	var paths []string
	for _, p := range got["projects"].([]any) {
		paths = append(paths, p.(map[string]any)["path"].(string))
	}
	joined := strings.Join(paths, "|")
	if len(paths) != 2 || !strings.Contains(joined, app) || !strings.Contains(joined, web) {
		t.Fatalf("found: %v", paths)
	}

	// the system dialog: only from this computer, and only inside the roots
	saved := folderDialog
	defer func() { folderDialog = saved }()
	answer := app
	folderDialog = func(ctx context.Context, start string) (*exec.Cmd, func(string) string) {
		return helperEcho(ctx, answer), strings.TrimSpace
	}
	if code, _ := setupCall(t, s.pickFolder, "POST", "/folders/pick", "", true); code != 403 {
		t.Fatalf("remote pick: %d", code)
	}
	if code, got := setupCall(t, s.pickFolder, "POST", "/folders/pick", "", false); code != 200 || got["path"] != app {
		t.Fatalf("pick: %d %v", code, got)
	}
	answer = ""
	if _, got := setupCall(t, s.pickFolder, "POST", "/folders/pick", "", false); got["cancelled"] != true {
		t.Fatalf("cancel: %v", got)
	}
	answer = outside
	if code, got := setupCall(t, s.pickFolder, "POST", "/folders/pick", "", false); code != 403 || !strings.Contains(got["error"].(string), "outside") {
		t.Fatalf("outside pick: %d %v", code, got)
	}
	folderDialog = func(context.Context, string) (*exec.Cmd, func(string) string) { return nil, nil }
	if code, _ := setupCall(t, s.pickFolder, "POST", "/folders/pick", "", false); code != 501 {
		t.Fatalf("no dialog: %d", code)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:1"
	if s.canPickFolder(r) {
		t.Fatal("can pick without a dialog")
	}
}

// helperEcho is a command that prints text: the test binary itself, run as
// a helper process.
func helperEcho(ctx context.Context, text string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperEcho")
	cmd.Env = append(os.Environ(), "KITE_HELPER_ECHO=1", "KITE_HELPER_TEXT="+text)
	return cmd
}

func TestHelperEcho(t *testing.T) {
	if os.Getenv("KITE_HELPER_ECHO") != "1" {
		return
	}
	os.Stdout.WriteString(os.Getenv("KITE_HELPER_TEXT") + "\n")
	os.Exit(0)
}

// A project is made on the server from the browser: inside the roots only,
// with a plain name, and a repository address that cannot carry options.
func TestNewFolder(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	cfg.Server.WorkspaceRoots = []string{root}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	_, key, err := st.CreateAPIKey(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/folders/new", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := post(`{"name":"shop"}`); rec.Code != 201 {
		t.Fatalf("new folder: %d %s", rec.Code, rec.Body)
	}
	if st, err := os.Stat(filepath.Join(root, "shop")); err != nil || !st.IsDir() {
		t.Fatal("the folder was not made in the first root")
	}
	if rec := post(`{"name":"shop"}`); rec.Code != 409 {
		t.Fatalf("an existing folder: %d", rec.Code)
	}
	for _, body := range []string{`{"name":"../up"}`, `{"name":"a/b"}`, `{"name":""}`, `{"name":"-x"}`,
		`{"name":"x","git":"ssh://host/repo"}`, `{"name":"x","git":"--upload-pack=touch /tmp/x"}`, `{"name":"x","git":"https://user:pw@host/repo"}`, `{"name":"x","git":"file:///etc"}`} {
		if rec := post(body); rec.Code != 400 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := post(`{"name":"y","parent":` + strconv.Quote(filepath.Dir(root)) + `}`); rec.Code != 403 {
		t.Fatalf("a folder outside the roots: %d %s", rec.Code, rec.Body)
	}
}
