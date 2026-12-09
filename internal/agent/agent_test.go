package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
)

// fakeProvider is an OpenAI-compatible streaming server driven by a script.
type fakeProvider struct {
	mu       sync.Mutex
	main     int
	requests []llm.Request
	script   func(n int, req llm.Request) (text string, calls []llm.ToolCall)
	aux      func(kind string, req llm.Request) string
}

func (f *fakeProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req llm.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	sys := ""
	if len(req.Messages) > 0 {
		sys = req.Messages[0].Content
	}
	var text string
	var calls []llm.ToolCall
	switch {
	case strings.HasPrefix(sys, "You are Kite"):
		f.main++
		text, calls = f.script(f.main, req)
	case strings.Contains(sys, "intent compiler"):
		text = f.aux("compile", req)
	case strings.Contains(sys, "world model"):
		text = f.aux("foresight", req)
	case strings.Contains(sys, "reflection step"):
		text = f.aux("reflect", req)
	case strings.Contains(sys, "review a code change"):
		text = f.aux("review", req)
	default:
		text = f.aux("other", req)
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	// stream text in two chunks
	if text != "" {
		half := len(text) / 2
		for _, part := range []string{text[:half], text[half:]} {
			send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": part}}}})
		}
	}
	for i, c := range calls {
		// split arguments across chunks like real providers do
		args := c.Function.Arguments
		mid := len(args) / 2
		send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
			map[string]any{"index": i, "id": c.ID, "type": "function", "function": map[string]any{"name": c.Function.Name, "arguments": args[:mid]}}}}}}})
		send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
			map[string]any{"index": i, "function": map[string]any{"arguments": args[mid:]}}}}}}})
	}
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": finish}}})
	send(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 1000, "completion_tokens": 100, "prompt_cache_hit_tokens": 600}})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func call(id, name string, args any) llm.ToolCall {
	b, _ := json.Marshal(args)
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(b)}}
}

func testConfig(url string) *config.Config {
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: url, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "fake-1", ContextWindow: 100000, Price: config.Price{Input: 1, CachedInput: 0.1, Output: 2}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}, "local": {"fake"}}
	return cfg
}

// eachIsolation runs a test without OS isolation and, where this machine can
// isolate commands, with it. A test whose outcome depends on whether a
// command is stopped beforehand or put right afterwards asserts both.
func eachIsolation(t *testing.T, run func(t *testing.T, iso string, plan sandbox.IsolationPlan)) {
	t.Helper()
	t.Run("none", func(t *testing.T) { run(t, "none", sandbox.IsolationPlan{Mode: sandbox.IsolationNone}) })
	plan, err := sandbox.ResolveIsolation("auto")
	if err != nil || !plan.ConfinesWrites() {
		if os.Getenv("KITE_REQUIRE_ISOLATION") == "1" {
			t.Fatalf("OS isolation is required here but is not active: %+v %v", plan, err)
		}
		return
	}
	t.Run(plan.Mode, func(t *testing.T) { run(t, "auto", plan) })
}

type recordingSink struct {
	mu     sync.Mutex
	events []Event
}

func (r *recordingSink) add(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recordingSink) types() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]int{}
	for _, e := range r.events {
		out[e.Type]++
	}
	return out
}

