// Package mcpserver lets MCP clients (Claude Desktop, Claude Code, Cursor,
// VS Code, ...) hand tasks to Kite: `kite mcp` speaks MCP over stdio and runs
// the tasks through the same server logic as the HTTP API, so workspace
// roots, server.max_permission, approvals and the audit log all apply.
package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/version"
)

// maxWait bounds how long one tool call waits for a task.
const maxWait = 10 * time.Minute

// pollEvery is how often a waiting call looks at the session again.
var pollEvery = 300 * time.Millisecond

// Backend is what the MCP server drives: *server.Server.
type Backend interface {
	StartTask(ctx context.Context, req server.TaskRequest) (store.Session, error)
	Continue(ctx context.Context, sessionID, message string) (bool, error)
	Busy(sessionID string) bool
	Pending(sessionID string) []agent.ApprovalRequest
	Answer(ctx context.Context, sessionID, approvalID, decision, text string) error
	Cancel(sessionID string) bool
}

// Server answers MCP requests.
type Server struct {
	backend Backend
	store   *store.Store
	out     *json.Encoder
	mu      sync.Mutex // one message on the wire at a time
}

// New returns an MCP server over a backend and the store its sessions live in.
func New(b Backend, st *store.Store) *Server { return &Server{backend: b, store: st} }

// maxCalls is how many requests run at once. More wait for a slot: each
// one can start a task, and a client must not start a hundred at once.
var maxCalls = 8

// unlimited are the calls that never wait for a slot: they answer at once,
// and an approval must get through while the slots wait on it.
var unlimited = map[string]bool{"kite_approve": true, "kite_approvals": true, "kite_cancel": true, "kite_sessions": true}

// Serve reads JSON-RPC messages, one per line, from r and answers on w until
// r ends or ctx is cancelled. Tool calls run concurrently, at most maxCalls
// at a time, so a client can approve an action while another call is still
// waiting on the same task. notifications/cancelled stops the request it
// names; a stopped request gets no answer, as the protocol asks.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	s.out = json.NewEncoder(w)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, maxCalls)
	var runningMu sync.Mutex
	running := map[string]context.CancelFunc{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg mcp.Message
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			s.send(mcp.Message{JSONRPC: "2.0", ID: rawNull(), Error: &mcp.Error{Code: -32700, Message: "parse error"}})
			continue
		}
		if msg.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(msg.Params, &p) == nil {
				runningMu.Lock()
				if stop := running[string(p.RequestID)]; stop != nil {
					stop()
				}
				runningMu.Unlock()
			}
			continue
		}
		if msg.ID == nil || msg.Method == "" {
			continue // a notification or a stray response: nothing to answer
		}
		key := string(*msg.ID)
		reqCtx, stop := context.WithCancel(ctx)
		runningMu.Lock()
		running[key] = stop
		runningMu.Unlock()
		wg.Add(1)
		go func(msg mcp.Message) {
			defer wg.Done()
			defer func() {
				runningMu.Lock()
				delete(running, key)
				runningMu.Unlock()
				stop()
			}()
			if limited(msg) {
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				case <-reqCtx.Done():
					return
				}
			}
			result, rpcErr := s.handle(reqCtx, msg.Method, msg.Params)
			if reqCtx.Err() != nil && ctx.Err() == nil {
				return // cancelled by the client: it expects no answer
			}
			reply := mcp.Message{JSONRPC: "2.0", ID: msg.ID, Error: rpcErr}
			if rpcErr == nil {
				b, err := json.Marshal(result)
				if err != nil {
					reply.Error = &mcp.Error{Code: -32603, Message: err.Error()}
				} else {
					reply.Result = b
				}
			}
			s.send(reply)
		}(msg)
	}
	return sc.Err()
}

// limited reports whether a request waits for one of the slots.
func limited(msg mcp.Message) bool {
	if msg.Method != "tools/call" {
		return false
	}
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	return !unlimited[p.Name]
}

func rawNull() *json.RawMessage {
	n := json.RawMessage("null")
	return &n
}

func (s *Server) send(m mcp.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.out.Encode(m)
}

func (s *Server) handle(ctx context.Context, method string, params json.RawMessage) (any, *mcp.Error) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &p)
		v := mcp.Negotiate(p.ProtocolVersion)
		return map[string]any{
			"protocolVersion": v,
			"serverInfo":      map[string]any{"name": "kite", "version": version.Version},
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"instructions": "Kite runs coding and automation tasks in a workspace with its own agent, sandbox, budget and approvals. " +
				"Start one with kite_run; when it stops for an approval or a question, read it with kite_approvals and answer with kite_approve; " +
				"follow it with kite_status.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &mcp.Error{Code: -32602, Message: "invalid params"}
		}
		if len(p.Arguments) == 0 {
			p.Arguments = json.RawMessage("{}")
		}
		out, err := s.call(ctx, p.Name, p.Arguments)
		if errors.Is(err, errUnknownTool) {
			return nil, &mcp.Error{Code: -32602, Message: err.Error()}
		}
		if err != nil {
			return toolResult(err.Error(), nil, true), nil
		}
		return out, nil
	}
	return nil, &mcp.Error{Code: -32601, Message: "method not found: " + method}
}

var errUnknownTool = errors.New("unknown tool")

func toolResult(text string, structured any, isError bool) map[string]any {
	r := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
	if structured != nil {
		r["structuredContent"] = structured
	}
	return r
}

func jsonResult(v any) map[string]any {
	b, _ := json.MarshalIndent(v, "", "  ")
	return toolResult(string(b), v, false)
}

