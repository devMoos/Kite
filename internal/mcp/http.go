package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// remote is the Streamable HTTP transport: every message Kite sends is a POST
// to one URL, answered with JSON or with a stream of events.
type remote struct {
	url     string
	headers map[string]string
	hc      *http.Client
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	session string
	proto   string
	once    sync.Once
}

// maxRemoteMessage bounds one message from a remote server, like the line
// limit of a local one.
const maxRemoteMessage = 16 * 1024 * 1024

// Connect reaches an MCP server over Streamable HTTP and performs the
// initialize handshake. headers are sent with every request.
func Connect(ctx context.Context, name, rawURL string, headers map[string]string) (*Client, error) {
	if err := checkRemoteURL(rawURL); err != nil {
		return nil, fmt.Errorf("plugin %s: %w", name, err)
	}
	rctx, cancel := context.WithCancel(context.Background())
	r := &remote{url: rawURL, headers: headers, ctx: rctx, cancel: cancel, hc: &http.Client{
		// the headers can carry a credential: it goes to the address in the
		// manifest and nowhere a redirect points
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	c := &Client{name: name, remote: r, pending: map[int64]chan rpcMessage{}, closed: make(chan struct{})}
	if err := c.handshake(ctx); err != nil {
		c.Close()
		return nil, fmt.Errorf("initialize plugin %s: %w", name, err)
	}
	return c, nil
}

// checkRemoteURL accepts https anywhere and plain http only on this machine.
func checkRemoteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("url %q is not a valid address", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return errors.New("url must be https (plain http is accepted only for this machine)")
	}
	return errors.New("url must start with https://")
}

// send delivers one message. A request is posted in the background, because
// its answer may take as long as the tool does; anything else (a
// notification, an answer to the server) is posted before send returns, so
// that messages arrive in the order they were written.
func (r *remote) send(c *Client, data []byte) error {
	var probe struct {
		ID     *json.RawMessage `json:"id"`
		Method string           `json:"method"`
	}
	_ = json.Unmarshal(data, &probe)
	if probe.Method == "" || probe.ID == nil {
		ctx, done := context.WithTimeout(r.ctx, 30*time.Second)
		defer done()
		return r.post(ctx, c, data)
	}
	var id int64
	_ = json.Unmarshal(*probe.ID, &id)
	go func() {
		ctx, done := context.WithTimeout(r.ctx, time.Hour)
		defer done()
		err := r.post(ctx, c, data)
		if err == nil {
			err = errors.New("the server ended its answer without a result")
		}
		c.fail(id, err.Error()) // does nothing when the answer has arrived
	}()
	return nil
}

func (r *remote) post(ctx context.Context, c *Client, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	r.mu.Lock()
	session := r.session
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if r.proto != "" {
		req.Header.Set("MCP-Protocol-Version", r.proto)
	}
	r.mu.Unlock()
	res, err := r.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if sid := res.Header.Get("Mcp-Session-Id"); sid != "" {
		r.mu.Lock()
		r.session = sid
		r.mu.Unlock()
	}
	switch {
	case res.StatusCode == http.StatusNotFound && session != "":
		// the server no longer knows the session: this client is finished,
		// and the manager starts a new one
		c.shutdown("the server ended the session")
		return errors.New("the server ended the session")
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return fmt.Errorf("the server answered with a redirect (HTTP %d), which is not followed", res.StatusCode)
	case res.StatusCode >= 400:
		body, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return fmt.Errorf("HTTP %d %s", res.StatusCode, strings.TrimSpace(string(body)))
	case res.StatusCode == http.StatusAccepted || res.StatusCode == http.StatusNoContent:
		return nil
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if kind != "text/event-stream" {
		body, err := io.ReadAll(io.LimitReader(res.Body, maxRemoteMessage))
		if err != nil {
			return err
		}
		var msg rpcMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return fmt.Errorf("the server's answer is not JSON-RPC: %w", err)
		}
		c.dispatch(msg)
		return nil
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 64*1024), maxRemoteMessage)
	var lines []string
	flush := func() {
		if len(lines) == 0 {
			return
		}
		var msg rpcMessage
		if json.Unmarshal([]byte(strings.Join(lines, "\n")), &msg) == nil {
			c.dispatch(msg)
		}
		lines = nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(v, " "))
		}
	}
	flush()
	return sc.Err()
}

// close ends the session on the server, as far as it lets a client do that.
func (r *remote) close(c *Client) {
	r.once.Do(func() {
		r.mu.Lock()
		session, proto := r.session, r.proto
		r.mu.Unlock()
		if session != "" {
			ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
			if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, r.url, nil); err == nil {
				for k, v := range r.headers {
					req.Header.Set(k, v)
				}
				req.Header.Set("Mcp-Session-Id", session)
				if proto != "" {
					req.Header.Set("MCP-Protocol-Version", proto)
				}
				if res, err := r.hc.Do(req); err == nil {
					res.Body.Close()
				}
			}
			done()
		}
		r.cancel()
		c.shutdown("the connection was closed")
	})
}
