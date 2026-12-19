package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	cfg.Server.WorkspaceRoots = []string{os.TempDir()} // tests work in temp directories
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
	if rec := do("POST", "/sessions", map[string]any{"workspace": t.TempDir(), "invariants": []string{"delete everything"}}, true); rec.Code != 400 {
		t.Fatalf("an unknown invariant must be refused, got %d", rec.Code)
	}
	rec := do("POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": "what is this project?", "invariants": []string{"no_network", "no_write:secrets/**"}}, true)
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
			// a question with nothing to check ends unverified, never done
			if got.Session.Status != "unverified" {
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
	var tr struct {
		OK         bool  `json:"ok"`
		Facts      int   `json:"facts"`
		Violations []any `json:"violations"`
	}
	if rec := do("GET", "/sessions/"+sess.ID+"/trajectory", nil, true); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tr) != nil || !tr.OK || tr.Facts == 0 || tr.Violations == nil {
		t.Fatalf("trajectory: %d %s", rec.Code, rec.Body)
	}
	if rec := do("GET", "/sessions/nope/trajectory", nil, true); rec.Code != 404 {
		t.Fatalf("trajectory unknown: %d", rec.Code)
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
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, "src"), 0o755)
	_ = os.MkdirAll(filepath.Join(proj, "node_modules", "x"), 0o755)
	_ = os.WriteFile(filepath.Join(proj, "src", "main.go"), []byte("package main"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, "README.md"), []byte("hi"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, ".env"), []byte("SECRET=1"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, "node_modules", "x", "main.js"), []byte(""), 0o644)
	rec = do("GET", "/files?workspace="+url.QueryEscape(proj)+"&q=main", nil, true)
	var fl struct{ Files []string }
	_ = json.Unmarshal(rec.Body.Bytes(), &fl)
	if rec.Code != 200 || len(fl.Files) != 1 || fl.Files[0] != "src/main.go" {
		t.Fatalf("files: %d %s", rec.Code, rec.Body)
	}
	rec = do("GET", "/files?workspace="+url.QueryEscape(proj), nil, true)
	_ = json.Unmarshal(rec.Body.Bytes(), &fl)
	if len(fl.Files) != 2 || fl.Files[0] != "README.md" {
		t.Fatalf("files (no query): %s", rec.Body)
	}
	if rec := do("GET", "/files?workspace=relative", nil, true); rec.Code != 400 {
		t.Fatalf("files relative: %d", rec.Code)
	}
	if rec := do("GET", "/", nil, false); rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("Kite")) {
		t.Fatalf("dashboard: %d", rec.Code)
	}
	time.Sleep(200 * time.Millisecond) // let the follow-up run finish before the temp dirs go away
	s.Shutdown()
}

func TestLimiter(t *testing.T) {
	l := newLimiter(2)
	//lint:ignore SA4000 each allow call takes a token
	if !l.allow("k") || !l.allow("k") || l.allow("k") {
		t.Fatal("token bucket")
	}
}

func TestSkillsAPI(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	skillCfg := config.Default()
	skillCfg.Server.WorkspaceRoots = []string{os.TempDir()}
	h := New(agent.Deps{Config: skillCfg, Store: st, KiteDir: t.TempDir()}).Handler()
	_, token, _ := st.CreateAPIKey(context.Background(), "test")
	ws := t.TempDir()
	do := func(method, path string, body any, remote string) (int, string) {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	const local = "127.0.0.1:5000"
	q := "?workspace=" + url.QueryEscape(ws)
	if code, body := do("POST", "/skills", map[string]any{"name": "Bad Name", "workspace": ws}, local); code != 400 {
		t.Fatalf("bad name: %d %s", code, body)
	}
	if code, body := do("POST", "/skills", map[string]any{"name": "deploy", "description": "How we deploy", "workspace": ws}, "203.0.113.9:5000"); code != 403 {
		t.Fatalf("remote create should be refused: %d %s", code, body)
	}
	if code, body := do("POST", "/skills", map[string]any{"name": "deploy", "description": "How we deploy", "workspace": ws}, local); code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	code, body := do("GET", "/skills"+q, nil, local)
	if code != 200 || !strings.Contains(body, `"name": "deploy"`) || !strings.Contains(body, `"source": "project"`) || !strings.Contains(body, "How we deploy") {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body := do("GET", "/skills/deploy"+q, nil, local); code != 200 || !strings.Contains(body, "Steps the agent should follow") {
		t.Fatalf("show: %d %s", code, body)
	}
	if code, _ := do("GET", "/skills/deploy", nil, local); code != 404 {
		t.Fatalf("without the workspace the project skill should not be found: %d", code)
	}
}
