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
	c.authorize(req)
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

// authorize sets the key on a request. Without a key there is no header: an
// empty "Bearer " counts as a wrong key, and wrong keys are rate limited.
func (c *Client) authorize(req *http.Request) {
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
}

// Stream follows live events (Server-Sent Events) until fn returns false or ctx ends.
func (c *Client) Stream(ctx context.Context, sessionID string, after int64, fn func(Event) bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/sessions/%s/events?after=%d", c.BaseURL, sessionID, after), nil)
	if err != nil {
		return err
	}
	c.authorize(req)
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

// Proof is where a learned lesson or skill stands in a workspace: whether
// it was proven on a task suite, or decided by a person, and whether runs
// are given it.
type Proof struct {
	Name         string    `json:"name"` // lesson:12, skill:release
	Kind         string    `json:"kind"`
	Ref          string    `json:"ref"`
	State        string    `json:"state"` // candidate, admitted, rejected, revalidating, retired, superseded
	Used         bool      `json:"used"`
	What         string    `json:"what"`
	Gone         bool      `json:"gone,omitempty"`
	Changed      bool      `json:"changed,omitempty"`
	Decision     string    `json:"decision,omitempty"` // of the test: admit, reject_regression, reject_no_gain, reject_inconclusive
	Human        string    `json:"human,omitempty"`    // approved or rejected, when a person decided
	Note         string    `json:"note,omitempty"`
	Explain      string    `json:"explain,omitempty"`
	Pairs        int       `json:"pairs"`
	Improvements int       `json:"improvements"`
	Regressions  []string  `json:"regressions"`
	Unstable     []string  `json:"unstable"` // tasks that did not give the same result twice
	Tasks        int       `json:"tasks"`
	Failures     int       `json:"failures"` // runs in a row that were given it and failed
	CostUSD      float64   `json:"cost_usd"`
	Model        string    `json:"model,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Proofs lists what was put forward for proof in a workspace. enabled says
// whether the server holds back what is not admitted.
func (c *Client) Proofs(ctx context.Context, workspace string) (proofs []Proof, enabled bool, err error) {
	var out struct {
		Enabled bool    `json:"enabled"`
		Proofs  []Proof `json:"proofs"`
	}
	err = c.do(ctx, http.MethodGet, "/proofs?workspace="+url.QueryEscape(workspace), nil, &out)
	return out.Proofs, out.Enabled, err
}

// DecideProof records a person's decision about a learned artifact
// ("lesson:12", "skill:release"): approve, reject or retire. It needs an
// admin key.
func (c *Client) DecideProof(ctx context.Context, workspace, name, decision, note string) (*Proof, error) {
	var out Proof
	return &out, c.do(ctx, http.MethodPost, "/proofs/decide", map[string]string{"workspace": workspace, "name": name, "decision": decision, "note": note}, &out)
}

// SignIn is the answer to a sign-in with an email and a password. Token is
// used like an API key: client.New(url, signIn.Token). It ends after Hours.
type SignIn struct {
	Token string `json:"token"`
	Email string `json:"email"`
	// Role is admin, operator or viewer: what the account may do.
	Role  string `json:"role,omitempty"`
	Hours int    `json:"hours"`
}

// SignIn signs in to an account of the server (made with `kite users add`).
// The client's own key is not needed for it and is not changed.
func (c *Client) SignIn(ctx context.Context, email, password string) (*SignIn, error) {
	var out SignIn
	return &out, c.do(ctx, http.MethodPost, "/auth/password/login", map[string]string{"email": email, "password": password}, &out)
}

// ChangePassword gives the signed-in account a new password. The client's
// key must be the token of a sign-in with a password; the account's other
// sign-ins end.
func (c *Client) ChangePassword(ctx context.Context, current, new string) error {
	return c.do(ctx, http.MethodPost, "/auth/password/change", map[string]string{"current": current, "new": new}, nil)
}

// User is an account that signs in with a password.
type User struct {
	ID       string     `json:"id"`
	Email    string     `json:"email"`
	Role     string     `json:"role"` // admin, operator or viewer
	Tenant   string     `json:"tenant,omitempty"`
	Created  time.Time  `json:"created_at"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	// Signins is how many devices the account is signed in on.
	Signins int `json:"signins"`
	// You marks the account the request was made with.
	You bool `json:"you"`
}

// Invite is an invitation or a reset link that was not used yet. The link
// itself is known only to whoever made it.
type Invite struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // invite or reset
	Email     string    `json:"email,omitempty"`
	Role      string    `json:"role,omitempty"`
	Tenant    string    `json:"tenant,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	Created   time.Time `json:"created_at"`
	Expires   time.Time `json:"expires_at"`
}

// Users is the answer of GET /users.
type Users struct {
	Users   []User   `json:"users"`
	Invites []Invite `json:"invites"`
	// Tenants are the tenants an invitation can name.
	Tenants []string `json:"tenants"`
}

// Link is a fresh invitation or reset link. Token is shown this once; the
// address to send is the server's address followed by Path.
type Link struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Email   string    `json:"email,omitempty"`
	Role    string    `json:"role,omitempty"`
	Token   string    `json:"token"`
	Path    string    `json:"path"`
	Expires time.Time `json:"expires_at"`
}

// InviteUser is the body of POST /users/invite. Everything is optional:
// without Email the invited person chooses their own, Role defaults to
// operator and Hours to 72.
type InviteUser struct {
	Email  string `json:"email,omitempty"`
	Role   string `json:"role,omitempty"`
	Tenant string `json:"tenant,omitempty"`
	Hours  int    `json:"hours,omitempty"`
}

// LinkInfo says what a link is for.
type LinkInfo struct {
	Kind    string    `json:"kind"` // invite or reset
	Email   string    `json:"email,omitempty"`
	Role    string    `json:"role,omitempty"`
	Expires time.Time `json:"expires_at"`
	// MinPassword is the shortest password the server accepts.
	MinPassword int `json:"min_password,omitempty"`
}

// Signin is one device an account is signed in on.
type Signin struct {
	ID      string    `json:"id"`
	Device  string    `json:"device,omitempty"`
	IP      string    `json:"ip,omitempty"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
	// Current marks the sign-in the request was made with.
	Current bool `json:"current"`
}

