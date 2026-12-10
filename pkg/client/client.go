// Package client is the Go SDK for the Kite HTTP API (`kite serve`).
//
//	c := client.New("http://127.0.0.1:7878", os.Getenv("KITE_API_KEY"))
//	s, _ := c.CreateSession(ctx, client.CreateSession{Workspace: "/path/to/repo", Task: "fix the failing test"})
//	_ = c.Stream(ctx, s.ID, 0, func(e client.Event) bool {
//	    fmt.Println(e.Type)
//	    return e.Type != "done"
//	})
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to a Kite server.
type Client struct {
	BaseURL string
	Key     string
	HTTP    *http.Client
}

// New creates a client.
func New(baseURL, key string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Key: key, HTTP: &http.Client{}}
}

// Session mirrors the server's session record.
type Session struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parent_id,omitempty"`
	Title      string    `json:"title"`
	Workspace  string    `json:"workspace"`
	Mode       string    `json:"mode"`
	Permission string    `json:"permission"`
	Status     string    `json:"status"`
	State      string    `json:"state"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	CostUSD    float64   `json:"cost_usd"`
}

// CreateSession is the request body for POST /sessions.
type CreateSession struct {
	Workspace  string  `json:"workspace"`
	Task       string  `json:"task,omitempty"`
	Mode       string  `json:"mode,omitempty"`
	Permission string  `json:"permission,omitempty"`
	Model      string  `json:"model,omitempty"`
	BudgetUSD  float64 `json:"budget_usd,omitempty"`
	NoVerify   bool    `json:"no_verify,omitempty"`
}

// Event is a session event.
type Event struct {
	Seq  int64           `json:"seq"`
	Type string          `json:"type"`
	Time time.Time       `json:"time"`
	Data json.RawMessage `json:"data"`
}

// Error is a non-2xx API answer.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("kite API %d: %s", e.Status, e.Message) }

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return &Error{Status: resp.StatusCode, Message: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// CreateSession starts a session (and runs Task if set).
func (c *Client) CreateSession(ctx context.Context, req CreateSession) (*Session, error) {
	var s Session
	return &s, c.do(ctx, http.MethodPost, "/sessions", req, &s)
}

// Send posts a follow-up message to a session.
func (c *Client) Send(ctx context.Context, sessionID, content string) error {
	return c.do(ctx, http.MethodPost, "/sessions/"+sessionID+"/messages", map[string]string{"content": content}, nil)
}

// Sessions lists recent sessions.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	var out []Session
	return out, c.do(ctx, http.MethodGet, "/sessions", nil, &out)
}

// Events returns stored events after seq.
func (c *Client) Events(ctx context.Context, sessionID string, after int64) ([]Event, error) {
	var out []Event
	return out, c.do(ctx, http.MethodGet, fmt.Sprintf("/sessions/%s/events?format=json&after=%d", sessionID, after), nil, &out)
}

// Cost returns the cost breakdown of a session.
func (c *Client) Cost(ctx context.Context, sessionID string) (map[string]any, error) {
	var out map[string]any
	return out, c.do(ctx, http.MethodGet, "/sessions/"+sessionID+"/cost", nil, &out)
}

// Cancel stops the running task.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	return c.do(ctx, http.MethodPost, "/sessions/"+sessionID+"/cancel", nil, nil)
}

// Approve answers an approval request: "allow", "always" or "deny".
func (c *Client) Approve(ctx context.Context, sessionID, approvalID, decision string) error {
	return c.do(ctx, http.MethodPost, "/sessions/"+sessionID+"/approvals/"+approvalID, map[string]string{"decision": decision}, nil)
}

// Stream follows live events (Server-Sent Events) until fn returns false or ctx ends.
func (c *Client) Stream(ctx context.Context, sessionID string, after int64, fn func(Event) bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/sessions/%s/events?after=%d", c.BaseURL, sessionID, after), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return &Error{Status: resp.StatusCode, Message: "cannot stream events"}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
			continue
		}
		if !fn(ev) {
			return nil
		}
	}
	return sc.Err()
}

// Connection is a connected service account. It never carries a credential.
type Connection struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Title    string `json:"title"`
	Tools    int    `json:"tools"`
	Auth     string `json:"auth"`
	Expired  bool   `json:"expired"`
	Missing  bool   `json:"missing"`
}

// AddConnection is the body of POST /connections. With ClientID set the
// server answers with a sign-in address instead of a finished connection.
type AddConnection struct {
	Provider     string            `json:"provider"`
	Name         string            `json:"name,omitempty"`
	Vars         map[string]string `json:"vars,omitempty"`
	User         string            `json:"user,omitempty"`
	Token        string            `json:"token,omitempty"`
	Secrets      map[string]string `json:"secrets,omitempty"`
	ClientID     string            `json:"client_id,omitempty"`
	ClientSecret string            `json:"client_secret,omitempty"`
	Scopes       []string          `json:"scopes,omitempty"`
	SkipTest     bool              `json:"skip_test,omitempty"`
}

// AddedConnection is the answer to AddConnection.
type AddedConnection struct {
	Name   string `json:"name"`
	Tools  int    `json:"tools"`
	SignIn string `json:"sign_in,omitempty"`
}

// Connections lists the connected services.
func (c *Client) Connections(ctx context.Context) ([]Connection, error) {
	var out struct {
		Connections []Connection `json:"connections"`
	}
	err := c.do(ctx, http.MethodGet, "/connections", nil, &out)
	return out.Connections, err
}

// AddConnection connects a service. The server accepts it only from the
// machine it runs on.
func (c *Client) AddConnection(ctx context.Context, req AddConnection) (*AddedConnection, error) {
	var out AddedConnection
	return &out, c.do(ctx, http.MethodPost, "/connections", req, &out)
}

// TestConnection tries a connection's stored credentials. A provider without
// a test request passes.
func (c *Client) TestConnection(ctx context.Context, name string) error {
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := c.do(ctx, http.MethodPost, "/connections/"+url.PathEscape(name)+"/test", nil, &out); err != nil {
		return err
	}
	if !out.OK {
		return &Error{Status: 200, Message: out.Error}
	}
	return nil
}

// RemoveConnection forgets a connection and its credentials.
func (c *Client) RemoveConnection(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/connections/"+url.PathEscape(name), nil, nil)
}

// Schedule is a task the server starts on a cron schedule.
type Schedule struct {
	Name        string     `json:"name"`
	Cron        string     `json:"cron"`
	Workspace   string     `json:"workspace"`
	Task        string     `json:"task"`
	Permission  string     `json:"permission"`
	Mode        string     `json:"mode,omitempty"`
	BudgetUSD   float64    `json:"budget_usd"`
	Enabled     bool       `json:"enabled"`
	CreatedAt   time.Time  `json:"created_at"`
	LastRun     *time.Time `json:"last_run,omitempty"`
	LastSession string     `json:"last_session,omitempty"`
	LastResult  string     `json:"last_result,omitempty"` // started, skipped or failed
	LastError   string     `json:"last_error,omitempty"`
	NextRun     *time.Time `json:"next_run,omitempty"`
	Running     bool       `json:"running"`
}

// AddSchedule is the body of POST /schedules. Permission is at most
// workspace-write; BudgetUSD 0 means $1 a run.
type AddSchedule struct {
	Name       string  `json:"name"`
	Cron       string  `json:"cron"`
	Workspace  string  `json:"workspace"`
	Task       string  `json:"task"`
	Permission string  `json:"permission,omitempty"`
	Mode       string  `json:"mode,omitempty"`
	BudgetUSD  float64 `json:"budget_usd,omitempty"`
	Disabled   bool    `json:"disabled,omitempty"`
}

// Schedules lists the scheduled tasks.
func (c *Client) Schedules(ctx context.Context) ([]Schedule, error) {
	var out struct {
		Schedules []Schedule `json:"schedules"`
	}
	err := c.do(ctx, http.MethodGet, "/schedules", nil, &out)
	return out.Schedules, err
}

// AddSchedule adds a scheduled task. The server accepts it only from the
// machine it runs on.
func (c *Client) AddSchedule(ctx context.Context, req AddSchedule) (*Schedule, error) {
	var out Schedule
	return &out, c.do(ctx, http.MethodPost, "/schedules", req, &out)
}

// SetScheduleEnabled switches a schedule on or off (local only).
func (c *Client) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	return c.do(ctx, http.MethodPatch, "/schedules/"+url.PathEscape(name), map[string]bool{"enabled": enabled}, nil)
}

// RunSchedule starts a schedule's task now (local only) and returns the session id.
func (c *Client) RunSchedule(ctx context.Context, name string) (string, error) {
	var out struct {
		SessionID string `json:"session_id"`
	}
	err := c.do(ctx, http.MethodPost, "/schedules/"+url.PathEscape(name)+"/run", nil, &out)
	return out.SessionID, err
}

// RemoveSchedule removes a schedule (local only).
func (c *Client) RemoveSchedule(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/schedules/"+url.PathEscape(name), nil, nil)
}
