package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/tools"
)

// Manifest describes a plugin (an MCP server plus Kite permissions).
//
//	name: github
//	version: 1.0.0
//	command: docker
//	args: [run, -i, --rm, -e, GITHUB_PERSONAL_ACCESS_TOKEN, ghcr.io/github/github-mcp-server]
//	env:
//	  GITHUB_PERSONAL_ACCESS_TOKEN: secret:github_token
//	permissions: [network, "secrets:github_token"]
//	tools: [create_issue, create_pull_request, list_repos]     # empty = all
//	readonly_tools: [list_repos, get_issue]                    # run without approval
type Manifest struct {
	Name        string `yaml:"name" json:"name"`
	Version     string `yaml:"version" json:"version"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Command     string `yaml:"command,omitempty" json:"command"`
	// URL reaches a server over Streamable HTTP instead of starting one:
	// set it or Command, not both. Headers are sent with every request; a
	// value "secret:<name>" is read from the vault.
	URL           string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers       map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Args          []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env           map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Permissions   []string          `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Tools         []string          `yaml:"tools,omitempty" json:"tools,omitempty"`
	ReadOnlyTools []string          `yaml:"readonly_tools,omitempty" json:"readonly_tools,omitempty"`
	Resources     []string          `yaml:"resources,omitempty" json:"resources,omitempty"`
	Enabled       bool              `yaml:"enabled" json:"enabled"`
	// Isolation "none" runs this plugin outside the OS isolation the others
	// get, for a server that cannot work inside it. Empty: isolated.
	Isolation string `yaml:"isolation,omitempty" json:"isolation,omitempty"`
	// CallTimeout is how many seconds one tool call may take before it is
	// given up (0: DefaultCallTimeout).
	CallTimeout int `yaml:"call_timeout,omitempty" json:"call_timeout,omitempty"`
	// Setup is shown to the user after `kite plugin add`.
	Setup string `yaml:"setup,omitempty" json:"setup,omitempty"`
}

// DefaultCallTimeout bounds one tool call of a plugin. A server that never
// answers would otherwise hold the run until the user cancels it.
const DefaultCallTimeout = 120 * time.Second

func (m *Manifest) callTimeout() time.Duration {
	if m.CallTimeout > 0 {
		return time.Duration(m.CallTimeout) * time.Second
	}
	return DefaultCallTimeout
}

// NeedsNetwork reports whether the plugin declares network permission.
func (m *Manifest) NeedsNetwork() bool { return m.hasPerm("network") }

// Secrets lists secret names the plugin may read.
func (m *Manifest) Secrets() []string {
	var out []string
	for _, p := range m.Permissions {
		if s, ok := strings.CutPrefix(p, "secrets:"); ok {
			out = append(out, s)
		}
	}
	return out
}

// MayWrite reports whether the plugin may change files in the workspace.
// Without the "write" permission it sees the workspace read-only.
func (m *Manifest) MayWrite() bool { return m.hasPerm("write") }

func (m *Manifest) hasPerm(p string) bool {
	for _, x := range m.Permissions {
		if x == p {
			return true
		}
	}
	return false
}

var pluginNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Validate checks a manifest.
func (m *Manifest) Validate() error {
	if !pluginNameRE.MatchString(m.Name) {
		return fmt.Errorf("plugin name %q must be lowercase letters, digits, - or _", m.Name)
	}
	if m.CallTimeout < 0 || m.CallTimeout > 3600 {
		return errors.New("plugin call_timeout must be between 0 and 3600 seconds")
	}
	if m.Isolation != "" && m.Isolation != "none" {
		return errors.New("plugin isolation must be empty or none")
	}
	switch {
	case m.Command == "" && m.URL == "":
		return errors.New("plugin command or url is required")
	case m.Command != "" && m.URL != "":
		return errors.New("a plugin has a command or a url, not both")
	case m.Command != "" && len(m.Headers) > 0:
		return errors.New("headers belong to a plugin with a url")
	}
	declared := map[string]bool{}
	for _, s := range m.Secrets() {
		declared[s] = true
	}
	if m.URL != "" {
		if err := checkRemoteURL(m.URL); err != nil {
			return err
		}
		if len(m.Args) > 0 || len(m.Env) > 0 {
			return errors.New("args and env belong to a plugin with a command")
		}
		if !m.NeedsNetwork() {
			return errors.New("a plugin with a url uses the network: add \"network\" to its permissions")
		}
		for k, v := range m.Headers {
			if s, ok := strings.CutPrefix(v, "secret:"); ok && !declared[s] {
				return fmt.Errorf("header %s uses secret %q which is not declared in permissions (add \"secrets:%s\")", k, s, s)
			}
		}
	}
	for k, v := range m.Env {
		if s, ok := strings.CutPrefix(v, "secret:"); ok && !declared[s] {
			return fmt.Errorf("env %s uses secret %q which is not declared in permissions (add \"secrets:%s\")", k, s, s)
		}
	}
	return nil
}

