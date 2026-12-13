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

// The built-in agents are listed, and a task that starts with @name runs
// under that agent's brief: the model is told the role, and the task's events
// say which agent took it. A task without the address is left as it was.
func TestATaskAddressedToAnAgent(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		prompts = append(prompts, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"Nothing to report."},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	cfg.Server.RatePerMinute = 100000 // the test asks for the status often
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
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

	var listed struct {
		Agents []struct {
			Name        string   `json:"name"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Apps        []string `json:"apps"`
		} `json:"agents"`
	}
	rec := do("GET", "/agents", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != 200 || len(listed.Agents) < 20 {
		t.Fatalf("the agents: %d %v %s", rec.Code, err, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "You review code") {
		t.Error("the list carries the agents' instructions")
	}

	// run starts a task and returns its event types and what the model was sent
	run := func(task string) (types string, sent string) {
		t.Helper()
		mu.Lock()
		prompts = nil
		mu.Unlock()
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
		var evs []store.Event
		_ = json.Unmarshal(do("GET", "/sessions/"+sess.ID+"/events?format=json", nil).Body.Bytes(), &evs)
		var names []string
		for _, e := range evs {
			if e.Type == "agent" {
				raw, _ := json.Marshal(e.Data)
				names = append(names, "agent:"+string(raw))
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(names, " "), strings.Join(prompts, "\n")
	}

	evs, sent := run("@Reviewer look at what changed")
	if !strings.Contains(evs, `"name":"reviewer"`) || strings.Count(evs, "agent:") != 1 {
		t.Errorf("the events of a task for @reviewer: %s", evs)
	}
	if !strings.Contains(sent, "You are working as @reviewer") || !strings.Contains(sent, "look at what changed") || strings.Contains(sent, "Composio") {
		t.Errorf("the model was not given the reviewer's brief, or was told about services it has no use for")
	}
	// an agent that works with services is told how to reach them
	evs, sent = run("@inbox what is unread?")
	if !strings.Contains(evs, `"apps":["gmail"]`) || !strings.Contains(sent, "through Composio") || !strings.Contains(sent, "list_connected_accounts") {
		t.Errorf("a task for @inbox: events %s", evs)
	}
	// no address, or the name of something else: an ordinary task
	for _, task := range []string{"look at what changed", "@main.go has a bug, find it", "ask @reviewer later"} {
		if evs, sent := run(task); evs != "" || strings.Contains(sent, "You are working as") {
			t.Errorf("%q was taken for an agent's task: %s", task, evs)
		}
	}
}
