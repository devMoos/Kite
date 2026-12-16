package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/hooks"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

func hookServer(t *testing.T) (*Server, *store.Store, string) {
	t.Helper()
	llmSrv := fakeLLM()
	t.Cleanup(llmSrv.Close)
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	_, key, _ := st.CreateAPIKey(context.Background(), "k")
	return New(agent.Deps{Config: cfg, Store: st, KiteDir: dir, Vault: vault.Open(dir)}), st, key
}

func send(s *Server, method, path, key, from string, hdr http.Header, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header[k] = v
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.RemoteAddr = from
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// A webhook: added only from the machine itself, started only by a signed
// delivery, once per delivery, for the events it lists.
func TestWebhookStartsARunOnlyWhenSigned(t *testing.T) {
	s, st, key := hookServer(t)
	ws := t.TempDir()
	const local, remote = "127.0.0.1:5000", "203.0.113.9:5000"
	add, _ := json.Marshal(map[string]any{"name": "gh", "kind": "github", "workspace": ws, "task": "Triage {{event}}.", "events": []string{"issues"}})
	if got := send(s, "POST", "/hooks", key, remote, nil, add).Code; got != 403 {
		t.Fatalf("hook added from another machine: %d", got)
	}
	full, _ := json.Marshal(map[string]any{"name": "x", "kind": "github", "workspace": ws, "task": "t", "permission": "full"})
	if got := send(s, "POST", "/hooks", key, local, nil, full).Code; got != 400 {
		t.Fatalf("full permission accepted: %d", got)
	}
	rec := send(s, "POST", "/hooks", key, local, nil, add)
	if rec.Code != 201 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	var made struct {
		Secret string       `json:"secret"`
		Hook   hooks.Public `json:"hook"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if !strings.HasPrefix(made.Secret, "khs_") || made.Hook.Permission != "read-only" {
		t.Fatalf("made: %s", rec.Body)
	}
	if got := send(s, "POST", "/hooks", key, local, nil, add).Code; got != 409 {
		t.Errorf("second hook with the same name: %d", got)
	}
	// the list never shows the secret
	rec = send(s, "GET", "/hooks", key, remote, nil, nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), made.Secret) || !strings.Contains(compactJSON(rec.Body.Bytes()), `"path":"/hooks/gh"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	h := &hooks.Hook{Name: "gh", Kind: "github", Secret: made.Secret}
	body := []byte(`{"action":"opened","issue":{"title":"Crash on start"}}`)
	now := time.Now()
	// no key, no signature: refused; a missing hook looks the same
	if got := send(s, "POST", "/hooks/gh", "", remote, http.Header{"X-Github-Event": {"issues"}}, body).Code; got != 401 {
		t.Errorf("unsigned delivery: %d", got)
	}
	if got := send(s, "POST", "/hooks/nope", "", remote, hooks.Sign(h, body, now, "issues", "d0"), body).Code; got != 401 {
		t.Errorf("delivery to a missing hook: %d", got)
	}
	// an event the hook does not list starts nothing
	rec = send(s, "POST", "/hooks/gh", "", remote, hooks.Sign(h, []byte(`{}`), now, "push", "d1"), []byte(`{}`))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ignored") {
		t.Errorf("unlisted event: %d %s", rec.Code, rec.Body)
	}
	if got := send(s, "POST", "/hooks/gh", "", remote, hooks.Sign(h, []byte(`{}`), now, "ping", "d2"), []byte(`{}`)).Code; got != 200 {
		t.Errorf("ping: %d", got)
	}
	rec = send(s, "POST", "/hooks/gh", "", remote, hooks.Sign(h, body, now, "issues", "d3"), body)
	if rec.Code != 202 {
		t.Fatalf("signed delivery: %d %s", rec.Code, rec.Body)
	}
	var started struct {
		Session string `json:"session_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	sess, err := st.GetSession(context.Background(), started.Session)
	// the server keeps the resolved path (/var -> /private/var on macOS, short names on Windows)
	realWS, _ := filepath.EvalSymlinks(ws)
	if err != nil || sess.Permission != "read-only" || (sess.Workspace != ws && sess.Workspace != realWS) {
		t.Fatalf("session: %+v %v", sess, err)
	}
	// the same delivery again starts nothing
	rec = send(s, "POST", "/hooks/gh", "", remote, hooks.Sign(h, body, now, "issues", "d3"), body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Errorf("repeated delivery: %d %s", rec.Code, rec.Body)
	}
	// and so does the same signed delivery under an id it did not have: the
	// id is in a header the signature does not cover
	rec = send(s, "POST", "/hooks/gh", "", remote, hooks.Sign(h, body, now, "issues", "d3-again"), body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Errorf("a delivery replayed under a new id: %d %s", rec.Code, rec.Body)
	}
	// the session records which delivery started it
	deadline := time.Now().Add(5 * time.Second)
	for {
		evs, _ := st.ListEvents(context.Background(), started.Session, 0, 100)
		found := false
		for _, e := range evs {
			found = found || (e.Type == "hook" && strings.Contains(string(mustJSON(e)), `"delivery":"d3"`))
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no hook event in the session")
		}
		time.Sleep(20 * time.Millisecond)
	}
	rec = send(s, "GET", "/hooks", key, remote, nil, nil)
	if !strings.Contains(compactJSON(rec.Body.Bytes()), `"result":"duplicate"`) {
		t.Errorf("last delivery not shown: %s", rec.Body)
	}
	if got := send(s, "DELETE", "/hooks/gh", key, remote, nil, nil).Code; got != 403 {
		t.Errorf("removed from another machine: %d", got)
	}
	if got := send(s, "DELETE", "/hooks/gh", key, local, nil, nil).Code; got != 200 {
		t.Errorf("remove: %d", got)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func compactJSON(b []byte) string {
	var buf bytes.Buffer
	_ = json.Compact(&buf, b)
	return buf.String()
}
