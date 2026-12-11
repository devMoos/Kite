package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// apiRoutes reads every route registered behind the key check from the
// package's own source, so that a route added later is tested too.
func apiRoutes(t *testing.T) [][2]string {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`\bapi\("([A-Z]+) ([^"]+)"`)
	seen := map[string]bool{}
	var out [][2]string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			if !seen[m[1]+" "+m[2]] {
				seen[m[1]+" "+m[2]] = true
				out = append(out, [2]string{m[1], m[2]})
			}
		}
	}
	if len(out) < 40 {
		t.Fatalf("found only %d routes in the source: the pattern no longer matches how routes are registered", len(out))
	}
	return out
}

// A viewer key can make no request that changes anything, on any route. An
// operator key can work with sessions and nothing else. A key without a role
// is what every key was before roles: an admin.
func TestKeyRoles(t *testing.T) {
	cfg := config.Default()
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	cfg.Server.RatePerMinute = 100000
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()
	do := func(token, method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	_, admin, _ := st.CreateAPIKey(ctx, "admin")
	_, viewer, err := st.CreateAPIKeyWith(ctx, "viewer", "", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	_, operator, _ := st.CreateAPIKeyWith(ctx, "operator", "", store.RoleOperator)
	if _, _, err := st.CreateAPIKeyWith(ctx, "x", "", "owner"); err == nil {
		t.Error("a key was made with a role that does not exist")
	}

	fill := regexp.MustCompile(`\{[^}]+\}`)
	changing, sessionRoutes := 0, 0
	for _, route := range apiRoutes(t) {
		method, path := route[0], fill.ReplaceAllString(route[1], "x1")
		if method == "GET" {
			continue // reading is open to every role; some of it streams or asks the network
		}
		if path == "/auth/stream-token" {
			if rec := do(viewer, method, path, nil); rec.Code == 403 {
				t.Errorf("a viewer cannot get a stream token, so cannot follow events: %s", rec.Body.String())
			}
			continue
		}
		changing++
		for _, prefix := range []string{"", "/v1"} {
			if rec := do(viewer, method, prefix+path, map[string]any{}); rec.Code != 403 || !strings.Contains(rec.Body.String(), "viewer") {
				t.Errorf("a viewer's %s %s: %d %s", method, prefix+path, rec.Code, rec.Body.String())
			}
		}
		rec := do(operator, method, path, map[string]any{})
		refused := rec.Code == 403 && strings.Contains(rec.Body.String(), "operator")
		forSessions := path == "/sessions" || strings.HasPrefix(path, "/sessions/") || path == "/notifications/read"
		if forSessions {
			sessionRoutes++
		}
		if refused == forSessions {
			t.Errorf("an operator's %s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
	}
	if changing < 30 || sessionRoutes < 5 {
		t.Fatalf("checked %d changing routes, %d of them for sessions: too few to mean anything", changing, sessionRoutes)
	}

	// reading works for all three
	for name, token := range map[string]string{"viewer": viewer, "operator": operator, "admin": admin} {
		if rec := do(token, "GET", "/sessions", nil); rec.Code != 200 {
			t.Errorf("%s GET /sessions: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	// an admin makes keys with a role over the API; the role is stored and enforced
	rec := do(admin, "POST", "/keys", map[string]any{"name": "ci", "role": "viewer"})
	var made struct {
		Key   store.APIKey `json:"key"`
		Token string       `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != 201 || made.Key.Role != store.RoleViewer {
		t.Fatalf("POST /keys with a role: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(made.Token, "POST", "/sessions", map[string]any{"workspace": os.TempDir()}); rec.Code != 403 {
		t.Errorf("a viewer key made over the API started a session: %d", rec.Code)
	}
	if rec := do(admin, "POST", "/keys", map[string]any{"name": "ci", "role": "root"}); rec.Code != 400 {
		t.Errorf("POST /keys with an unknown role: %d %s", rec.Code, rec.Body.String())
	}
	// the role can be changed, and a key without one is listed without one
	if ok, err := st.SetAPIKeyRole(ctx, made.Key.ID, store.RoleOperator); err != nil || !ok {
		t.Fatalf("set role: %v %v", ok, err)
	}
	if rec := do(made.Token, "POST", "/sessions", map[string]any{}); rec.Code == 403 {
		t.Errorf("a key changed to operator is still refused: %s", rec.Body.String())
	}
	if _, err := st.SetAPIKeyRole(ctx, made.Key.ID, "root"); err == nil {
		t.Error("a key was given a role that does not exist")
	}
}
