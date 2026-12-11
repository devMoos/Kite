package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// A retried POST /sessions with the same Idempotency-Key makes one session,
// also when the retries arrive at once; and /v1 is the same API.
func TestIdempotencyKeyAndV1(t *testing.T) {
	cfg := config.Default()
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	ctx := context.Background()
	_, token, _ := st.CreateAPIKey(ctx, "a")
	_, other, _ := st.CreateAPIKey(ctx, "b")
	ws := t.TempDir()
	post := func(tok, path, key string, body map[string]any) (int, string, string) {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest("POST", path, &buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var sess store.Session
		_ = json.Unmarshal(rec.Body.Bytes(), &sess)
		return rec.Code, sess.ID, rec.Header().Get("Idempotent-Replay")
	}
	body := map[string]any{"workspace": ws}

	code, first, replay := post(token, "/sessions", "retry-1", body)
	if code != 201 || first == "" || replay != "" {
		t.Fatalf("first request: %d %q %q", code, first, replay)
	}
	code, again, replay := post(token, "/v1/sessions", "retry-1", body)
	if code != 201 || again != first || replay != "true" {
		t.Fatalf("the retry made another session: %d %q (first %q) replay %q", code, again, first, replay)
	}
	if code, _, _ := post(token, "/sessions", "retry-1", map[string]any{"workspace": ws, "mode": "cheap"}); code != 422 {
		t.Fatalf("the same key with another body: %d", code)
	}
	if _, id, _ := post(other, "/sessions", "retry-1", body); id == "" || id == first {
		t.Fatalf("another API key shares the idempotency key: %q", id)
	}
	if _, id, _ := post(token, "/sessions", "", body); id == "" || id == first {
		t.Fatalf("a request without the header was deduplicated: %q", id)
	}
	// a failed first request is forgotten: the retry may succeed
	if code, _, _ := post(token, "/sessions", "retry-2", map[string]any{"workspace": filepath.Join(ws, "missing")}); code != 400 {
		t.Fatalf("a missing workspace: %d", code)
	}
	if code, _, _ := post(token, "/sessions", "retry-2", map[string]any{"workspace": filepath.Join(ws, "missing")}); code != 400 {
		t.Fatalf("the failure was replayed as something else: %d", code)
	}

	// ten at once make one session
	var wg sync.WaitGroup
	ids := make([]string, 10)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, ids[i], _ = post(token, "/sessions", "burst", body)
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("concurrent retries made different sessions: %v", ids)
		}
	}

	// /v1 reaches the other routes too
	req := httptest.NewRequest("GET", "/v1/sessions/"+first, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /v1/sessions/{id}: %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/v1/api/health", nil)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /v1/api/health: %d", rec.Code)
	}
}
