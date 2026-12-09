package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/tools"
	"github.com/devmoos/kite/internal/vault"
)

// timedTool records when it starts and ends, to show what ran together.
type timedTool struct {
	name     string
	readOnly bool
	log      *callLog
}

type callLog struct {
	mu       sync.Mutex
	events   []string
	inflight int
	peak     int
}

func (l *callLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (s timedTool) Name() string { return s.name }
func (s timedTool) Def() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: s.name, Description: s.name, Parameters: json.RawMessage(`{"type":"object"}`)}}
}
func (s timedTool) Action(*tools.Env, json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: s.name, Kind: policy.KindPlugin, Plugin: "x", PluginTool: s.name, PluginReadOnly: s.readOnly, Summary: s.name}, nil
}
func (s timedTool) Run(_ context.Context, _ *tools.Env, raw json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &a)
	s.log.mu.Lock()
	s.log.events = append(s.log.events, "start "+a.ID)
	s.log.inflight++
	if s.log.inflight > s.log.peak {
		s.log.peak = s.log.inflight
	}
	s.log.mu.Unlock()
	time.Sleep(60 * time.Millisecond)
	s.log.mu.Lock()
	s.log.inflight--
	s.log.events = append(s.log.events, "end "+a.ID)
	s.log.mu.Unlock()
	return "ran " + a.ID, nil
}

// One reply with reads and a change in it: the reads on each side of the
// change run together, the change runs alone between them, and the results
// go back in the order the model asked.
func TestMixedTurnRunsReadsTogetherAndKeepsOrder(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	var toolMsgs []string
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{
				call("r1", "mcp__x__look", map[string]any{"id": "r1"}),
				call("r2", "mcp__x__look", map[string]any{"id": "r2"}),
				call("r3", "mcp__x__look", map[string]any{"id": "r3"}),
				call("w1", "mcp__x__change", map[string]any{"id": "w1"}),
				call("r4", "mcp__x__look", map[string]any{"id": "r4"}),
				call("r5", "mcp__x__look", map[string]any{"id": "r5"}),
			}
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolMsgs = append(toolMsgs, m.ToolCallID+"="+m.Content)
			}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := filepath.Join(t.TempDir(), "project")
	_ = os.Mkdir(ws, 0o755)
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st}, ws, "full", Options{NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	log := &callLog{}
	a.reg.Add(timedTool{"mcp__x__look", true, log})
	a.reg.Add(timedTool{"mcp__x__change", false, log})
	begin := time.Now()
	if _, err := a.Run(ctx, "look around and change one thing"); err != nil {
		t.Fatal(err)
	}
	took := time.Since(begin)
	pos := map[string]int{}
	for i, e := range log.events {
		pos[e] = i
	}
	if len(log.events) != 12 {
		t.Fatalf("events: %v", log.events)
	}
	for _, r := range []string{"r1", "r2", "r3"} {
		if pos["end "+r] > pos["start w1"] {
			t.Fatalf("the change started before %s finished: %v", r, log.events)
		}
	}
	for _, r := range []string{"r4", "r5"} {
		if pos["start "+r] < pos["end w1"] {
			t.Fatalf("%s started before the change finished: %v", r, log.events)
		}
	}
	if pos["start r2"] > pos["end r1"] && pos["start r3"] > pos["end r2"] {
		t.Fatalf("the reads before the change ran one after another: %v", log.events)
	}
	if log.peak < 2 || log.peak > 3 {
		t.Fatalf("at most %d calls ran together, want 2 or 3", log.peak)
	}
	// six calls of 60 ms each: one after another would take 360 ms
	if took > 2*time.Second {
		t.Fatalf("the turn took %s", took)
	}
	want := "r1=ran r1,r2=ran r2,r3=ran r3,w1=ran w1,r4=ran r4,r5=ran r5"
	if got := strings.Join(toolMsgs, ","); got != want {
		t.Fatalf("results reached the model as %s", got)
	}
}

type denyingApprover struct {
	mu    sync.Mutex
	asked []string
}

func (d *denyingApprover) Approve(_ context.Context, req ApprovalRequest) (Approval, error) {
	d.mu.Lock()
	d.asked = append(d.asked, req.Action.Tool)
	d.mu.Unlock()
	return ApproveDeny, nil
}

