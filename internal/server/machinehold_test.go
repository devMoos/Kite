package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// A sleep or reset of a session's machine and the start of a turn exclude
// each other: while one holds the machine no turn starts, and while a turn
// runs the machine cannot be held.
func TestMachineHoldAndTurnExcludeEachOther(t *testing.T) {
	answer := make(chan struct{})
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-answer: // the turn stays busy until the test lets the model answer
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	ctx := context.Background()
	sess := &store.Session{Workspace: t.TempDir(), Permission: "read-only"}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}

	// held before the server has a run for the session: no turn starts
	release, ok := s.holdMachine(sess.ID)
	if !ok {
		t.Fatal("the machine of an idle session could not be held")
	}
	if started, err := s.Continue(ctx, sess.ID, "hello"); err != nil || started {
		t.Fatalf("a turn started while the machine was held: %v %v", started, err)
	}
	if s.Busy(sess.ID) {
		t.Fatal("the session is busy although no turn started")
	}
	// a second action at the same time is let through, and the hold lasts until both are done
	release2, ok := s.holdMachine(sess.ID)
	if !ok {
		t.Fatal("a second action on an idle machine was refused")
	}
	release()
	if started, _ := s.Continue(ctx, sess.ID, "hello"); started {
		t.Fatal("a turn started while the second action still held the machine")
	}
	release2()

	// released: the turn starts, and now the machine cannot be held
	if started, err := s.Continue(ctx, sess.ID, "hello"); err != nil || !started {
		t.Fatalf("no turn started after the release: %v %v", started, err)
	}
	if _, ok := s.holdMachine(sess.ID); ok {
		t.Fatal("the machine was held while a turn was running")
	}
	close(answer)
	deadline := time.Now().Add(20 * time.Second)
	for s.Busy(sess.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the turn did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	release, ok = s.holdMachine(sess.ID)
	if !ok {
		t.Fatal("the machine could not be held after the turn ended")
	}
	release()
	s.mu.Lock()
	left := len(s.machineOps)
	s.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d holds were left behind", left)
	}
}
