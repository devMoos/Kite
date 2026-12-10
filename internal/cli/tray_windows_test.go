package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The tray shows only what arrives after it started, once, and never
// version notices or notifications already read in the dashboard.
func TestTrayWatchShowsOnlyNewNotifications(t *testing.T) {
	var round atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		old := `{"id":"n1","kind":"done","title":"old","session_id":"s1"}`
		if round.Add(1) == 1 {
			fmt.Fprintf(w, `{"items":[%s]}`, old)
			return
		}
		fmt.Fprintf(w, `{"items":[{"id":"n4","kind":"update","title":"v9"},{"id":"n3","kind":"done","title":"read","read":true},{"id":"n2","kind":"approval","title":"Kite asks","body":"run go test","session_id":"s2"},%s]}`, old)
	}))
	defer srv.Close()

	tr := &tray{base: srv.URL, key: "k"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.watch(ctx)

	deadline := time.Now().Add(15 * time.Second)
	for {
		tr.mu.Lock()
		n := len(tr.pending)
		tr.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.pending) != 1 {
		t.Fatalf("pending: %+v", tr.pending)
	}
	if got := tr.pending[0]; got.title != "Kite asks" || got.body != "run go test" || got.session != "s2" {
		t.Fatalf("note: %+v", got)
	}
}

func TestCopyUTF16Truncates(t *testing.T) {
	var buf [6]uint16
	copyUTF16(buf[:], "Kite tray")
	if got := syscall.UTF16ToString(buf[:]); got != "Kite " {
		t.Fatalf("got %q", got)
	}
	var small [64]uint16
	copyUTF16(small[:], "Done")
	if got := syscall.UTF16ToString(small[:]); got != "Done" {
		t.Fatalf("got %q", got)
	}
}