// PluginDir returns the plugin manifest directory.
func PluginDir(kiteDir string) string { return filepath.Join(kiteDir, "plugins") }

// LoadManifests reads all installed manifests. One that cannot be read or
// is not valid is an error.
func LoadManifests(kiteDir string) ([]*Manifest, error) {
	out, bad, err := LoadUsableManifests(kiteDir)
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, bad[0]
	}
	return out, nil
}

// LoadUsableManifests reads the installed manifests and leaves out those
// that cannot be read or are not valid, so that one broken file does not
// take every other app with it. bad says what was left out and why.
func LoadUsableManifests(kiteDir string) (out []*Manifest, bad []error, err error) {
	dir := PluginDir(kiteDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !(strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			bad = append(bad, err)
			continue
		}
		var m Manifest
		if err := yaml.Unmarshal(data, &m); err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		if err := m.Validate(); err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		out = append(out, &m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, bad, nil
}

// SaveManifest installs or updates a manifest.
func SaveManifest(kiteDir string, m *Manifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	dir := PluginDir(kiteDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, m.Name+".yaml"), data, 0o600)
}

// RemoveManifest uninstalls a plugin.
func RemoveManifest(kiteDir, name string) error {
	if !pluginNameRE.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	err := os.Remove(filepath.Join(PluginDir(kiteDir), name+".yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	return err
}

// SecretLookup resolves secret names from the vault.
type SecretLookup func(name string) (string, bool)

// Status is the state of one plugin in a session.
type Status struct {
	Name  string `json:"name"`
	State string `json:"status"` // starting, ready, failed
	Tools int    `json:"tools"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

// Manager runs the enabled plugins for one session.
type Manager struct {
	mu      sync.Mutex
	clients map[string]*Client
	tools   []tools.Tool
	Errors  []string
	status  map[string]*Status
	order   []string
	settled chan struct{} // closed when every plugin is ready or failed
	cancel  context.CancelFunc
	// what a restart needs
	manifests map[string]*Manifest
	ws        *sandbox.Workspace
	secrets   SecretLookup
	timeout   time.Duration
	restarts  map[string]int
	iso       *Isolation
	prepared  sync.Once
}

// maxRestarts bounds how often one crashed plugin is started again in a session.
const maxRestarts = 3

// Alive reports whether the plugin's process is still running.
func (c *Client) Alive() bool {
	select {
	case <-c.closed:
		return false
	default:
		return true
	}
}

// client returns the live client of a plugin, starting the plugin again if
// its process has exited (a crash, an idle timeout on the server's side).
func (m *Manager) client(ctx context.Context, name string) (*Client, error) {
	m.mu.Lock()
	c := m.clients[name]
	man := m.manifests[name]
	if c != nil && c.Alive() {
		m.mu.Unlock()
		return c, nil
	}
	if man == nil || m.restarts[name] >= maxRestarts {
		m.mu.Unlock()
		return nil, fmt.Errorf("plugin %s is not running", name)
	}
	m.restarts[name]++
	delete(m.clients, name)
	m.mu.Unlock()
	if c != nil {
		c.Close() // reap the exited process and close its pipes
	}
	sctx, done := context.WithTimeout(ctx, m.timeout)
	defer done()
	if _, err := m.start(sctx, man, m.ws, m.secrets); err != nil {
		return nil, fmt.Errorf("plugin %s exited and could not be restarted: %w", name, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clients[name], nil
}

// DefaultStartTimeout bounds one plugin's start (process, handshake, tool list).
const DefaultStartTimeout = 20 * time.Second

// StartBackground launches the enabled plugins without waiting for them.
// onChange is called (from other goroutines) when a plugin starts, becomes
// ready (with its tools) or fails. A slow or broken plugin never holds up
// the session: its tools simply arrive later, or not at all.
// Plugins run without OS isolation. Kite itself uses StartBackgroundIn.
func StartBackground(manifests []*Manifest, ws *sandbox.Workspace, secrets SecretLookup, timeout time.Duration, onChange func(Status, []tools.Tool)) *Manager {
	return StartBackgroundIn(nil, manifests, ws, secrets, timeout, onChange)
}

// Isolation says how plugin processes are confined: the same mechanism
// commands run under (sandbox.isolation), with the same hidden places.
type Isolation struct {
	Mode     string   // one of sandbox.Isolations
	Hidden   []string // extra places a plugin must not read (Kite's own directory, the workspace's protected files)
	Writable []string // extra directories a plugin may write
	// AllowUnisolated lets a manifest with isolation: none run outside the
	// isolation (plugins.allow_unisolated in the user's configuration). A
	// manifest is something one downloads; it alone does not get to leave.
	AllowUnisolated bool
}

// ErrUnisolated refuses a manifest that asks to run without isolation when
// the user's configuration does not allow it.
var ErrUnisolated = errors.New("the manifest asks for isolation: none, which needs plugins.allow_unisolated: true in your configuration (~/.kite/config.yaml)")

// StartBackgroundIn is StartBackground with plugins confined by iso (nil:
// not confined). A plugin has the network only if its manifest asks for it.
func StartBackgroundIn(iso *Isolation, manifests []*Manifest, ws *sandbox.Workspace, secrets SecretLookup, timeout time.Duration, onChange func(Status, []tools.Tool)) *Manager {
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{clients: map[string]*Client{}, status: map[string]*Status{}, settled: make(chan struct{}), cancel: cancel,
		manifests: map[string]*Manifest{}, ws: ws, secrets: secrets, timeout: timeout, restarts: map[string]int{}, iso: iso}
	var enabled []*Manifest
	for _, man := range manifests {
		if man.Enabled {
			enabled = append(enabled, man)
			m.manifests[man.Name] = man
			m.status[man.Name] = &Status{Name: man.Name, State: "starting"}
			m.order = append(m.order, man.Name)
		}
	}
	notify := func(st Status, ts []tools.Tool) {
		if onChange != nil {
			onChange(st, ts)
		}
	}
	var wg sync.WaitGroup
	for _, man := range enabled {
		wg.Add(1)
		go func(man *Manifest) {
			defer wg.Done()
			notify(Status{Name: man.Name, State: "starting"}, nil)
			// getting the machine ready for isolation happens once per
			// process and can take a while the first time; it is not the
			// plugin being slow, so it does not count against its timeout
			m.prepare(ws)
			began := time.Now()
			sctx, done := context.WithTimeout(ctx, timeout)
			ts, err := m.start(sctx, man, ws, secrets)
			timedOut := sctx.Err() == context.DeadlineExceeded
			done()
			m.mu.Lock()
			st := m.status[man.Name]
			st.Ms = time.Since(began).Milliseconds()
			if err != nil {
				msg := err.Error()
				if timedOut {
					msg = fmt.Sprintf("plugin %s did not start within %s", man.Name, timeout)
				}
				st.State, st.Error = "failed", msg
				m.Errors = append(m.Errors, msg)
				if c := m.clients[man.Name]; c != nil {
					delete(m.clients, man.Name)
					go c.Close()
				}
			} else {
				st.State, st.Tools = "ready", len(ts)
				m.tools = append(m.tools, ts...)
			}
			snap := *st
			m.mu.Unlock()
			notify(snap, ts)
		}(man)
	}
	go func() { wg.Wait(); close(m.settled) }()
	return m
}

// StartAll launches enabled plugins and waits until each is ready or failed.
func StartAll(ctx context.Context, manifests []*Manifest, ws *sandbox.Workspace, secrets SecretLookup) *Manager {
	return StartAllIn(ctx, nil, manifests, ws, secrets)
}

// StartAllIn is StartAll with plugins confined by iso.
func StartAllIn(ctx context.Context, iso *Isolation, manifests []*Manifest, ws *sandbox.Workspace, secrets SecretLookup) *Manager {
	m := StartBackgroundIn(iso, manifests, ws, secrets, 60*time.Second, nil)
	select {
	case <-m.settled:
	case <-ctx.Done():
	}
	return m
}

// WaitReady waits until every plugin is ready or failed, at most d. It
// reports whether all have settled.
func (m *Manager) WaitReady(d time.Duration) bool {
	if m == nil {
		return true
	}
	select {
	case <-m.settled:
		return true
	case <-time.After(d):
		return false
	}
}

// Statuses returns the plugins' states in manifest order.
func (m *Manager) Statuses() []Status {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.order))
	for _, n := range m.order {
		out = append(out, *m.status[n])
	}
	return out
}

func (m *Manager) start(ctx context.Context, man *Manifest, ws *sandbox.Workspace, secrets SecretLookup) ([]tools.Tool, error) {
	env := sandbox.ScrubEnv(os.Environ())
	resolved := map[string]string{}
	for k, v := range man.Env {
		if name, ok := strings.CutPrefix(v, "secret:"); ok {
			val, found := secrets(name)
			if !found {
				return nil, fmt.Errorf("plugin %s needs secret %q: run `kite secrets set %s`", man.Name, name, name)
			}
			v = val
		}
		v = expand(v, ws)
		resolved[k] = v
		env = append(env, k+"="+v)
	}
	args := make([]string, len(man.Args))
	for i, a := range man.Args {
		a = expand(a, ws)
		// ${NAME} in args refers to the plugin's own env (so secrets can be passed as arguments)
		for k, v := range resolved {
			a = strings.ReplaceAll(a, "${"+k+"}", v)
		}
		args[i] = a
	}
	var c *Client
	var err error
	if man.URL != "" {
		c, err = m.connect(ctx, man, secrets)
	} else {
		c, err = m.launch(ctx, man, args, env, ws)
	}
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	old := m.clients[man.Name]
	m.clients[man.Name] = c
	m.mu.Unlock()
	if old != nil && old != c {
		old.Close()
	}
	list, err := c.ListTools(ctx)
	if err != nil {
		// a server that cannot list its tools is of no use: do not leave it
		// running, and do not leave it registered as if it were
		m.mu.Lock()
		if m.clients[man.Name] == c {
			delete(m.clients, man.Name)
		}
		m.mu.Unlock()
		c.Close()
		return nil, fmt.Errorf("plugin %s: list tools: %w", man.Name, err)
	}
	allowed := map[string]bool{}
	for _, t := range man.Tools {
		allowed[t] = true
	}
	ro := map[string]bool{}
	for _, t := range man.ReadOnlyTools {
		ro[t] = true
	}
	var out []tools.Tool
	for _, t := range list {
		if len(allowed) > 0 && !allowed[t.Name] {
			continue
		}
		out = append(out, &pluginTool{plugin: man.Name, tool: t, mgr: m, network: man.NeedsNetwork(), readOnly: ro[t.Name], timeout: man.callTimeout()})
	}
	return out, nil
}

// Tools returns all plugin tools.
func (m *Manager) Tools() []tools.Tool {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]tools.Tool(nil), m.tools...)
}

// Close stops all plugin processes.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	if m.cancel != nil {
		m.cancel() // stops plugins that are still starting
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.clients {
		_ = c.Close()
	}
	m.clients = map[string]*Client{}
}

func expand(s string, ws *sandbox.Workspace) string {
	return strings.ReplaceAll(s, "{workspace}", ws.Root)
}

var toolNameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// pluginTool adapts an MCP tool to Kite's tool interface.
type pluginTool struct {
	plugin   string
	tool     Tool
	mgr      *Manager
	network  bool
	readOnly bool // from manifest only: server hints are not trusted for policy
	timeout  time.Duration
}

func (p *pluginTool) Name() string {
	return toolName(p.plugin, p.tool.Name)
}

func (p *pluginTool) Def() llm.ToolDef {
	schema := p.tool.InputSchema
	if len(schema) == 0 || string(schema) == "null" {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	desc := fmt.Sprintf("[plugin %s] %s", p.plugin, p.tool.Description)
	if len(desc) > 1024 {
		desc = desc[:1024]
	}
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: p.Name(), Description: desc, Parameters: schema}}
}

func (p *pluginTool) Action(env *tools.Env, args json.RawMessage) (policy.Action, error) {
	summary := fmt.Sprintf("%s/%s %s", p.plugin, p.tool.Name, compact(args, 200))
	return policy.Action{Tool: p.Name(), Kind: policy.KindPlugin, Plugin: p.plugin, PluginTool: p.tool.Name,
		PluginNetwork: p.network, PluginReadOnly: p.readOnly, Summary: summary}, nil
}

func (p *pluginTool) Run(parent context.Context, env *tools.Env, args json.RawMessage) (string, error) {
	limit := p.timeout
	if limit <= 0 {
		limit = DefaultCallTimeout
	}
	// ending the context sends notifications/cancelled to the server
	ctx, done := context.WithTimeout(parent, limit)
	defer done()
	c, err := p.mgr.client(ctx, p.plugin)
	if err != nil {
		return "", err
	}
	res, err := c.CallTool(ctx, p.tool.Name, args)
	if err != nil && !c.Alive() && ctx.Err() == nil {
		// the process died during the call: start it again and try once more
		if c, err = p.mgr.client(ctx, p.plugin); err == nil {
			res, err = c.CallTool(ctx, p.tool.Name, args)
		}
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
			return "", fmt.Errorf("%s did not answer within %s (plugin %s); the call was cancelled. Try smaller input, or raise call_timeout in the plugin's manifest", p.tool.Name, limit, p.plugin)
		}
		return "", err
	}
	text := res.Text
	if env != nil && env.MaxOutput > 0 && len(text) > env.MaxOutput {
		text = cutText(text, env.MaxOutput) + "\n… [plugin output truncated]"
	}
	if res.IsError {
		return text, errors.New("plugin tool reported an error")
	}
	return text, nil
}

func compact(raw json.RawMessage, max int) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > max {
		s = cutText(s, max) + "…"
	}
	return s
}

// cutText is at most n bytes of s, not splitting a character: half a
// character is not valid UTF-8, and a provider may refuse the whole request.
func cutText(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// toolName is the name an app's tool has for the model. Providers cap tool
// names at 64 characters. A longer name is shortened and ends in a hash of
// the full name, so two long names with the same beginning stay different.
func toolName(plugin, tool string) string {
	n := "mcp__" + plugin + "__" + toolNameSanitizer.ReplaceAllString(tool, "_")
	if len(n) <= 64 {
		return n
	}
	sum := sha256.Sum256([]byte(plugin + "\x00" + tool))
	return n[:55] + "_" + hex.EncodeToString(sum[:4])
}

// launch starts a plugin's process: under the manager's isolation, unless
// there is none or the manifest opts out.
func (m *Manager) launch(ctx context.Context, man *Manifest, args, env []string, ws *sandbox.Workspace) (*Client, error) {
	if m.iso != nil && man.Isolation == "none" && !m.iso.AllowUnisolated {
		return nil, fmt.Errorf("plugin %s: %w", man.Name, ErrUnisolated)
	}
	if m.iso == nil || man.Isolation == "none" {
		return Start(ctx, man.Name, man.Command, args, env, ws.Root)
	}
	ex := m.executor(man, ws)
	plan, err := ex.Plan()
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", man.Name, err)
	}
	// the wrappers (bwrap, sandbox-exec) need a path; outside them the
	// command is looked up as it always was
	command := man.Command
	if p, err := exec.LookPath(command); err == nil {
		command = p
	}
	cmd, started, err := ex.Command(append([]string{command}, args...), env)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", man.Name, err)
	}
	c, err := StartCommand(ctx, man.Name, cmd, started)
	if err != nil && plan.Mode != sandbox.IsolationNone {
		return nil, fmt.Errorf("%w (it ran under %s isolation; if this server cannot work inside it, set `isolation: none` in its manifest)", err, plan.Mode)
	}
	return c, err
}

// executor is the isolation one app runs under.
func (m *Manager) executor(man *Manifest, ws *sandbox.Workspace) *sandbox.Executor {
	ex := &sandbox.Executor{Workspace: ws, Isolation: m.iso.Mode, Hidden: m.iso.Hidden, Writable: m.iso.Writable, AllowNetwork: man.NeedsNetwork(),
		// an app reads the workspace; it writes there only with the "write"
		// permission, and never to what runs or steers later, outside this
		// isolation: git's hooks and configuration, and the project's own
		// Kite settings
		WorkspaceReadOnly: !man.MayWrite(), GuardReadOnly: true,
		ReadOnly: []string{filepath.Join(ws.Root, ".git"), filepath.Join(ws.Root, ".kite")}}
	if ex.Isolation == sandbox.IsolationContainer {
		// a machine per app: on a server, the docker group is root on the
		// host, and an app there would be one exploit away from it
		ex.Box = "app-" + man.Name
	}
	return ex
}

// prepare resolves the isolation once, before any plugin is started under it.
func (m *Manager) prepare(ws *sandbox.Workspace) {
	if m.iso == nil {
		return
	}
	m.prepared.Do(func() {
		ex := &sandbox.Executor{Workspace: ws, Isolation: m.iso.Mode, Hidden: m.iso.Hidden, Writable: m.iso.Writable}
		_, _ = ex.Plan() // an error comes back from launch, with the plugin's name
	})
}

// connect reaches a plugin that is a server somewhere else. There is no
// process of Kite's to isolate: what the server can do is its own affair, and
// what it is sent is the tool arguments and the headers of its manifest.
func (m *Manager) connect(ctx context.Context, man *Manifest, secrets SecretLookup) (*Client, error) {
	headers := map[string]string{}
	for k, v := range man.Headers {
		if name, ok := strings.CutPrefix(v, "secret:"); ok {
			val, found := secrets(name)
			if !found {
				return nil, fmt.Errorf("plugin %s needs secret %q: run `kite secrets set %s`", man.Name, name, name)
			}
			v = val
		}
		headers[k] = v
	}
	return Connect(ctx, man.Name, man.URL, headers)
}
