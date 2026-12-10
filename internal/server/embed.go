package server

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/store"
)

// This file is the in-process face of the server, for front ends that are not
// HTTP: the MCP server (kite mcp), chat bots and the scheduler. They go
// through the same checks as POST /sessions (workspace roots,
// server.max_permission, modes, invariants) and the same approval queue.

// TaskRequest starts a session with a task.
type TaskRequest struct {
	Workspace  string
	Task       string
	Mode       string
	Permission string
	BudgetUSD  float64
	Invariants []string
}

// StartTask creates a session and starts its task in the background. Sessions
// started this way belong to no API key, like those of the CLI.
func (s *Server) StartTask(ctx context.Context, req TaskRequest) (store.Session, error) {
	if strings.TrimSpace(req.Task) == "" {
		return store.Session{}, errors.New("task is required")
	}
	_, sess, _, err := s.launch(ctx, createReq{
		Workspace: req.Workspace, Task: req.Task, Mode: req.Mode, Permission: req.Permission,
		BudgetUSD: req.BudgetUSD, Invariants: req.Invariants,
	}, "")
	return sess, err
}

// Continue sends a follow-up message to a session; false means it is still
// working on the previous one.
func (s *Server) Continue(ctx context.Context, sessionID, message string) (bool, error) {
	rn, err := s.getRun(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return s.start(rn, message), nil
}

// Busy reports whether a session is working on a turn in this process.
func (s *Server) Busy(sessionID string) bool {
	s.mu.Lock()
	rn := s.runs[sessionID]
	s.mu.Unlock()
	if rn == nil {
		return false
	}
	rn.mu.Lock()
	defer rn.mu.Unlock()
	return rn.busy
}

// Pending lists the approvals and questions a session is waiting on, oldest
// first.
func (s *Server) Pending(sessionID string) []agent.ApprovalRequest {
	s.mu.Lock()
	rn := s.runs[sessionID]
	s.mu.Unlock()
	out := []agent.ApprovalRequest{}
	if rn == nil {
		return out
	}
	rn.mu.Lock()
	for _, p := range rn.pending {
		out = append(out, p)
	}
	rn.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Answer answers a pending approval with "allow", "always" or "deny", or a
// pending question with text.
func (s *Server) Answer(ctx context.Context, sessionID, approvalID, decision, text string) error {
	ans := agent.Approval(decision)
	if strings.TrimSpace(text) != "" {
		ans = agent.Answer(text)
	} else if ans != agent.ApproveOnce && ans != agent.ApproveAlways && ans != agent.ApproveDeny {
		return errors.New(`decision must be "allow", "always" or "deny", or give an answer to a question`)
	}
	_, err := s.answer(ctx, sessionID, approvalID, ans)
	return err
}

// Cancel stops the turn a session is working on; false means none was running.
func (s *Server) Cancel(sessionID string) bool {
	s.mu.Lock()
	rn := s.runs[sessionID]
	s.mu.Unlock()
	if rn == nil {
		return false
	}
	rn.mu.Lock()
	defer rn.mu.Unlock()
	if rn.cancel == nil {
		return false
	}
	rn.cancel()
	return true
}

// Subscribe receives the live events of one session. Call the returned
// function to stop. A slow reader misses events.
func (s *Server) Subscribe(sessionID string) (<-chan agent.Event, func()) {
	return s.broker.subscribe(sessionID)
}

// SubscribeNotifications receives every new notification (an approval is
// waiting, a run finished or failed, a newer release) as an event of type
// "notification" whose data is the store.Notification. Call the returned
// function to stop.
func (s *Server) SubscribeNotifications() (<-chan agent.Event, func()) {
	return s.broker.subscribe(notifyKey)
}
