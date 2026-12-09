package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A provider that accepts a request and then sends nothing is given up after
// the idle time, not after the whole-request timeout, and may be tried again.
func TestSilentStreamIsGivenUp(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			// one chunk, then silence with the connection open
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	defer close(release)

	c := NewClient(srv.URL, "", nil, time.Minute)
	c.Idle = 300 * time.Millisecond
	req := Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}
	start := time.Now()
	_, err := c.Chat(context.Background(), req, nil)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("a silent stream ended with %v, want ErrStalled", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("giving up took %s", took)
	}
	if !Retryable(err) {
		t.Fatal("a stalled request must be retryable")
	}
	// the caller's own cancellation is still its own
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Chat(ctx, req, nil); errors.Is(err, ErrStalled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call reported %v", err)
	}
	// and a stream that keeps talking is read to its end
	resp, err := c.Chat(context.Background(), req, nil)
	if err != nil || resp.Message.Content != "Hello" {
		t.Fatalf("a healthy stream: %+v %v", resp, err)
	}
}
