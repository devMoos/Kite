package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
)

var _ Backend = (*server.Server)(nil)

// askingLLM asks the user a question, then writes out.txt, then stops.
func askingLLM() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		results := 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				results++
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		call := func(name string, args map[string]any) {
			a, _ := json.Marshal(args)
			delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("c%d", results), "type": "function", "function": map[string]any{"name": name, "arguments": string(a)}}}}}}})
			fmt.Fprintf(w, "data: %s\n\n", delta)
		}
		switch {
		case len(req.Tools) == 0:
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"title"},"finish_reason":"stop"}]}`+"\n\n")
		case results == 0:
			call("ask_user", map[string]any{"question": "Which word?", "options": []string{"new", "old"}})
		case results == 1:
			call("write_file", map[string]any{"path": "out.txt", "content": "new\n"})
		default:
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Wrote out.txt."},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

type client struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Scanner
	id  int
}

func (c *client) call(method string, params any) mcp.Message {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	for c.out.Scan() {
		var m mcp.Message
		if err := json.Unmarshal(c.out.Bytes(), &m); err != nil {
			c.t.Fatalf("not JSON on stdout: %q", c.out.Text())
		}
		if m.ID != nil && string(*m.ID) == fmt.Sprint(c.id) {
			return m
		}
	}
	c.t.Fatalf("no reply to %s", method)
	return mcp.Message{}
}

// tool calls a tool and returns its structured result and whether it failed.
func (c *client) tool(name string, args map[string]any) (map[string]any, string, bool) {
	c.t.Helper()
	m := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	if m.Error != nil {
		c.t.Fatalf("%s: rpc error %v", name, m.Error)
	}
	var r struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError    bool           `json:"isError"`
		Structured map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(m.Result, &r); err != nil || len(r.Content) == 0 {
		c.t.Fatalf("%s: result %s", name, m.Result)
	}
	return r.Structured, r.Content[0].Text, r.IsError
}

func TestMCPServerRunsATaskThroughApprovals(t *testing.T) {
	llmSrv := askingLLM()
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	off := false
	cfg.Updates.Check = &off
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := server.New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- New(srv, st).Serve(ctx, inR, outW)
		outW.Close()
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	c := &client{t: t, in: inW, out: sc}

	init := c.call("initialize", map[string]any{"protocolVersion": mcp.ProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	if init.Error != nil || !strings.Contains(string(init.Result), `"name":"kite"`) || !strings.Contains(string(init.Result), mcp.ProtocolVersion) {
		t.Fatalf("initialize: %s %v", init.Result, init.Error)
	}
	// a notification gets no reply; the next request still does
	_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"))
	list := c.call("tools/list", map[string]any{})
	for _, name := range []string{"kite_run", "kite_continue", "kite_status", "kite_approvals", "kite_approve", "kite_cancel", "kite_sessions"} {
		if !strings.Contains(string(list.Result), `"name":"`+name+`"`) {
			t.Errorf("tools/list lacks %s", name)
		}
	}
	if m := c.call("tools/call", map[string]any{"name": "rm_rf", "arguments": map[string]any{}}); m.Error == nil || m.Error.Code != -32602 {
		t.Fatalf("unknown tool: %+v", m)
	}
	if m := c.call("resources/list", map[string]any{}); m.Error == nil || m.Error.Code != -32601 {
		t.Fatalf("unknown method: %+v", m)
	}

	ws := t.TempDir()
	// the same limits as the HTTP API
	if _, text, isErr := c.tool("kite_run", map[string]any{"workspace": ws, "task": "x", "permission": "full"}); !isErr || !strings.Contains(text, "max_permission") {
		t.Fatalf("permission cap: %s", text)
	}
	if _, text, isErr := c.tool("kite_run", map[string]any{"workspace": "relative/dir", "task": "x"}); !isErr || !strings.Contains(text, "absolute") {
		t.Fatalf("relative workspace: %s", text)
	}

	rep, text, isErr := c.tool("kite_run", map[string]any{"workspace": ws, "task": "write out.txt", "wait_seconds": 20})
	if isErr {
		t.Fatalf("kite_run: %s", text)
	}
	id, _ := rep["session_id"].(string)
	apps, _ := rep["approvals"].([]any)
	if id == "" || len(apps) != 1 {
		t.Fatalf("expected the run to stop at the question: %s", text)
	}
	q, _ := apps[0].(map[string]any)
	if q["question"] != "Which word?" {
		t.Fatalf("question: %v", q)
	}
	if pend, _, _ := c.tool("kite_approvals", map[string]any{"session_id": id}); len(pend["approvals"].([]any)) != 1 {
		t.Fatalf("kite_approvals: %v", pend)
	}
	if _, text, isErr := c.tool("kite_approve", map[string]any{"session_id": id, "approval_id": "apr_nope", "answer": "new"}); !isErr {
		t.Fatalf("unknown approval accepted: %s", text)
	}

	rep, text, isErr = c.tool("kite_approve", map[string]any{"session_id": id, "approval_id": q["id"], "answer": "new", "wait_seconds": 20})
	if isErr {
		t.Fatalf("kite_approve: %s", text)
	}
	if rep["running"] != false || rep["result"] == nil || rep["last_message"] != "Wrote out.txt." {
		t.Fatalf("the run did not finish: %s", text)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "out.txt")); string(b) != "new\n" {
		t.Fatalf("out.txt: %q", b)
	}

	if rep, _, _ := c.tool("kite_status", map[string]any{"session_id": id}); rep["session_id"] != id || rep["approvals"] != nil {
		t.Fatalf("kite_status: %v", rep)
	}
	if rep, _, _ := c.tool("kite_cancel", map[string]any{"session_id": id}); rep["cancelled"] != false {
		t.Fatalf("cancel of a finished session: %v", rep)
	}
	if rep, text, _ := c.tool("kite_sessions", map[string]any{}); !strings.Contains(text, id) || rep["sessions"] == nil {
		t.Fatalf("kite_sessions: %s", text)
	}
	if _, text, isErr := c.tool("kite_status", map[string]any{"session_id": "ses_missing"}); !isErr {
		t.Fatalf("missing session: %s", text)
	}

	inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return when stdin closed")
	}
	cancel()
}
