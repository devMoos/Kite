package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// A run started over the API reaches the configured collector as a trace:
// the run and its model call, without the task.
func TestARunIsTraced(t *testing.T) {
	llmSrv := fakeLLM()
	defer llmSrv.Close()
	var mu sync.Mutex
	var bodies []string
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer collector.Close()

	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	cfg.Server.RatePerMinute = 100000 // the test asks for the status often
	cfg.Telemetry = config.Telemetry{TracesTo: collector.URL + "/v1/traces"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	h := s.Handler()
	_, token, _ := st.CreateAPIKey(context.Background(), "test")
	do := func(method, path string, body any) *httptest.ResponseRecorder {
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
	const task = "what is the PRIVATE-QUESTION here?"
	rec := do("POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": task})
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var sess store.Session
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	// the first run on a machine can take a while: it finds out how commands are isolated
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var got struct {
			Busy    bool          `json:"busy"`
			Session store.Session `json:"session"`
		}
		rec := do("GET", "/sessions/"+sess.ID, nil)
		if rec.Code != 200 {
			t.Fatalf("the session: %d %s", rec.Code, rec.Body)
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if !got.Busy && got.Session.Status != "running" && got.Session.Status != "idle" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the task did not finish")
		}
	}
	s.Shutdown() // sends what is left
	if w, d, why := s.tracer.Status(); w != 0 || d != 0 || why != "" {
		t.Fatalf("after shutdown: %d waiting, %d given up, %q", w, d, why)
	}

	mu.Lock()
	all := strings.Join(bodies, "\n")
	mu.Unlock()
	if strings.Contains(all, "PRIVATE-QUESTION") || strings.Contains(all, "Hello from Kite") {
		t.Fatalf("the task or the answer went to the collector: %s", all)
	}
	type span struct {
		TraceID      string `json:"traceId"`
		SpanID       string `json:"spanId"`
		ParentSpanID string `json:"parentSpanId"`
		Name         string `json:"name"`
	}
	var spans []span
	for _, b := range bodies {
		var body struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []span `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal([]byte(b), &body); err != nil {
			t.Fatalf("the collector got something that is not JSON: %v", err)
		}
		for _, rs := range body.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}
	var root *span
	models := 0
	for i := range spans {
		if spans[i].Name == "kite run" {
			if root != nil {
				t.Fatal("two root spans for one run")
			}
			root = &spans[i]
		}
	}
	if root == nil {
		t.Fatalf("no root span among %+v", spans)
	}
	for _, sp := range spans {
		if sp.Name == "model fake" {
			models++
			if sp.TraceID != root.TraceID || sp.ParentSpanID != root.SpanID {
				t.Errorf("a model call outside the run's trace: %+v", sp)
			}
		}
	}
	if models == 0 || !strings.Contains(all, sess.ID) {
		t.Errorf("%d model calls in the trace, session id there: %v; spans %+v", models, strings.Contains(all, sess.ID), spans)
	}
}
