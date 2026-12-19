package ws

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// tunnel is a fake HTTP proxy that only does CONNECT, recording each target.
func tunnel(t *testing.T, seen chan<- string) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				r, err := http.ReadRequest(br)
				if err != nil || r.Method != http.MethodConnect {
					return
				}
				seen <- r.Host + " " + r.Header.Get("Proxy-Authorization")
				up, err := net.Dial("tcp", r.Host)
				if err != nil {
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer up.Close()
				io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(c, up)
			}()
		}
	}()
	return l
}

func TestDialGoesThroughTheProxy(t *testing.T) {
	big := 10
	srv := echo(t, &big)
	defer srv.Close()
	seen := make(chan string, 1)
	l := tunnel(t, seen)
	defer l.Close()
	old := Proxy
	defer func() { Proxy = old }()
	Proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://u:p@" + l.Addr().String()) }

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"X-Test": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(0)
	if err := c.WriteText([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	if m, err := c.Read(); err != nil || string(m) != "hi" {
		t.Fatalf("echo through the tunnel: %q %v", m, err)
	}
	if got := <-seen; got != strings.TrimPrefix(srv.URL, "http://")+" Basic dTpw" {
		t.Fatalf("CONNECT: %q", got)
	}
}

func TestMaskedServerFrameIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		// "hi" masked with 1,2,3,4, as only a client may send it
		c.c.Write([]byte{0x81, 0x82, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2})
		time.Sleep(time.Second)
		c.c.Close()
	}))
	defer srv.Close()
	old := Proxy
	defer func() { Proxy = old }()
	Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(0)
	if m, err := c.Read(); err == nil || !strings.Contains(err.Error(), "mask") {
		t.Fatalf("masked frame from the server read as %q, %v", m, err)
	}
}
