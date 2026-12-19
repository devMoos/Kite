package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// The OpenAPI document names every route the server registers and nothing
// else, every schema it points at exists, and it needs no key to read.
func TestOpenAPIMatchesTheRoutes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()

	registered := map[string]bool{}
	for _, r := range s.apiRoutes {
		registered[r] = true
		if d, ok := routeDocs[r]; !ok || d.Summary == "" || d.Tag == "" {
			t.Errorf("route %s is not described in routeDocs", r)
		}
	}
	for r := range routeDocs {
		if !registered[r] {
			t.Errorf("routeDocs describes %s, which is not a route", r)
		}
	}
	// the source agrees with what was registered (the list is not empty by accident)
	if fromSource := apiRoutes(t); len(fromSource) != len(s.apiRoutes) {
		t.Errorf("%d routes in the source, %d registered", len(fromSource), len(s.apiRoutes))
	}

	for _, path := range []string{"/openapi.json", "/v1/openapi.json"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s without a key: %d", path, rec.Code)
		}
		var doc struct {
			OpenAPI string                            `json:"openapi"`
			Paths   map[string]map[string]interface{} `json:"paths"`
			Comp    struct {
				Schemas map[string]interface{} `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		ops := 0
		for _, item := range doc.Paths {
			ops += len(item)
		}
		if doc.OpenAPI != "3.0.3" || ops != len(s.apiRoutes)+len(s.openRoutes) {
			t.Fatalf("%s: version %q, %d operations for %d routes and %d open ones", path, doc.OpenAPI, ops, len(s.apiRoutes), len(s.openRoutes))
		}
		for _, r := range append(append([]string(nil), s.apiRoutes...), s.openRoutes...) {
			method, p, _ := strings.Cut(r, " ")
			if doc.Paths[p][strings.ToLower(method)] == nil {
				t.Errorf("%s is not in %s", r, path)
			}
		}
		for _, ref := range strings.Split(rec.Body.String(), `"$ref":"#/components/schemas/`)[1:] {
			name := ref[:strings.Index(ref, `"`)]
			if _, ok := doc.Comp.Schemas[name]; !ok {
				t.Errorf("the document points at schema %s, which it does not define", name)
			}
		}
		post := doc.Paths["/sessions"]["post"].(map[string]interface{})
		if post["x-kite-role"] != "operator" || doc.Paths["/keys"]["post"].(map[string]interface{})["x-kite-role"] != "admin" ||
			doc.Paths["/sessions"]["get"].(map[string]interface{})["x-kite-role"] != "viewer" {
			t.Error("the least role of a route is not what the role check enforces")
		}
	}
}

// GET /sessions and GET /audit hand out pages: every item once, in order, and
// no Next-Cursor after the last.
func TestCursorPages(t *testing.T) {
	cfg := config.Default()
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
	key, token, _ := st.CreateAPIKey(ctx, "k")
	_, otherToken, _ := st.CreateAPIKey(ctx, "other")
	ws := os.TempDir()
	want := []string{}
	for i := 0; i < 7; i++ {
		sess := &store.Session{Title: fmt.Sprintf("s%d", i), Workspace: ws, Mode: "auto", Permission: "workspace-write", APIKeyID: key.ID}
		if err := st.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Millisecond) // the order is by time of change, in milliseconds
		for j := 0; j < 2; j++ {
			if _, err := st.Audit(ctx, store.AuditRecord{SessionID: sess.ID, Time: time.Now(), Tool: "run_shell", Decision: "allow"}); err != nil {
				t.Fatal(err)
			}
		}
		want = append([]string{sess.ID}, want...) // newest first
	}
	get := func(tok, path string) (*httptest.ResponseRecorder, []map[string]any) {
		req := httptest.NewRequest("GET", path, &bytes.Buffer{})
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var list []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		return rec, list
	}
	walk := func(base string, size int) []string {
		var ids []string
		cursor := ""
		for page := 0; page < 20; page++ {
			path := fmt.Sprintf("%s?limit=%d", base, size)
			if cursor != "" {
				path += "&before=" + cursor
			}
			rec, list := get(token, path)
			if rec.Code != 200 || len(list) > size {
				t.Fatalf("%s: %d, %d items", path, rec.Code, len(list))
			}
			for _, it := range list {
				ids = append(ids, fmt.Sprint(it["id"]))
			}
			if cursor = rec.Header().Get("Next-Cursor"); cursor == "" {
				return ids
			}
		}
		t.Fatalf("%s: pages never end", base)
		return nil
	}
	if got := walk("/sessions", 3); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("sessions in pages of 3:\n got %v\nwant %v", got, want)
	}
	if got := walk("/v1/sessions", 7); len(got) != 7 {
		t.Errorf("a page exactly as long as the list: %d items", len(got))
	}
	audit := walk("/audit", 4)
	seen := map[string]bool{}
	for i, id := range audit {
		var cur, prev int
		fmt.Sscan(id, &cur)
		if i > 0 {
			fmt.Sscan(audit[i-1], &prev)
		}
		if seen[id] || (i > 0 && cur >= prev) {
			t.Fatalf("audit pages repeat or are out of order at %d: %v", i, audit)
		}
		seen[id] = true
	}
	if len(audit) != 14 {
		t.Errorf("audit in pages of 4: %d records, want 14", len(audit))
	}
	// another key's pages do not show these
	if _, list := get(otherToken, "/sessions?limit=3"); len(list) != 0 {
		t.Errorf("another key sees %d of the sessions", len(list))
	}
	if rec, _ := get(token, "/sessions?before=nonsense"); rec.Code != 400 {
		t.Errorf("a cursor that is not one: %d", rec.Code)
	}
}

// The routes without the key check (sign-in, webhooks, health) are in the
// document too, and none is registered around open(), where it would be
// left out of it.
func TestOpenRoutesAreDocumented(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	registered := map[string]bool{}
	for _, r := range s.openRoutes {
		registered[r] = true
		if d, ok := openRouteDocs[r]; !ok || d.Summary == "" || d.Tag == "" {
			t.Errorf("open route %s is not described in openRouteDocs", r)
		}
	}
	for r := range openRouteDocs {
		if !registered[r] {
			t.Errorf("openRouteDocs describes %s, which is not a route", r)
		}
	}
	for _, want := range []string{"GET /api/health", "POST /auth/password/login", "POST /hooks/{name}", "GET /openapi.json"} {
		if !registered[want] {
			t.Errorf("%s is not among the open routes", want)
		}
	}
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`\bm\.Handle(Func)?\("([^"]+)"`)
	for _, m := range direct.FindAllStringSubmatch(string(src), -1) {
		if m[2] != "GET /" && !strings.Contains(m[0], "pattern") {
			t.Errorf("%s is registered on the mux directly, past the document", m[2])
		}
	}
}
