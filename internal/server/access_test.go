package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func accessServer(t *testing.T) (*Server, *store.Store) {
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
	return New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()}), st
}

func request(s *Server, method, path, token string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// One API key cannot read, steer or even detect another key's session.
func TestSessionsBelongToTheirKey(t *testing.T) {
	s, st := accessServer(t)
	ctx := context.Background()
	_, keyA, _ := st.CreateAPIKey(ctx, "a")
	_, keyB, _ := st.CreateAPIKey(ctx, "b")

	rec := request(s, "POST", "/sessions", keyA, map[string]any{"workspace": t.TempDir()})
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var sess store.Session
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)

	for _, c := range []struct{ method, path string }{
		{"GET", "/sessions/" + sess.ID},
		{"GET", "/sessions/" + sess.ID + "/events?format=json"},
		{"GET", "/sessions/" + sess.ID + "/cost"},
		{"GET", "/sessions/" + sess.ID + "/diff"},
		{"GET", "/sessions/" + sess.ID + "/audit"},
		{"GET", "/sessions/" + sess.ID + "/trajectory"},
		{"GET", "/sessions/" + sess.ID + "/receipt"},
		{"GET", "/sessions/" + sess.ID + "/approvals"},
		{"GET", "/sessions/" + sess.ID + "/processes"},
		{"POST", "/sessions/" + sess.ID + "/messages"},
		{"POST", "/sessions/" + sess.ID + "/cancel"},
		{"POST", "/sessions/" + sess.ID + "/revert"},
		{"POST", "/sessions/" + sess.ID + "/approvals/apr_x"},
	} {
		if got := request(s, c.method, c.path, keyB, map[string]any{"content": "hi", "decision": "once"}).Code; got != 404 {
			t.Errorf("key B: %s %s = %d, want 404", c.method, c.path, got)
		}
	}
	if got := request(s, "GET", "/sessions/"+sess.ID, keyA, nil).Code; got != 200 {
		t.Errorf("owner cannot read its own session: %d", got)
	}
	// an unknown id and someone else's id look the same
	if a, b := request(s, "GET", "/sessions/ses_nope", keyB, nil), request(s, "GET", "/sessions/"+sess.ID, keyB, nil); a.Body.String() != b.Body.String() {
		t.Errorf("a foreign session is distinguishable from a missing one: %s vs %s", a.Body, b.Body)
	}

	var list []store.Session
	_ = json.Unmarshal(request(s, "GET", "/sessions", keyB, nil).Body.Bytes(), &list)
	for _, x := range list {
		if x.ID == sess.ID {
			t.Error("key B sees key A's session in the list")
		}
	}
	_ = json.Unmarshal(request(s, "GET", "/sessions", keyA, nil).Body.Bytes(), &list)
	if len(list) != 1 {
		t.Errorf("owner's list: %+v", list)
	}

	// a session nobody owns (started from the CLI) stays visible to every key
	cli := &store.Session{Workspace: t.TempDir(), Mode: "auto", Permission: "ask"}
	if err := st.CreateSession(ctx, cli); err != nil {
		t.Fatal(err)
	}
	if got := request(s, "GET", "/sessions/"+cli.ID, keyB, nil).Code; got != 200 {
		t.Errorf("an unowned session is hidden: %d", got)
	}
}

func TestWorkspaceMustBeUnderAnAllowedRoot(t *testing.T) {
	s, st := accessServer(t)
	_, key, _ := st.CreateAPIKey(context.Background(), "a")
	outside := "/etc"
	if _, err := os.Stat(outside); err != nil {
		outside = os.Getenv("SystemRoot")
	}
	if rec := request(s, "POST", "/sessions", key, map[string]any{"workspace": outside}); rec.Code != 400 || !strings.Contains(rec.Body.String(), "workspace_roots") {
		t.Fatalf("workspace %s: %d %s", outside, rec.Code, rec.Body)
	}
	for _, path := range []string{"/files?workspace=" + outside, "/memory?workspace=" + outside, "/guards?workspace=" + outside} {
		if rec := request(s, "GET", path, key, nil); rec.Code != 400 {
			t.Errorf("GET %s = %d, want 400", path, rec.Code)
		}
	}
	// a link inside an allowed root that points out of it is judged by its target
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(outside, link) == nil {
		if rec := request(s, "POST", "/sessions", key, map[string]any{"workspace": link}); rec.Code != 400 {
			t.Errorf("a symlink out of the root was accepted: %d", rec.Code)
		}
	}
	if rec := request(s, "POST", "/sessions", key, map[string]any{"workspace": t.TempDir()}); rec.Code != 201 {
		t.Errorf("a workspace under the root was refused: %d %s", rec.Code, rec.Body)
	}
}

func TestBadKeysAreRateLimitedByAddress(t *testing.T) {
	s, st := accessServer(t)
	_, key, _ := st.CreateAPIKey(context.Background(), "a")
	limited := false
	for i := 0; i < 60; i++ {
		if request(s, "GET", "/sessions", "kite_wrong", nil).Code == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("sixty wrong keys from one address were all answered")
	}
	// while that address is locked out, even a valid key waits
	if got := request(s, "GET", "/sessions", key, nil).Code; got != 429 {
		t.Errorf("locked-out address was served: %d", got)
	}
}

func TestStreamToken(t *testing.T) {
	s, st := accessServer(t)
	_, key, _ := st.CreateAPIKey(context.Background(), "a")
	rec := request(s, "POST", "/auth/stream-token", key, nil)
	var out struct {
		Token string `json:"stream_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 201 || !strings.HasPrefix(out.Token, "kst_") {
		t.Fatalf("issue: %d %s", rec.Code, rec.Body)
	}
	if k := s.streams.key(out.Token); k == nil {
		t.Fatal("fresh token not accepted")
	}
	// it opens streams only: not a general credential
	if got := request(s, "GET", "/sessions?stream_token="+out.Token, "", nil).Code; got != 401 {
		t.Errorf("stream token worked on a non-stream route: %d", got)
	}
	if got := request(s, "GET", "/sessions/ses_x/events?stream_token=kst_bogus", "", nil).Code; got != 401 {
		t.Errorf("bogus stream token: %d", got)
	}
}
