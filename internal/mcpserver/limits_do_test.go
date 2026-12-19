package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
)

// slowBackend holds every task it starts until the request is cancelled or
// released, and counts how many it holds at once.
type slowBackend struct {
	mu        sync.Mutex
	now, most int
	release   chan struct{}
	cancelled chan struct{}
}

func (b *slowBackend) StartTask(ctx context.Context, _ server.TaskRequest) (store.Session, error) {
	b.mu.Lock()
	b.now++
	b.most = max(b.most, b.now)
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.now--; b.mu.Unlock() }()
	select {
	case <-ctx.Done():
		b.cancelled <- struct{}{}
		return store.Session{}, ctx.Err()
	case <-b.release:
		return store.Session{}, fmt.Errorf("released")
	}
}
func (b *slowBackend) Continue(context.Context, string, string) (bool, error) { return false, nil }
func (b *slowBackend) Busy(string) bool                                       { return false }
func (b *slowBackend) Pending(string) []agent.ApprovalRequest                 { return nil }
func (b *slowBackend) Answer(context.Context, string, string, string, string) error {
	return nil
}
func (b *slowBackend) Cancel(string) bool { return false }

func (b *slowBackend) holding() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.now
}

// A hundred calls at once run at most maxCalls at a time, and
// notifications/cancelled stops the request it names.
func TestCallsAreLimitedAndCancellable(t *testing.T) {
	b := &slowBackend{release: make(chan struct{}), cancelled: make(chan struct{}, 200)}
	s := New(b, nil)
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.Serve(context.Background(), inR, io.Discard) }()
	send := func(v any) {
		data, _ := json.Marshal(v)
		if _, err := inW.Write(append(data, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	// a real directory: "/tmp/ws" is not an absolute path on Windows, and is refused there
	run := map[string]any{"name": "kite_run", "arguments": map[string]any{"workspace": t.TempDir(), "task": "x"}}
	for i := 1; i <= 100; i++ {
		send(map[string]any{"jsonrpc": "2.0", "id": i, "method": "tools/call", "params": run})
	}
	deadline := time.Now().Add(5 * time.Second)
	for b.holding() < maxCalls && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	b.mu.Lock()
	most := b.most
	b.mu.Unlock()
	if most != maxCalls {
		t.Fatalf("%d calls ran at once, want %d", most, maxCalls)
	}
	// cancel the 100 requests: the running ones stop, the waiting ones never start
	for i := 1; i <= 100; i++ {
		send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": i}})
	}
	for range maxCalls {
		select {
		case <-b.cancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("a cancelled request kept running")
		}
	}
	inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not finish after every request was cancelled")
	}
	if b.most != maxCalls {
		t.Fatalf("%d calls ran at once after the cancellations", b.most)
	}
}
