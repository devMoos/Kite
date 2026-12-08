package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func fakeLLM() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Hello from Kite"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func TestAPI(t *testing.T) {
	llmSrv := fakeLLM()
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	h := s.Handler()
	_, token, _ := st.CreateAPIKey(context.Background(), "test")

	do := func(method, path string, body any, auth bool) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("GET", "/sessions", nil, false); rec.Code != 401 {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
	if rec := do("POST", "/sessions", map[string]any{"workspace": t.TempDir(), "permission": "full"}, true); rec.Code != 403 {
		t.Fatalf("permission cap: %d %s", rec.Code, rec.Body)
	}
	rec := do("POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": "what is this project?"}, true)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var sess store.Session
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)

	deadline := time.Now().Add(10 * time.Second)
	for {
		var got struct {
			Busy    bool          `json:"busy"`
			Session store.Session `json:"session"`
		}
		_ = json.Unmarshal(do("GET", "/sessions/"+sess.ID, nil, true).Body.Bytes(), &got)
		if !got.Busy && got.Session.Status != "running" && got.Session.Status != "idle" {
			if got.Session.Status != "done" {
				t.Fatalf("status %s", got.Session.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("task did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var evs []store.Event
	_ = json.Unmarshal(do("GET", "/sessions/"+sess.ID+"/events?format=json", nil, true).Body.Bytes(), &evs)
	if len(evs) == 0 || evs[len(evs)-1].Type != "done" {
		t.Fatalf("events: %+v", evs)
	}
	var c map[string]any
	_ = json.Unmarshal(do("GET", "/sessions/"+sess.ID+"/cost", nil, true).Body.Bytes(), &c)
	if c["total"] == nil {
		t.Fatalf("cost: %v", c)
	}
	if rec := do("POST", "/sessions/"+sess.ID+"/messages", map[string]any{"content": "and now?"}, true); rec.Code != 202 {
		t.Fatalf("message: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/sessions/"+sess.ID+"/approvals/apr_x", map[string]any{"decision": "allow"}, true); rec.Code != 404 {
		t.Fatalf("unknown approval: %d", rec.Code)
	}
	for _, p := range []string{"/cost", "/audit", "/models", "/plugins", "/keys"} {
		if rec := do("GET", p, nil, true); rec.Code != 200 {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if body := do("GET", "/models", nil, true).Body.String(); !strings.Contains(body, `"cached_input"`) {
		t.Fatalf("model prices not serialised with json names: %s", body)
	}
	var cost map[string]any
	_ = json.Unmarshal(do("GET", "/cost", nil, true).Body.Bytes(), &cost)
	if b, ok := cost["budget"].(map[string]any); !ok || b["daily_usd"] == nil {
		t.Fatalf("cost budget: %v", cost["budget"])
	}
	rec = do("POST", "/keys", map[string]any{"name": "ci"}, true)
	var created struct {
		Token string       `json:"token"`
		Key   store.APIKey `json:"key"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec.Code != 201 || !strings.HasPrefix(created.Token, "kite_") {
		t.Fatalf("create key: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/keys/"+created.Key.ID+"/revoke", nil, true); rec.Code != 200 {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	if _, err := st.VerifyAPIKey(context.Background(), created.Token); err == nil {
		t.Fatal("revoked key still verifies")
	}
	if rec := do("POST", "/keys/nope/revoke", nil, true); rec.Code != 404 {
		t.Fatalf("revoke unknown: %d", rec.Code)
	}
	if rec := do("GET", "/", nil, false); rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("Kite")) {
		t.Fatalf("dashboard: %d", rec.Code)
	}
	time.Sleep(200 * time.Millisecond) // let the follow-up run finish before the temp dirs go away
	s.Shutdown()
}

func TestLimiter(t *testing.T) {
	l := newLimiter(2)
	if !l.allow("k") || !l.allow("k") || l.allow("k") {
		t.Fatal("token bucket")
	}
}
