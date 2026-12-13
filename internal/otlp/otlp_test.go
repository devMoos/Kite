package otlp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
)

type gotSpan struct {
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId"`
	Name         string `json:"name"`
	Kind         int    `json:"kind"`
	Start        string `json:"startTimeUnixNano"`
	End          string `json:"endTimeUnixNano"`
	Attributes   []struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	} `json:"attributes"`
	Status struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
}

func (s gotSpan) attr(key string) any {
	for _, a := range s.Attributes {
		if a.Key == key {
			for _, v := range a.Value {
				return v
			}
		}
	}
	return nil
}

type collector struct {
	mu      sync.Mutex
	spans   []gotSpan
	bodies  []string
	service string
	auth    string
	fail    bool
	srv     *httptest.Server
}

func newCollector(t *testing.T) *collector {
	c := &collector{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.fail {
			w.WriteHeader(503)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("the request: %s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		var body struct {
			ResourceSpans []struct {
				Resource struct {
					Attributes []struct {
						Key   string         `json:"key"`
						Value map[string]any `json:"value"`
					} `json:"attributes"`
				} `json:"resource"`
				ScopeSpans []struct {
					Spans []gotSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("the body is not JSON: %v", err)
		}
		c.bodies = append(c.bodies, string(raw))
		c.auth = r.Header.Get("Authorization")
		for _, rs := range body.ResourceSpans {
			for _, a := range rs.Resource.Attributes {
				if a.Key == "service.name" {
					c.service, _ = a.Value["stringValue"].(string)
				}
			}
			for _, ss := range rs.ScopeSpans {
				c.spans = append(c.spans, ss.Spans...)
			}
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// A run becomes one trace: a root span and below it the model calls, the
// tool calls, the subagents and the verification. Nothing a user typed and
// nothing a tool printed is in what the collector gets.
func TestARunBecomesATrace(t *testing.T) {
	c := newCollector(t)
	e, err := New(config.Telemetry{TracesTo: c.srv.URL + "/v1/traces", Headers: map[string]string{"Authorization": "secret:otel"}, ServiceName: "kite-test"},
		func(n string) (string, bool) { return "Bearer t-1", n == "otel" }, "v9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ev := func(ms int, typ string, data map[string]any) {
		e.Observe(agent.Event{SessionID: "ses_1", Type: typ, Time: at(ms), Data: data})
	}
	const private = "PRIVATE-TEXT"
	e.Observe(agent.Event{SessionID: "ses_other", Type: "tool_call", Time: t0, Data: map[string]any{"id": "x", "tool": "read_file"}}) // no run: ignored
	ev(0, "session", map[string]any{"id": "ses_1", "workspace": "/home/u/" + private, "mode": "smart", "permission": "ask", "task": private})
	ev(900, "usage", map[string]any{"model": "strong", "prompt_tokens": 1200, "cached_tokens": 200, "completion_tokens": 80, "cost_usd": 0.0125, "latency_ms": int64(800)})
	ev(1000, "tool_call", map[string]any{"id": "c1", "tool": "run_shell", "kind": "exec", "summary": private, "args": private})
	ev(1500, "tool_result", map[string]any{"id": "c1", "tool": "run_shell", "ok": false, "exit": 2, "output": private})
	ev(1600, "tool_call", map[string]any{"id": "c2", "tool": "write_file", "kind": "write", "paths": []string{private}})
	ev(1650, "tool_result", map[string]any{"id": "c2", "tool": "write_file", "ok": false, "denied": true, "output": private})
	ev(1700, "subagent", map[string]any{"subagent": "ses_child", "task": private, "role": "research", "event": "start"})
	ev(2700, "subagent", map[string]any{"subagent": "ses_child", "task": private, "role": "research", "event": "result", "ok": true, "result": private, "cost_usd": 0.002})
	ev(2800, "tool_call", map[string]any{"id": "c3", "tool": "read_file", "kind": "read"}) // never answered
	ev(2900, "verify", map[string]any{"ok": true, "checked": 3, "failed": 0, "summary": private})
	ev(3000, "done", map[string]any{"state": "done", "cost_usd": 0.0145, "steps": 4, "repairs": 0, "verified": true, "error": "", "files_changed": 1, "invariants_hold": true})
	ev(3100, "tool_call", map[string]any{"id": "late", "tool": "read_file"}) // after the end: ignored

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e.Close(ctx)
	if waiting, dropped, why := e.Status(); waiting != 0 || dropped != 0 || why != "" {
		t.Fatalf("after closing: %d waiting, %d dropped, %q", waiting, dropped, why)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.service != "kite-test" || c.auth != "Bearer t-1" {
		t.Errorf("service %q, Authorization %q", c.service, c.auth)
	}
	for _, b := range c.bodies {
		if strings.Contains(b, private) {
			t.Fatalf("what the user typed or a tool printed went to the collector: %s", b)
		}
	}
	by := map[string]gotSpan{}
	for _, s := range c.spans {
		if _, twice := by[s.Name]; twice {
			t.Errorf("span %q sent twice", s.Name)
		}
		by[s.Name] = s
	}
	want := []string{"kite run", "model strong", "tool run_shell", "tool write_file", "subagent research", "tool read_file", "verify"}
	if len(c.spans) != len(want) {
		t.Fatalf("%d spans, want %d: %+v", len(c.spans), len(want), c.spans)
	}
	root := by["kite run"]
	if len(root.TraceID) != 32 || len(root.SpanID) != 16 || root.ParentSpanID != "" || root.Status.Code != statusOK {
		t.Errorf("the root span: %+v", root)
	}
	if root.Start != "1800000000000000000" || root.End != "1800000003000000000" {
		t.Errorf("the run lasted from %s to %s", root.Start, root.End)
	}
	if root.attr("kite.session.id") != "ses_1" || root.attr("kite.mode") != "smart" || root.attr("kite.state") != "done" ||
		root.attr("kite.steps") != "4" || root.attr("kite.cost_usd") != 0.0145 || root.attr("kite.verified") != true {
		t.Errorf("the root's attributes: %+v", root.Attributes)
	}
	for _, name := range want[1:] {
		s := by[name]
		if s.TraceID != root.TraceID || s.ParentSpanID != root.SpanID || len(s.SpanID) != 16 || s.SpanID == root.SpanID {
			t.Errorf("span %q is not a child of the run: %+v", name, s)
		}
	}
	if m := by["model strong"]; m.Kind != kindClient || m.Start != "1800000000100000000" || m.End != "1800000000900000000" ||
		m.attr("gen_ai.request.model") != "strong" || m.attr("gen_ai.usage.input_tokens") != "1200" || m.attr("gen_ai.usage.output_tokens") != "80" {
		t.Errorf("the model call: %+v", m)
	}
	if s := by["tool run_shell"]; s.Status.Code != statusError || s.attr("kite.exit_code") != "2" || s.Start != "1800000001000000000" || s.End != "1800000001500000000" {
		t.Errorf("the failed command: %+v", s)
	}
	if s := by["tool write_file"]; s.Status.Code != statusError || s.Status.Message != "denied" || s.attr("kite.denied") != true {
		t.Errorf("the denied write: %+v", s)
	}
	if s := by["subagent research"]; s.Status.Code != statusOK || s.attr("kite.subagent.id") != "ses_child" || s.End != "1800000002700000000" {
		t.Errorf("the subagent: %+v", s)
	}
	if s := by["tool read_file"]; s.Status.Code != statusError || s.End != root.End {
		t.Errorf("a call that never ended: %+v", s)
	}
	if s := by["verify"]; s.Status.Code != statusOK || s.attr("kite.checks") != "3" {
		t.Errorf("the verification: %+v", s)
	}
}

// A collector that does not take the spans gets them again; when it never
// does, a bounded number waits and the rest is counted as given up.
func TestSpansWaitForTheCollector(t *testing.T) {
	c := newCollector(t)
	c.fail = true
	e, err := New(config.Telemetry{TracesTo: c.srv.URL + "/v1/traces"}, nil, "v0")
	if err != nil {
		t.Fatal(err)
	}
	run := func(id string) {
		now := time.Now()
		e.Observe(agent.Event{SessionID: id, Type: "session", Time: now, Data: map[string]any{}})
		e.Observe(agent.Event{SessionID: id, Type: "done", Time: now, Data: map[string]any{"state": "failed", "error": "boom /secret/path"}})
	}
	run("ses_a")
	ctx := context.Background()
	// the exporter sends on its own when a run ends; wait for that try to come back
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		waiting, _, why := e.Status()
		if waiting == 1 && strings.Contains(why, "503") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a refusal: %d waiting, %q", waiting, why)
		}
	}
	c.mu.Lock()
	c.fail = false
	c.mu.Unlock()
	run("ses_b")
	e.Close(ctx)
	c.mu.Lock()
	n, body := len(c.spans), strings.Join(c.bodies, "")
	c.mu.Unlock()
	if waiting, _, why := e.Status(); n != 2 || waiting != 0 || why != "" {
		t.Fatalf("after the collector came back: %d spans there, %d waiting, %q", n, waiting, why)
	}
	if strings.Contains(body, "boom") || !strings.Contains(body, "the run ended with an error") {
		t.Errorf("the text of an error went out, or the failure did not: %s", body)
	}
	// closed: nothing more is taken
	run("ses_c")
	if waiting, _, _ := e.Status(); waiting != 0 {
		t.Error("a closed exporter still collects")
	}

	// the limit
	e2, _ := New(config.Telemetry{TracesTo: "http://127.0.0.1:1/v1/traces"}, nil, "v0")
	e2.mu.Lock()
	for i := 0; i < maxWaiting+10; i++ {
		e2.add(&span{name: "x"})
	}
	e2.mu.Unlock()
	if waiting, dropped, _ := e2.Status(); waiting != maxWaiting || dropped != 10 {
		t.Errorf("past the limit: %d waiting, %d given up", waiting, dropped)
	}
	e2.mu.Lock()
	e2.waiting = nil
	e2.mu.Unlock()
	e2.Close(ctx)
}

func TestTheAddressIsChecked(t *testing.T) {
	for to, ok := range map[string]bool{
		"https://collector.example:4318/v1/traces": true,
		"http://127.0.0.1:4318/v1/traces":          true,
		"http://localhost:4318/v1/traces":          true,
		"http://collector.example:4318/v1/traces":  false,
		"collector.example:4318":                   false,
		"grpc://collector.example:4317":            false,
	} {
		e, err := New(config.Telemetry{TracesTo: to}, nil, "v0")
		if (err == nil) != ok {
			t.Errorf("%s: %v", to, err)
		}
		if e != nil {
			e.Close(context.Background())
		}
	}
}