func (s *Server) call(ctx context.Context, name string, args json.RawMessage) (any, error) {
	switch name {
	case "kite_run":
		var a struct {
			Workspace   string   `json:"workspace"`
			Task        string   `json:"task"`
			Permission  string   `json:"permission"`
			Mode        string   `json:"mode"`
			BudgetUSD   float64  `json:"budget_usd"`
			Invariants  []string `json:"invariants"`
			WaitSeconds *int     `json:"wait_seconds"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if !filepath.IsAbs(a.Workspace) {
			return nil, errors.New("workspace must be an absolute path to a project directory")
		}
		sess, err := s.backend.StartTask(ctx, server.TaskRequest{
			Workspace: a.Workspace, Task: a.Task, Mode: a.Mode, Permission: a.Permission, BudgetUSD: a.BudgetUSD, Invariants: a.Invariants,
		})
		if err != nil {
			return nil, err
		}
		return s.waitAndReport(ctx, sess.ID, waitFor(a.WaitSeconds, 60))
	case "kite_continue":
		var a struct {
			SessionID   string `json:"session_id"`
			Message     string `json:"message"`
			WaitSeconds *int   `json:"wait_seconds"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if strings.TrimSpace(a.Message) == "" {
			return nil, errors.New("message is required")
		}
		started, err := s.backend.Continue(ctx, a.SessionID, a.Message)
		if err != nil {
			return nil, err
		}
		if !started {
			return nil, errors.New("the session is still working on its previous turn; wait for it with kite_status or stop it with kite_cancel")
		}
		return s.waitAndReport(ctx, a.SessionID, waitFor(a.WaitSeconds, 60))
	case "kite_status":
		var a struct {
			SessionID   string `json:"session_id"`
			WaitSeconds *int   `json:"wait_seconds"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		return s.waitAndReport(ctx, a.SessionID, waitFor(a.WaitSeconds, 0))
	case "kite_approvals":
		var a struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if _, err := s.store.GetSession(ctx, a.SessionID); err != nil {
			return nil, err
		}
		return jsonResult(map[string]any{"approvals": s.backend.Pending(a.SessionID)}), nil
	case "kite_approve":
		var a struct {
			SessionID   string `json:"session_id"`
			ApprovalID  string `json:"approval_id"`
			Decision    string `json:"decision"`
			Answer      string `json:"answer"`
			WaitSeconds *int   `json:"wait_seconds"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if err := s.backend.Answer(ctx, a.SessionID, a.ApprovalID, a.Decision, a.Answer); err != nil {
			return nil, err
		}
		return s.waitAndReport(ctx, a.SessionID, waitFor(a.WaitSeconds, 30))
	case "kite_cancel":
		var a struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if _, err := s.store.GetSession(ctx, a.SessionID); err != nil {
			return nil, err
		}
		return jsonResult(map[string]any{"cancelled": s.backend.Cancel(a.SessionID)}), nil
	case "kite_sessions":
		var a struct {
			Limit int `json:"limit"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if a.Limit <= 0 || a.Limit > 100 {
			a.Limit = 20
		}
		list, err := s.store.ListSessions(ctx, a.Limit, "")
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(list))
		for _, x := range list {
			out = append(out, map[string]any{
				"session_id": x.ID, "title": x.Title, "workspace": x.Workspace, "status": x.Status,
				"cost_usd": x.CostUSD, "updated_at": x.UpdatedAt.Format(time.RFC3339),
			})
		}
		return jsonResult(map[string]any{"sessions": out}), nil
	}
	return nil, fmt.Errorf("%w: %s", errUnknownTool, name)
}

func waitFor(sec *int, def int) time.Duration {
	n := def
	if sec != nil {
		n = *sec
	}
	d := time.Duration(n) * time.Second
	if d < 0 {
		d = 0
	}
	if d > maxWait {
		d = maxWait
	}
	return d
}

// waitAndReport waits up to d for the session to finish its turn or to stop
// for an approval, then reports where it is.
func (s *Server) waitAndReport(ctx context.Context, id string, d time.Duration) (any, error) {
	if _, err := s.store.GetSession(ctx, id); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && s.backend.Busy(id) && len(s.backend.Pending(id)) == 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
	rep, err := s.report(ctx, id)
	if err != nil {
		return nil, err
	}
	return jsonResult(rep), nil
}

// report is a session's state as a client needs it to decide what to do next.
func (s *Server) report(ctx context.Context, id string) (map[string]any, error) {
	sess, err := s.store.GetSession(ctx, id)
	if err != nil {
		return nil, err
	}
	busy := s.backend.Busy(id)
	pending := s.backend.Pending(id)
	rep := map[string]any{
		"session_id": sess.ID, "workspace": sess.Workspace, "status": sess.Status,
		"running": busy, "cost_usd": sess.CostUSD,
	}
	var last string
	var done map[string]any
	var after int64
	for {
		evs, err := s.store.ListEvents(ctx, id, after, 1000)
		if err != nil {
			return nil, err
		}
		for _, e := range evs {
			after = e.Seq
			switch e.Type {
			case "assistant":
				var d struct {
					Content string `json:"content"`
				}
				if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Content) != "" {
					last = d.Content
				}
			case "done":
				done = map[string]any{}
				_ = json.Unmarshal(e.Data, &done)
			}
		}
		if len(evs) < 1000 {
			break
		}
	}
	if last != "" {
		rep["last_message"] = last
	}
	if done != nil && !busy {
		rep["result"] = done
	}
	if len(pending) > 0 {
		rep["approvals"] = pending
		rep["next"] = "the task is waiting: answer each approval with kite_approve (decision allow, always or deny; a question takes an answer)"
	} else if busy {
		rep["next"] = "still running: call kite_status with wait_seconds to wait for it"
	}
	return rep, nil
}