func TestEndToEndRepairLoop(t *testing.T) {
	fake := &fakeProvider{}
	fake.aux = func(kind string, req llm.Request) string {
		switch kind {
		case "compile":
			return `{"goal":"create hello.txt greeting","deliverables":["hello.txt"],
			  "postconditions":[{"description":"greeting written","check":"file_contains:hello.txt::Hello Kite"}],
			  "constraints":["only touch hello.txt"],"risky_actions":[],"acceptance_criteria":[],"parallel_subtasks":[],"critical":false}`
		case "reflect":
			return `{"summary":"needed one repair","lessons":["Write the file before claiming completion."]}`
		}
		return `{}`
	}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		switch n {
		case 1:
			return "", []llm.ToolCall{
				call("c1", "update_plan", map[string]any{"steps": []map[string]string{{"title": "write hello.txt", "status": "in_progress"}}}),
				call("c2", "write_file", map[string]any{"path": "../escape.txt", "content": "pwned"}),
			}
		case 2:
			return "All done!", nil // premature: verification must catch it
		case 3:
			last := req.Messages[len(req.Messages)-1].Content
			if !strings.Contains(last, "verification FAILED") {
				panic("repair prompt missing: " + last)
			}
			return "", []llm.ToolCall{call("c3", "write_file", map[string]any{"path": "hello.txt", "content": "Hello Kite\n"})}
		default:
			return "Created hello.txt with the greeting.", nil
		}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	parent := t.TempDir()
	ws := filepath.Join(parent, "project")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	deps := Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}
	ctx := context.Background()
	a, err := New(ctx, deps, ws, "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Create hello.txt containing a greeting and verify it")
	if err != nil {
		t.Fatalf("run failed: %v (state %s)", err, res.State)
	}
	if res.State != StateDone || !res.Verified || res.Repairs != 1 {
		t.Fatalf("unexpected result: state=%s verified=%v repairs=%d report=%s", res.State, res.Verified, res.Repairs, res.VerifyReport)
	}
	data, err := os.ReadFile(filepath.Join(ws, "hello.txt"))
	if err != nil || string(data) != "Hello Kite\n" {
		t.Fatalf("hello.txt: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(parent, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("write outside the workspace was executed")
	}
	if len(res.Changes) != 1 || res.Changes[0].Path != "hello.txt" || !res.Changes[0].Created {
		t.Fatalf("changes: %+v", res.Changes)
	}
	if res.CostUSD <= 0 {
		t.Fatal("cost not tracked")
	}

	audit, _ := st.ListAudit(ctx, res.SessionID, 100)
	denied := false
	for _, r := range audit {
		if r.Tool == "write_file" && r.Decision == "deny" && r.Outcome == "not executed" {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("denial not in audit log: %+v", audit)
	}
	types := sink.types()
	for _, want := range []string{"spec", "schedule", "route", "state", "plan", "tool_call", "policy", "tool_result", "verify", "file_changed", "usage", "done", "delta", "memory"} {
		if types[want] == 0 {
			t.Errorf("no %q event (got %v)", want, types)
		}
	}
	// state machine checkpoints were written
	if state, _, err := st.LastCheckpoint(ctx, res.SessionID); err != nil || state != "done" {
		t.Fatalf("checkpoint: %s %v", state, err)
	}
	// learned lesson is in procedural memory and appears in the next run's prompt
	mems, _ := st.ListMemories(ctx, a.Workspace(), []string{"lesson"}, 10)
	if len(mems) != 1 {
		t.Fatalf("lessons: %+v", mems)
	}
	rows, _ := st.CostBy(ctx, "total", store.CostFilter{SessionID: res.SessionID})
	if len(rows) != 1 || rows[0].CacheHitRate() < 0.59 {
		t.Fatalf("cache accounting: %+v", rows)
	}

	// resume: the session continues with full history and memory
	b, err := Resume(ctx, Deps{Config: deps.Config, Store: st}, res.SessionID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.main = 100 // script default: final answer
	before := len(fake.requests)
	fake.mu.Unlock()
	if _, err := b.Run(ctx, "what did you change?"); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	last := fake.requests[len(fake.requests)-1]
	fake.mu.Unlock()
	if len(fake.requests) <= before || len(last.Messages) < 8 {
		t.Fatalf("resume did not carry history: %d messages", len(last.Messages))
	}
	if !strings.Contains(last.Messages[len(last.Messages)-1].Content, "Write the file before claiming completion.") {
		t.Fatal("learned lesson not injected into the next run")
	}
}

func TestBudgetStopsRun(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		return "", []llm.ToolCall{call(fmt.Sprint("c", n), "list_files", map[string]any{})}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, _ := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	defer st.Close()
	cfg := testConfig(srv.URL)
	a, err := New(context.Background(), Deps{Config: cfg, Store: st}, t.TempDir(), "workspace-write", Options{BudgetUSD: 0.003, NoCompile: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "fix the bug")
	if err == nil || res.State != StateFailed || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("expected budget stop, got %v state=%s", err, res.State)
	}
}

func TestParallelReadOnlyToolsAndMasking(t *testing.T) {
	msgs := []llm.Message{{Role: "system", Content: "s"}}
	for i := 0; i < 10; i++ {
		msgs = append(msgs, llm.Message{Role: "tool", Content: strings.Repeat("x", 5000)})
	}
	out := maskObservations(append([]llm.Message(nil), msgs...), 6, 1200)
	masked := 0
	for _, m := range out {
		if strings.Contains(m.Content, "masked by Kite") {
			masked++
		}
	}
	if masked != 4 {
		t.Fatalf("masked %d, want 4", masked)
	}
	// masking is deterministic: same input, same output (keeps the provider cache prefix stable)
	again := maskObservations(append([]llm.Message(nil), msgs...), 6, 1200)
	for i := range out {
		if out[i].Content != again[i].Content {
			t.Fatal("masking is not deterministic")
		}
	}
}
