package ws

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// echo answers every message with the same text, and "bye" with a close.
func echo(t *testing.T, big *int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test") != "yes" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		defer c.Close(0)
		for {
			m, err := c.Read()
			if err != nil {
				return
			}
			switch string(m) {
			case "bye":
				c.Close(4004)
				return
			case "ping":
				_ = c.Ping()
			case "pieces":
				// one message in three frames with a ping in between
				c.wmu.Lock()
				_, _ = c.c.Write([]byte{0x01, 2, 'a', 'b', 0x89, 0, 0x00, 1, 'c', 0x80, 1, 'd'})
				c.wmu.Unlock()
				continue
			case "big":
				_ = c.WriteText(bytes.Repeat([]byte("x"), *big))
				continue
			}
			if err := c.WriteText(m); err != nil {
				return
			}
		}
	}))
}

func TestConn(t *testing.T) {
	big := 70000
	srv := echo(t, &big)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	addr := "ws" + strings.TrimPrefix(srv.URL, "http")

	if _, err := Dial(ctx, addr, nil); err == nil {
		t.Fatal("a refused upgrade was taken as a connection")
	}
	c, err := Dial(ctx, addr, http.Header{"X-Test": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(1000)
	say := func(s string) string {
		t.Helper()
		if err := c.WriteText([]byte(s)); err != nil {
			t.Fatal(err)
		}
		m, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		return string(m)
	}
	if got := say("hello"); got != "hello" {
		t.Fatalf("echo: %q", got)
	}
	// lengths that need the 16-bit and the 64-bit form
	for _, n := range []int{125, 126, 65535, 65536, 200000} {
		s := strings.Repeat("y", n)
		if got := say(s); got != s {
			t.Fatalf("echo of %d bytes came back as %d", n, len(got))
		}
	}
	if got := say("pieces"); got != "abcd" {
		t.Fatalf("a message in pieces: %q", got)
	}
	if got := say("ping"); got != "ping" { // the ping in front is answered on the way
		t.Fatalf("after a ping: %q", got)
	}
	if got := say("big"); len(got) != big {
		t.Fatalf("big: %d", len(got))
	}
	c.MaxMessage = 1000
	if err := c.WriteText([]byte("big")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("a message over the limit: %v", err)
	}

	c2, err := Dial(ctx, addr, http.Header{"X-Test": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.WriteText([]byte("bye"))
	_, err = c2.Read()
	var ce *CloseError
	if !errors.As(err, &ce) || ce.Code != 4004 {
		t.Fatalf("close: %v", err)
	}

	// silence is noticed
	c3, err := Dial(ctx, addr, http.Header{"X-Test": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close(1000)
	c3.IdleTimeout = 150 * time.Millisecond
	start := time.Now()
	if _, err := c3.Read(); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("idle: %v after %s", err, time.Since(start))
	}
	// Close while another goroutine reads ends the read
	c4, err := Dial(ctx, addr, http.Header{"X-Test": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c4.Read(); done <- err }()
	time.Sleep(50 * time.Millisecond)
	c4.Close(1000)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("read after close returned a message")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("close did not end the read")
	}
}