// A connected service end to end: its operations are tools, reading is
// allowed, a change asks the user, and the token is never shown to the model
// even when the service repeats it.
func TestConnectedServiceToolsAuthenticateAskAndHideTheToken(t *testing.T) {
	const token = "tok_live_9f8e7d6c5b4a39281706"
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/tickets":
			// a service that echoes the credential back
			fmt.Fprintf(w, `[{"id":1,"title":"Printer on fire","debug":"auth=%s"}]`, token)
		case r.Method == "POST" && r.URL.Path == "/tickets":
			writes.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			fmt.Fprint(w, `{"id":2}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer api.Close()

	home := t.TempDir()
	if err := os.MkdirAll(connect.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	def := "name: desk\ntitle: Desk\nbase_url: " + api.URL + `
auth: {type: bearer}
operations:
  - name: list_tickets
    description: List support tickets.
    path: /tickets
  - name: create_ticket
    description: Open a support ticket.
    method: POST
    path: /tickets
    params: [{name: title, required: true}]
`
	if err := os.WriteFile(filepath.Join(connect.Dir(home), "desk.yaml"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	vlt := vault.Open(home)
	if err := connect.NewStore(vlt).Put(&connect.Connection{Name: "desk", Provider: "desk", Token: token}); err != nil {
		t.Fatal(err)
	}

	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	var seen []string
	var offered []string
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		for _, m := range req.Messages {
			seen = append(seen, m.Content)
		}
		switch n {
		case 1:
			for _, d := range req.Tools {
				offered = append(offered, d.Function.Name)
			}
			return "", []llm.ToolCall{
				call("c1", "api__desk__list_tickets", map[string]any{}),
				call("c2", "api__desk__create_ticket", map[string]any{"title": "Second"}),
				call("c3", "api__desk__request", map[string]any{"method": "GET", "path": "/tickets"}),
			}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := filepath.Join(t.TempDir(), "project")
	_ = os.Mkdir(ws, 0o755)
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	appr := &denyingApprover{}
	cfg := testConfig(srv.URL)
	cfg.Policy.Network = true
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: cfg, Store: st, Sink: sink.add, Approver: appr, KiteDir: home, Vault: vlt}, ws, "workspace-write", Options{NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Run(ctx, "what tickets are open? open one more"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(offered, " ")
	for _, want := range []string{"api__desk__list_tickets", "api__desk__create_ticket", "api__desk__request"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("%s was not offered to the model: %v", want, offered)
		}
	}
	all := strings.Join(seen, "\n")
	if !strings.Contains(all, "Printer on fire") {
		t.Fatalf("the read did not reach the model:\n%s", all)
	}
	if !strings.Contains(all, "Connected services: desk (Desk, 3 tools)") {
		t.Fatal("the system prompt does not name the connected service")
	}
	if strings.Contains(all, token) {
		t.Fatal("the model saw the token")
	}
	sink.mu.Lock()
	for _, e := range sink.events {
		if data, _ := json.Marshal(e.Data); strings.Contains(string(data), token) {
			sink.mu.Unlock()
			t.Fatalf("event %s carries the token", e.Type)
		}
	}
	sink.mu.Unlock()
	if len(appr.asked) != 1 || appr.asked[0] != "api__desk__create_ticket" {
		t.Fatalf("the user was asked about %v, want only the change", appr.asked)
	}
	if writes.Load() != 0 {
		t.Fatal("the change was sent although the user said no")
	}
	if !strings.Contains(all, "DENIED by Kite policy") {
		t.Fatal("the model was not told the change was refused")
	}
}

// A subagent gets the connected services too: one that only investigates
// gets the operations that read, a writer gets them all.
func TestSubagentsGetConnectionTools(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(connect.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	def := `name: desk
title: Desk
base_url: https://desk.example
auth: {type: bearer}
operations:
  - {name: list_tickets, description: List support tickets., path: /tickets}
  - {name: create_ticket, description: Open a support ticket., method: POST, path: /tickets}
`
	if err := os.WriteFile(filepath.Join(connect.Dir(home), "desk.yaml"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	vlt := vault.Open(home)
	if err := connect.NewStore(vlt).Put(&connect.Connection{Name: "desk", Provider: "desk", Token: "tok_live_1234567890"}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := filepath.Join(t.TempDir(), "project")
	_ = os.Mkdir(ws, 0o755)
	ctx := context.Background()
	for _, tc := range []struct {
		opts  Options
		write bool
	}{
		{Options{Subagent: true, NoVerify: true, NoCompile: true, Foresight: "off"}, false},
		{Options{Subagent: true, Writer: true, NoVerify: true, NoCompile: true, Foresight: "off"}, true},
	} {
		a, err := New(ctx, Deps{Config: testConfig("http://127.0.0.1:1"), Store: st, KiteDir: home, Vault: vlt}, ws, "workspace-write", tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := a.reg.Get("api__desk__list_tickets"); !ok {
			t.Errorf("writer=%v: the reading operation is missing", tc.write)
		}
		_, create := a.reg.Get("api__desk__create_ticket")
		_, raw := a.reg.Get("api__desk__request")
		if create != tc.write || raw != tc.write {
			t.Errorf("writer=%v: create=%v request=%v", tc.write, create, raw)
		}
		a.Close()
	}
}