// Users lists the accounts and the links still open. Managing accounts
// needs an admin of the whole installation.
func (c *Client) Users(ctx context.Context) (*Users, error) {
	var out Users
	return &out, c.do(ctx, http.MethodGet, "/users", nil, &out)
}

// InviteUser makes an invitation. Nobody can register without one.
func (c *Client) InviteUser(ctx context.Context, req InviteUser) (*Link, error) {
	var out Link
	return &out, c.do(ctx, http.MethodPost, "/users/invite", req, &out)
}

// ResetUser makes a link that sets a new password for an account. It is
// good for a day, and a newer one replaces the older.
func (c *Client) ResetUser(ctx context.Context, id string) (*Link, error) {
	var out Link
	return &out, c.do(ctx, http.MethodPost, "/users/"+url.PathEscape(id)+"/reset", nil, &out)
}

// SetUserRole changes an account's role. The last admin cannot lose it.
func (c *Client) SetUserRole(ctx context.Context, id, role string) error {
	return c.do(ctx, http.MethodPost, "/users/"+url.PathEscape(id)+"/role", map[string]string{"role": role}, nil)
}

// RemoveUser removes an account and ends its sign-ins. The server refuses
// the caller's own account and the last admin.
func (c *Client) RemoveUser(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/users/"+url.PathEscape(id), nil, nil)
}

// WithdrawInvite makes an invitation or a reset link useless.
func (c *Client) WithdrawInvite(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/users/invites/"+url.PathEscape(id), nil, nil)
}

// LinkInfo says what the token of an invitation or reset link is for. No
// key is needed. It fails once the link is used, withdrawn or has run out.
func (c *Client) LinkInfo(ctx context.Context, token string) (*LinkInfo, error) {
	var out LinkInfo
	return &out, c.do(ctx, http.MethodPost, "/auth/invite", map[string]string{"token": token}, &out)
}

// SignUp makes the account of an invitation and signs it in. No key is
// needed. Email is used only when the invitation names none.
func (c *Client) SignUp(ctx context.Context, token, email, password string) (*SignIn, error) {
	var out SignIn
	return &out, c.do(ctx, http.MethodPost, "/auth/signup", map[string]string{"token": token, "email": email, "password": password}, &out)
}

// ResetPassword sets a new password with the token of a reset link and
// signs in. No key is needed. The account's earlier sign-ins end.
func (c *Client) ResetPassword(ctx context.Context, token, password string) (*SignIn, error) {
	var out SignIn
	return &out, c.do(ctx, http.MethodPost, "/auth/reset", map[string]string{"token": token, "password": password}, &out)
}

// Signins lists the devices the signed-in account is signed in on. The
// client's key must be the token of a sign-in with a password.
func (c *Client) Signins(ctx context.Context) ([]Signin, error) {
	var out struct {
		Signins []Signin `json:"signins"`
	}
	err := c.do(ctx, http.MethodGet, "/auth/signins", nil, &out)
	return out.Signins, err
}

// EndSignin signs one of the account's devices out.
func (c *Client) EndSignin(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/auth/signins/"+url.PathEscape(id), nil, nil)
}

// Machine says where a session's commands run. Own is false on a server
// whose sessions have no machine of their own; then only Isolation is set.
type Machine struct {
	Own       bool   `json:"own"`
	Isolation string `json:"isolation"`
	Name      string `json:"name,omitempty"`
	State     string `json:"state,omitempty"` // running, asleep or none
	Image     string `json:"image,omitempty"`
	Memory    string `json:"memory,omitempty"`
	CPUs      string `json:"cpus,omitempty"`
	// SleepsInSeconds and MemoryUsedBytes are sent for a running machine.
	SleepsInSeconds int   `json:"sleeps_in_seconds,omitempty"`
	MemoryUsedBytes int64 `json:"memory_used_bytes,omitempty"`
}

// SessionMachine is one entry of the list of machines.
type SessionMachine struct {
	Name            string `json:"name"`
	SessionID       string `json:"session_id"`
	Title           string `json:"title"`
	Workspace       string `json:"workspace"`
	State           string `json:"state"` // running or asleep
	MemoryUsedBytes int64  `json:"memory_used_bytes,omitempty"`
}

// Machines is the answer to GET /machines. Memory is the limit of one machine.
type Machines struct {
	Own      bool             `json:"own"`
	Memory   string           `json:"memory,omitempty"`
	Machines []SessionMachine `json:"machines"`
}

// Machine returns where a session's commands run.
func (c *Client) Machine(ctx context.Context, sessionID string) (*Machine, error) {
	var out Machine
	return &out, c.do(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/machine", nil, &out)
}

// MachineAction puts a session's machine to sleep, wakes it or resets it
// (action "sleep", "wake" or "reset") and returns its state afterwards. The
// server answers 409 while a task runs in it, and when sessions have no
// machine of their own.
func (c *Client) MachineAction(ctx context.Context, sessionID, action string) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	err := c.do(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/machine", map[string]string{"action": action}, &out)
	return out.State, err
}

// Machines lists every session's machine. It needs an admin key.
func (c *Client) Machines(ctx context.Context) (*Machines, error) {
	var out Machines
	return &out, c.do(ctx, http.MethodGet, "/machines", nil, &out)
}
