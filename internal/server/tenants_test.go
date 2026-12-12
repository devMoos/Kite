package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// Tenants are kept apart on every route: a tenant's key gets 404 for another
// tenant's session and for the installation's, on each /sessions/{id}… route
// the server has; lists, audit, cost and notices show only its own; and what
// belongs to the installation as a whole is not there for it at all.
func TestTenantsAreKeptApart(t *testing.T) {
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	rootA, rootB, rootMain := t.TempDir(), t.TempDir(), t.TempDir()
	cfg.Server.WorkspaceRoots = []string{rootMain}
	cfg.Tenants = map[string]config.Tenant{"a": {WorkspaceRoots: []string{rootA}}, "b": {WorkspaceRoots: []string{rootB}}, "empty": {}}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()

	_, admin, _ := st.CreateAPIKey(ctx, "installation")
	keyA, tokA, err := st.CreateAPIKeyIn(ctx, "a", "a1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	keyA2, tokA2, _ := st.CreateAPIKeyIn(ctx, "a", "a2", "", store.RoleViewer)
	keyB, tokB, _ := st.CreateAPIKeyIn(ctx, "b", "b1", "", "")
	_, tokEmpty, _ := st.CreateAPIKeyIn(ctx, "empty", "e1", "", "")
	if _, _, err := st.CreateAPIKeyIn(ctx, "Not A Name", "x", "", ""); err == nil {
		t.Error("a tenant name with spaces was accepted")
	}

	mk := func(owner, ws string) *store.Session {
		sess := &store.Session{Title: "t", Workspace: ws, Mode: "auto", Permission: "workspace-write", APIKeyID: owner}
		if err := st.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Audit(ctx, store.AuditRecord{SessionID: sess.ID, Time: time.Now(), Tool: "run_shell", Decision: "allow"}); err != nil {
			t.Fatal(err)
		}
		return sess
	}
	sessA, sessB, sessCLI := mk(keyA.ID, rootA), mk(keyB.ID, rootB), mk("", rootMain)
	child := &store.Session{ParentID: sessB.ID, Title: "sub", Workspace: rootB, Mode: "auto", Permission: "workspace-write"}
	if err := st.CreateSession(ctx, child); err != nil {
		t.Fatal(err)
	}

	do := func(tok, method, path string, body any) *httptest.ResponseRecorder {
		buf := &bytes.Buffer{}
		if body != nil {
			_ = json.NewEncoder(buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// every session route, against a session of another tenant, of the
	// installation, and a subagent of another tenant
	routes := 0
	for _, route := range s.apiRoutes {
		method, path, _ := strings.Cut(route, " ")
		if !strings.HasPrefix(path, "/sessions/{id}") {
			continue
		}
		if strings.HasSuffix(path, "/events") {
			continue // a stream; the ownership check is the same middleware, tried below with format=json
		}
		routes++
		for name, foreign := range map[string]string{"another tenant's": sessB.ID, "the installation's": sessCLI.ID, "another tenant's subagent": child.ID} {
			p := strings.NewReplacer("{id}", foreign, "{aid}", "x", "{pid}", "1").Replace(path)
			if rec := do(tokA, method, p, map[string]any{"content": "hi", "decision": "deny"}); rec.Code != 404 {
				t.Errorf("%s %s on %s session: %d, want 404", method, path, name, rec.Code)
			}
		}
	}
	if routes < 10 {
		t.Fatalf("only %d session routes were tried", routes)
	}
	if rec := do(tokA, "GET", "/sessions/"+sessB.ID+"/events?format=json", nil); rec.Code != 404 {
		t.Errorf("events of another tenant's session: %d", rec.Code)
	}
	// the installation's key does not see into a tenant either
	if rec := do(admin, "GET", "/sessions/"+sessA.ID, nil); rec.Code != 404 {
		t.Errorf("the installation's key reads a tenant's session: %d", rec.Code)
	}
	if rec := do(tokB, "GET", "/sessions/"+sessA.ID, nil); rec.Code != 404 {
		t.Errorf("tenant b reads a session of tenant a: %d", rec.Code)
	}
	if rec := do(tokB, "GET", "/sessions/"+child.ID, nil); rec.Code != 200 {
		t.Errorf("tenant b reads its own subagent: %d", rec.Code)
	}
	// keys of one tenant share its sessions
	if rec := do(tokA2, "GET", "/sessions/"+sessA.ID, nil); rec.Code != 200 {
		t.Errorf("a second key of the tenant: %d", rec.Code)
	}
	if rec := do(tokA2, "DELETE", "/sessions/"+sessA.ID, nil); rec.Code != 403 {
		t.Errorf("roles still hold inside a tenant: viewer deleted with %d", rec.Code)
	}

	// what the installation owns is not there for a tenant
	for _, route := range s.apiRoutes {
		method, path, _ := strings.Cut(route, " ")
		open := !tenantRefuses("a", method, path)
		if strings.HasPrefix(path, "/sessions") || strings.HasSuffix(path, "/events") {
			continue
		}
		p := strings.NewReplacer("{name}", "x", "{id}", keyB.ID).Replace(path)
		rec := do(tokA, method, p, map[string]any{})
		if !open && rec.Code != 404 {
			t.Errorf("%s %s with a tenant's key: %d, want 404", method, path, rec.Code)
		}
		if open && rec.Code == 404 {
			t.Errorf("%s %s is meant to be open to a tenant: 404", method, path)
		}
		for _, leak := range []string{sessB.ID, sessCLI.ID, keyB.ID, rootB, rootMain} {
			if strings.Contains(rec.Body.String(), strings.ReplaceAll(leak, `\`, `\\`)) {
				t.Errorf("%s %s shows a tenant %q, which is not its own", method, path, leak)
			}
		}
	}

	// lists
	var list []store.Session
	_ = json.Unmarshal(do(tokA, "GET", "/sessions", nil).Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID != sessA.ID {
		t.Errorf("tenant a lists %d sessions, want its one", len(list))
	}
	_ = json.Unmarshal(do(admin, "GET", "/sessions", nil).Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID != sessCLI.ID {
		t.Errorf("the installation lists %d sessions, want the one nobody owns", len(list))
	}
	var recs []store.AuditRecord
	_ = json.Unmarshal(do(tokA, "GET", "/audit", nil).Body.Bytes(), &recs)
	if len(recs) != 1 || recs[0].SessionID != sessA.ID {
		t.Errorf("tenant a reads %d audit records, want its one", len(recs))
	}

	// where a tenant may work
	for ws, want := range map[string]int{rootB: 400, rootMain: 400, rootA: 201} {
		rec := do(tokA, "POST", "/sessions", map[string]any{"workspace": ws})
		if rec.Code != want {
			t.Errorf("tenant a creates a session in %s: %d, want %d (%s)", ws, rec.Code, want, rec.Body)
		}
	}
	if rec := do(admin, "POST", "/sessions", map[string]any{"workspace": rootA}); rec.Code != 400 {
		t.Errorf("the installation works in a tenant's directory: %d", rec.Code)
	}
	if rec := do(tokEmpty, "POST", "/sessions", map[string]any{"workspace": rootMain}); rec.Code != 400 {
		t.Errorf("a tenant with no directories started a session: %d", rec.Code)
	}

	// keys over the API
	if rec := do(admin, "POST", "/keys", map[string]any{"name": "n", "tenant": "nope"}); rec.Code != 400 {
		t.Errorf("a key for a tenant that is not configured: %d", rec.Code)
	}
	rec := do(admin, "POST", "/keys", map[string]any{"name": "n", "tenant": "b"})
	var made struct {
		Key store.APIKey `json:"key"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != 201 || made.Key.Tenant != "b" {
		t.Errorf("a key for tenant b: %d %s", rec.Code, rec.Body)
	}
	_ = keyA2
}
