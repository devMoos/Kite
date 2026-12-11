package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
)

// remoteServer answers like an MCP server on Streamable HTTP: a session from
// initialize, 202 for notifications, JSON for tools/list, and an event stream
// for tools/call that first asks the client something (ping) and then answers.
type remoteServer struct {
	mu       sync.Mutex
	seen     []string // method, or "DELETE"
	auth     []string
	versions []string
	pongs    int
	expired  bool
}

func (s *remoteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	expired := s.expired
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	s.mu.Unlock()
	if r.Method == http.MethodDelete {
		s.note("DELETE")
		return
	}
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     *json.RawMessage `json:"id"`
		Method string           `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Text string `json:"text"`
			} `json:"arguments"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &msg)
	if msg.Method == "" { // the client's answer to the ping
		s.mu.Lock()
		s.pongs++
		s.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.note(msg.Method)
	if msg.Method != "initialize" {
		if expired {
			http.Error(w, "no such session", http.StatusNotFound)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "sess-1" {
			http.Error(w, "missing session", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.versions = append(s.versions, r.Header.Get("MCP-Protocol-Version"))
		s.mu.Unlock()
	}
	answer := func(result any) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		return string(b)
	}
	switch msg.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "sess-1")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, answer(map[string]any{"protocolVersion": "2025-03-26", "serverInfo": map[string]any{"name": "remote", "version": "1"}}))
	case "tools/list":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprint(w, answer(map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "says it back",
			"inputSchema": map[string]any{"type": "object"}}}}))
	case "tools/call":
		w.Header().Set("Content-Type", "text/event-stream")
		if msg.Params.Arguments.Text == "hang-up" {
			fmt.Fprint(w, ": nothing to say\n\n")
			return
		}
		fmt.Fprint(w, ": hello\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"srv-1\",\"method\":\"ping\"}\n\n")
		w.(http.Flusher).Flush()
		res := answer(map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo: " + msg.Params.Arguments.Text}}})
		// one message over two data lines
		cut := strings.Index(res, ",") + 1
		fmt.Fprintf(w, "event: message\ndata: %s\ndata: %s\n\n", res[:cut], res[cut:])
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s *remoteServer) note(what string) {
	s.mu.Lock()
	s.seen = append(s.seen, what)
	s.mu.Unlock()
}

func TestRemotePluginOverHTTP(t *testing.T) {
	rs := &remoteServer{}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	ws, _ := sandbox.NewWorkspace(t.TempDir())
	man := &Manifest{Name: "far", Version: "1", URL: srv.URL + "/mcp", Enabled: true,
		Headers:     map[string]string{"Authorization": "secret:far_token"},
		Permissions: []string{"network", "secrets:far_token"}}
	if err := man.Validate(); err != nil {
		t.Fatal(err)
	}
	mgr := StartAll(context.Background(), []*Manifest{man}, ws, func(n string) (string, bool) { return "Bearer tok-9", n == "far_token" })
	if len(mgr.Errors) > 0 {
		t.Fatal(mgr.Errors)
	}
	ts := mgr.Tools()
	if len(ts) != 1 || ts[0].Name() != "mcp__far__echo" {
		t.Fatalf("tools: %v", ts)
	}
	out, err := ts[0].Run(context.Background(), nil, json.RawMessage(`{"text":"hi"}`))
	if err != nil || !strings.Contains(out, "echo: hi") {
		t.Fatalf("a call over an event stream: %q %v", out, err)
	}
	// a stream that ends without the answer is an error, not a hang
	done := make(chan string, 1)
	go func() {
		out, err := ts[0].Run(context.Background(), nil, json.RawMessage(`{"text":"hang-up"}`))
		done <- fmt.Sprint(out, " ", err)
	}()
	select {
	case got := <-done:
		if !strings.Contains(got, "without a result") {
			t.Fatalf("a stream that ended early: %s", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a call whose stream ended without an answer never returned")
	}
	mgr.Close()

	rs.mu.Lock()
	defer rs.mu.Unlock()
	if got := strings.Join(rs.seen, " "); got != "initialize notifications/initialized tools/list tools/call tools/call DELETE" {
		t.Errorf("the server saw: %s", got)
	}
	for i, a := range rs.auth {
		if a != "Bearer tok-9" {
			t.Errorf("request %d carried Authorization %q", i, a)
		}
	}
	for _, v := range rs.versions {
		if v != "2025-03-26" {
			t.Errorf("a request named protocol version %q, the server chose 2025-03-26", v)
		}
	}
	if rs.pongs != 1 {
		t.Errorf("the server's ping was answered %d times", rs.pongs)
	}
}

func TestRemotePluginSessionExpires(t *testing.T) {
	rs := &remoteServer{}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	c, err := Connect(context.Background(), "far", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Alive() {
		t.Fatal("a connected client is not alive")
	}
	rs.mu.Lock()
	rs.expired = true
	rs.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := c.ListTools(ctx); err == nil || !strings.Contains(err.Error(), "ended the session") {
		t.Fatalf("a call after the session expired: %v", err)
	}
	if c.Alive() {
		t.Error("the client still counts as alive after the server dropped its session")
	}
}

func TestRemotePluginRefusals(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := Connect(ctx, "far", redirect.URL, map[string]string{"Authorization": "Bearer x"}); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("a redirect: %v", err)
	}
	mu.Lock()
	if hits != 0 {
		t.Error("the request, with its headers, followed a redirect")
	}
	mu.Unlock()
	net := []string{"network"}
	for _, m := range []*Manifest{
		{Name: "a", Version: "1", URL: "http://example.com/mcp", Permissions: net},
		{Name: "a", Version: "1", URL: "ftp://example.com/mcp", Permissions: net},
		{Name: "a", Version: "1", URL: "https://example.com/mcp"},
		{Name: "a", Version: "1", URL: "https://example.com/mcp", Command: "npx", Permissions: net},
		{Name: "a", Version: "1", URL: "https://example.com/mcp", Args: []string{"x"}, Permissions: net},
		{Name: "a", Version: "1", URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "secret:tok"}, Permissions: net},
		{Name: "a", Version: "1", Command: "npx", Headers: map[string]string{"X": "y"}},
		{Name: "a", Version: "1"},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("accepted: %+v", m)
		}
	}
	for _, u := range []string{"https://example.com/mcp", "http://127.0.0.1:9000/mcp", "http://localhost:9000/mcp"} {
		if err := (&Manifest{Name: "a", Version: "1", URL: u, Permissions: net}).Validate(); err != nil {
			t.Errorf("refused %s: %v", u, err)
		}
	}
}
