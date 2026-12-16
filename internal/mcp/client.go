// Package mcp is a Model Context Protocol client (stdio transport) and Kite's
// plugin system built on top of it.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/version"
)

// ProtocolVersion is the MCP revision Kite speaks.
const ProtocolVersion = "2025-06-18"

// SupportedVersions are the revisions Kite's own MCP server can answer in:
// the tools it offers use nothing that differs between them.
var SupportedVersions = []string{ProtocolVersion, "2025-03-26", "2024-11-05"}

// Negotiate picks the revision to answer an initialize request with: the
// client's when Kite supports it, otherwise Kite's own, as the protocol asks.
func Negotiate(client string) string {
	if supported(client) {
		return client
	}
	return ProtocolVersion
}

func supported(version string) bool {
	for _, v := range SupportedVersions {
		if v == version {
			return true
		}
	}
	return false
}

// Tool is a tool exposed by an MCP server.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations *struct {
		ReadOnlyHint    *bool `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
		OpenWorldHint   *bool `json:"openWorldHint"`
	} `json:"annotations,omitempty"`
}

// ReadOnly reports whether the server marks the tool as read-only.
func (t Tool) ReadOnly() bool {
	return t.Annotations != nil && t.Annotations.ReadOnlyHint != nil && *t.Annotations.ReadOnlyHint
}

type rpcMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// Message is a JSON-RPC 2.0 message as MCP sends it over stdio, one per line.
// Error is its error object. The MCP server (internal/mcpserver) uses them too.
type (
	Message = rpcMessage
	Error   = rpcError
)

// Client is a connection to one MCP server process.
type Client struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	nextID atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan rpcMessage
	writeMu sync.Mutex
	closed  chan struct{}
	down    sync.Once
	reason  string // why the client went down; read only after closed is closed
	stderr  *tailBuffer
	remote  *remote // set for a server reached over HTTP instead of started

	ServerName string
}

// Start launches a server and performs the initialize handshake.
func Start(ctx context.Context, name, command string, args []string, env []string, dir string) (*Client, error) {
	cmd := exec.Command(command, args...)
	cmd.Env = env
	cmd.Dir = dir
	return StartCommand(ctx, name, cmd, nil)
}

// StartCommand is Start for a command the caller has built, for example one
// wrapped in OS isolation. started, when not nil, is called once the process
// runs; if it fails the process is ended.
func StartCommand(ctx context.Context, name string, cmd *exec.Cmd, started func(*exec.Cmd) error) (*Client, error) {
	sandbox.NoWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	tb := &tailBuffer{max: 4096}
	cmd.Stderr = tb
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", name, err)
	}
	if started != nil {
		if err := started(cmd); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("isolate plugin %s: %w", name, err)
		}
	}
	c := &Client{name: name, cmd: cmd, stdin: stdin, pending: map[int64]chan rpcMessage{}, closed: make(chan struct{}), stderr: tb}
	go c.readLoop(stdout)
	if err := c.handshake(ctx); err != nil {
		_ = c.cmd.Process.Kill() // no grace for a server that never completed the handshake
		c.Close()
		return nil, fmt.Errorf("initialize plugin %s: %w%s", name, err, c.stderrHint())
	}
	return c, nil
}

// handshake is the initialize exchange every transport starts with.
func (c *Client) handshake(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	err := c.call(initCtx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "kite", "version": version.Version},
	}, &initRes)
	if err != nil {
		return err
	}
	// The server answers with the revision it will speak. One Kite does not
	// know is refused here, as the protocol asks, instead of failing later in
	// some call. A server that names none is taken to agree with the request.
	if v := initRes.ProtocolVersion; v != "" && !supported(v) {
		return fmt.Errorf("the server speaks MCP protocol version %q, which Kite does not support (Kite supports %s)", v, strings.Join(SupportedVersions, ", "))
	}
	c.ServerName = initRes.ServerInfo.Name
	if c.remote != nil {
		// later requests name the revision the server chose, when Kite
		// speaks it
		c.remote.mu.Lock()
		c.remote.proto = Negotiate(initRes.ProtocolVersion)
		c.remote.mu.Unlock()
	}
	return c.notify("notifications/initialized", map[string]any{})
}

func (c *Client) stderrHint() string {
	if c.stderr == nil {
		return ""
	}
	s := strings.TrimSpace(c.stderr.String())
	if s == "" {
		return ""
	}
	return "\nplugin stderr: " + s
}

func (c *Client) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue // servers sometimes log to stdout; ignore non-JSON lines
		}
		c.dispatch(msg)
	}
	c.shutdown("plugin process exited")
}

// dispatch handles one message from the server.
func (c *Client) dispatch(msg rpcMessage) {
	switch {
	case msg.Method != "" && msg.ID != nil:
		c.handleServerRequest(msg)
	case msg.Method != "":
		// notification from server: ignored
	case msg.ID != nil:
		var id int64
		if err := json.Unmarshal(*msg.ID, &id); err != nil {
			return
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- msg
		}
	}
}

// fail answers a waiting call with an error, if it still waits.
func (c *Client) fail(id int64, reason string) {
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- rpcMessage{Error: &rpcError{Code: -32000, Message: reason}}
	}
}

// shutdown marks the client dead and wakes every waiting call. The mark comes
// first: a caller that sees the error and then asks Alive() must get false,
// or the plugin will not be started again.
func (c *Client) shutdown(reason string) {
	c.down.Do(func() {
		c.reason = reason // written before the close that lets it be read
		close(c.closed)
		c.mu.Lock()
		for id, ch := range c.pending {
			ch <- rpcMessage{Error: &rpcError{Code: -32000, Message: reason}}
			delete(c.pending, id)
		}
		c.mu.Unlock()
	})
}

func (c *Client) handleServerRequest(msg rpcMessage) {
	resp := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
	switch msg.Method {
	case "ping":
		resp["result"] = map[string]any{}
	case "roots/list":
		resp["result"] = map[string]any{"roots": []any{}}
	default:
		resp["error"] = map[string]any{"code": -32601, "message": "method not supported by kite: " + msg.Method}
	}
	_ = c.write(resp)
}

func (c *Client) write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.remote != nil {
		return c.remote.send(c, data)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *Client) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	id := c.nextID.Add(1)
	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return msg.Error
		}
		if out != nil {
			return json.Unmarshal(msg.Result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		_ = c.notify("notifications/cancelled", map[string]any{"requestId": id, "reason": "cancelled by kite"})
		return ctx.Err()
	case <-c.closed:
		if c.remote != nil {
			return errors.New(c.reason)
		}
		return errors.New("plugin process exited" + c.stderrHint())
	}
}

// ListTools returns all tools, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for i := 0; i < 50; i++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.call(ctx, "tools/list", params, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return all, nil
}

// CallResult is the outcome of tools/call.
type CallResult struct {
	Text    string
	IsError bool
}

// CallTool invokes a tool.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (*CallResult, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var res struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
			Resource *struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return nil, err
	}
	var parts []string
	for _, ct := range res.Content {
		switch ct.Type {
		case "text":
			parts = append(parts, ct.Text)
		case "resource":
			if ct.Resource != nil {
				parts = append(parts, fmt.Sprintf("[resource %s]\n%s", ct.Resource.URI, ct.Resource.Text))
			}
		default:
			parts = append(parts, fmt.Sprintf("[%s content, %s]", ct.Type, ct.MimeType))
		}
	}
	if len(parts) == 0 && len(res.StructuredContent) > 0 {
		parts = append(parts, string(res.StructuredContent))
	}
	return &CallResult{Text: strings.Join(parts, "\n"), IsError: res.IsError}, nil
}

// Close stops the server.
func (c *Client) Close() error {
	if c.remote != nil {
		c.remote.close(c)
		return nil
	}
	_ = c.stdin.Close()
	done := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Kill()
		<-done
	}
	return nil
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
