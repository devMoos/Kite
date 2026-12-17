package ui

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
)

func approver(typed string) *TerminalApprover {
	return &TerminalApprover{In: bufio.NewReader(strings.NewReader(typed))}
}

// The terminal is where a person lets an action through or stops it. Only
// a clear yes allows; an empty line, a no, the end of the input and a
// cancelled run all deny; anything else is asked again.
func TestTerminalApproverDecisions(t *testing.T) {
	ctx := context.Background()
	req := agent.ApprovalRequest{Reason: "writes outside the workspace"}
	for typed, want := range map[string]agent.Approval{
		"y\n":             agent.ApproveOnce,
		"YES\n":           agent.ApproveOnce,
		"  a \n":          agent.ApproveAlways,
		"always\n":        agent.ApproveAlways,
		"n\n":             agent.ApproveDeny,
		"no\n":            agent.ApproveDeny,
		"\n":              agent.ApproveDeny,
		"sure\nok\ny\n":   agent.ApproveOnce, // not an answer: asked again
		"yes please\nn\n": agent.ApproveDeny,
	} {
		got, err := approver(typed).Approve(ctx, req)
		if err != nil || got != want {
			t.Errorf("typed %q: %v %v, want %v", typed, got, err, want)
		}
	}
	// the input ends before an answer: a denial, and the error is passed on
	for _, typed := range []string{"", "maybe\n", "y"} {
		if got, err := approver(typed).Approve(ctx, req); got != agent.ApproveDeny || err == nil {
			t.Errorf("typed %q then the input ended: %v %v", typed, got, err)
		}
	}
	// a run that is cancelled while the question is open is denied
	gone, cancel := context.WithCancel(ctx)
	cancel()
	pr, pw := io.Pipe() // a terminal nobody types into
	defer pw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if got, err := (&TerminalApprover{In: bufio.NewReader(pr)}).Approve(gone, req); got != agent.ApproveDeny || err == nil {
			t.Errorf("cancelled: %v %v", got, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled run kept waiting for the terminal")
	}
}

// With --yes actions are allowed without asking, and a question the agent
// asks gets no answer: nobody is there to give one.
func TestAutoApprove(t *testing.T) {
	a := &TerminalApprover{AutoApprove: true}
	if got, err := a.Approve(context.Background(), agent.ApprovalRequest{}); err != nil || got != agent.ApproveOnce {
		t.Fatalf("action: %v %v", got, err)
	}
	if got, err := a.Approve(context.Background(), agent.ApprovalRequest{Question: "Which branch?"}); err != nil || got != agent.ApproveDeny {
		t.Fatalf("question: %v %v", got, err)
	}
}

// A question takes a number as the option it names and anything else as
// the answer; an empty line skips it.
func TestTerminalQuestion(t *testing.T) {
	ctx := context.Background()
	req := agent.ApprovalRequest{Question: "Which branch?", Options: []string{"main", "release"}}
	for typed, want := range map[string]agent.Approval{
		"2\n":       agent.Answer("release"),
		"1\n":       agent.Answer("main"),
		"3\n":       agent.Answer("3"), // not an option: taken as the text
		"develop\n": agent.Answer("develop"),
		"develop":   agent.Answer("develop"), // the last line without a newline
		"\n":        agent.ApproveDeny,
	} {
		got, err := approver(typed).Approve(ctx, req)
		if err != nil || got != want {
			t.Errorf("typed %q: %v %v, want %v", typed, got, err, want)
		}
	}
	if got, err := approver("").Approve(ctx, req); got != agent.ApproveDeny || err == nil {
		t.Errorf("no input: %v %v", got, err)
	}
	// "y" is not consent to anything when a question is open
	if got, _ := approver("y\n").Approve(ctx, req); got == agent.ApproveOnce || got == agent.ApproveAlways {
		t.Errorf("an answer to a question allowed an action: %v", got)
	}
}
