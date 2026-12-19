// Package agent is Kite's orchestrator: it compiles intent into a task spec,
// drives a bounded state machine (compile → plan → execute → verify → repair → done),
// routes every model call, gates every tool call through the policy engine,
// predicts the outcome of risky actions before running them, runs independent
// research in parallel subagents, verifies the result and learns across runs.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devmoos/kite/internal/agents"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/tools"
	"github.com/devmoos/kite/internal/vault"
)

// Event is something that happened during a run (streamed to CLI, API and dashboard).
type Event struct {
	Seq       int64          `json:"seq,omitempty"`
	SessionID string         `json:"session_id"`
	Type      string         `json:"type"`
	Time      time.Time      `json:"time"`
	Data      map[string]any `json:"data"`
}

// ephemeral events are streamed but not persisted.
var ephemeral = map[string]bool{"delta": true, "reasoning": true}

// Approval is a user's answer to an approval request.
type Approval string

// Approval answers.
const (
	ApproveOnce   Approval = "allow"
	ApproveAlways Approval = "always"
	ApproveDeny   Approval = "deny"
)

// ApprovalRequest asks a human whether an action may run.
type ApprovalRequest struct {
	ID         string        `json:"id"`
	SessionID  string        `json:"session_id"`
	Action     policy.Action `json:"action"`
	Reason     string        `json:"reason"`
	Prediction *Prediction   `json:"prediction,omitempty"`
	// Question and Options are set when the agent asks the user something
	// (ask_user); the reply is Answer(text).
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`
	// Secret and Target are set when the request is about using a vault secret.
	Secret string `json:"secret,omitempty"`
	Target string `json:"target,omitempty"`
}

// Approver answers approval requests. A nil Approver denies every "ask".
type Approver interface {
	Approve(ctx context.Context, req ApprovalRequest) (Approval, error)
}

// Options configure a run.
type Options struct {
	Mode      string  // router mode
	Pin       string  // force a model alias
	BudgetUSD float64 // per-task budget override (0 = config)
	NoVerify  bool
	NoCompile bool
	NoPlugins bool
	// NoSecrets keeps the vault's secrets away from the run and its
	// subagents: nothing can be passed to a command or a request. Model
	// credentials still work.
	NoSecrets bool
	MaxSteps  int
	Foresight string // off, risky, all (default from config: risky)
	Subagent  bool
	// Writer makes a subagent a writer: it may edit files and run commands in
	// its own workspace copy (still no subagents, memory writes or verify).
	Writer bool
	// OffPeak defers the run to the next discounted price window (if any
	// configured model has one).
	OffPeak  bool
	APIKeyID string
	// Instructions are added to the system prompt of a new session: the
	// standing brief of a specialised run such as `kite audit`.
	Instructions string
	// Invariants are added to the run's trajectory rules (see trajectory.go),
	// e.g. "only_write:src/**" for a writer subagent with a file scope.
	Invariants []string
}

// Deps are the shared services an agent needs.
type Deps struct {
	Config   *config.Config
	Store    *store.Store
	Vault    *vault.Vault
	Approver Approver
	Sink     func(Event)
	// Clients overrides model clients per provider (tests).
	Clients map[string]ModelClient
	// KiteDir is the per-user directory (plugins).
	KiteDir string
	// Health is the provider circuit breaker and latency record. A long-lived
	// process (the server) shares one across its runs; nil gives each run its own.
	Health *router.Health
	// Automations lets the run propose schedules and webhooks (nil: the
	// tools are not offered, as in a run with no server behind it).
	Automations tools.Automations
}

// ModelClient is implemented by *llm.Client.
type ModelClient interface {
	Chat(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (*llm.Response, error)
}

// Result summarises a finished run.
type Result struct {
	SessionID string             `json:"session_id"`
	State     State              `json:"state"`
	Final     string             `json:"final"`
	Changes   []tools.FileChange `json:"changes"`
	Verified  bool               `json:"verified"`
	// Unverified: the run ended, but no check ran that could have failed.
	Unverified   bool              `json:"unverified"`
	VerifyReport string            `json:"verify_report,omitempty"`
	CostUSD      float64           `json:"cost_usd"`
	Steps        int               `json:"steps"`
	Repairs      int               `json:"repairs"`
	Error        string            `json:"error,omitempty"`
	Spec         *Spec             `json:"spec,omitempty"`
	Trajectory   *TrajectoryReport `json:"trajectory,omitempty"`
}

// Agent runs tasks in one session.
type Agent struct {
	// resumed describes a run that stopped without finishing (the process
	// died); the next task is told where it stood.
	resumed string
	// persona is the built-in agent the current task is addressed to (it
	// starts with @name), and personaTask the task without that address
	persona     *agents.Agent
	personaTask string
	// what the progress file of the project is kept from (see progress.go)
	progressMu     sync.Mutex
	progressTask   string
	continued      string
	failedAttempts []string
	// systemPersona is the agent whose brief is in this session's system prompt
	systemPersona string
	// promptStarted is set once the session has a system prompt
	promptStarted bool
	// runVersion is the version of the changes when the task started
	runVersion int
	// the last failing tool call and how often it came back unchanged
	failMu sync.Mutex
	// deniedCalls are the calls (tool and arguments) turned down in the
	// task in hand, with the reason: such a call is not judged again
	deniedMu    sync.Mutex
	deniedCalls map[string]string
	// checksMu keeps two verifier subagents from running the checks at once
	checksMu sync.Mutex
	failKey  string
	failN    int
	// protectedSeen remembers which protected files' values are already
	// hidden (path → size and time when read).
	protectedSeen map[string]string
	protectedMu   sync.Mutex
	protectedFull sync.Once
	// toolLimit narrows the tools of the last calls of a run ("write", "none").
	toolLimit string
	// protectedFiles are the workspace's protected files, as last listed.
	protectedFiles []string
	// hiddenNow are the protected files the next command cannot read.
	hiddenNow []string
	// spoolDir holds copies of guarded files too large for a snapshot.
	spoolDir string
	deps     Deps
	cfg      *config.Config
	opts     Options
	sess     *store.Session
	ws       *sandbox.Workspace
	project  *config.Project
	engine   *policy.Engine
	router   *router.Router
	creds    *vault.Credentials
	reg      *tools.Registry
	env      *tools.Env
	mem      *memory.Memory
	plugins  *mcp.Manager
	// services lists the connected services for the system prompt.
	services []string
	redact   *vault.Redactor
	// activeTools are the app tools the model asked for with find_tools (used
	// only while there are too many app tools to send every schema).
	activeTools map[string]bool
	toolMu      sync.Mutex
	// secretGrants are the secret@target pairs the user approved in this run.
	secretGrants map[string]bool

	mu       sync.Mutex
	clients  map[string]ModelClient
	messages []llm.Message
	budget   *sharedBudget
	// own is what this agent's own model calls cost, without its
	// subagents': the budget is shared, so its total would also count
	// siblings running at the same time
	own      sharedBudget
	ownStart float64

	// per-run state
	fsm             *FSM
	spec            *Spec
	failures        int
	verifiedVersion int
	verifyFailed    bool
	verifiedReal    bool // the last verification passed and checked at least one thing
	largeTreeOnce   sync.Once
	tokenRatio      map[string]float64 // per model: actual/estimated prompt tokens
	lastVerify      string
	usedMemories    []int64
	proofsChecked   bool
	proofsFailed    bool // the check failed: serve nothing that needs a proof
	denials         int
	toolErrors      []string
	foresightMode   string
	traj            atomic.Pointer[Trajectory] // replaced at the start of each run while app callbacks may still emit
	parent          *Agent
	lastWindow      int
	lastModel       string // cache affinity for the router
}

type sharedBudget struct {
	mu sync.Mutex
	b  cost.Budget
}

func (s *sharedBudget) add(usd float64) {
	s.mu.Lock()
	s.b.Add(usd)
	s.mu.Unlock()
}

func (s *sharedBudget) snapshot() cost.Budget {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b
}

// New creates an agent for a new session in workspace.
func New(ctx context.Context, deps Deps, workspace, permission string, opts Options) (*Agent, error) {
	ws, err := sandbox.NewWorkspace(workspace)
	if err != nil {
		return nil, err
	}
	if permission == "" {
		permission = deps.Config.Policy.Permission
	}
	if opts.Mode == "" {
		opts.Mode = deps.Config.DefaultMode
	}
	sess := &store.Session{Workspace: ws.Root, Mode: opts.Mode, Permission: permission, APIKeyID: opts.APIKeyID}
	if err := deps.Store.CreateSession(ctx, sess); err != nil {
		return nil, err
	}
	return build(ctx, deps, sess, ws, opts, nil)
}

// Resume reopens an existing session.
func Resume(ctx context.Context, deps Deps, sessionID string, opts Options) (*Agent, error) {
	sess, err := deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	ws, err := sandbox.NewWorkspace(sess.Workspace)
	if err != nil {
		return nil, fmt.Errorf("workspace of session %s: %w", sess.ID, err)
	}
	if opts.Mode == "" {
		opts.Mode = sess.Mode
	}
	a, err := build(ctx, deps, sess, ws, opts, nil)
	if err != nil {
		return nil, err
	}
	raws, err := deps.Store.LoadMessages(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range raws {
		var m llm.Message
		if err := json.Unmarshal(r, &m); err == nil {
			a.messages = append(a.messages, m)
		}
	}
	a.recover(ctx)
	return a, nil
}

// recover picks up a run that never reached a final state: the process was
// killed or crashed. The last checkpoint says where it stood, so the plan is
// restored, calls left without a result are closed, and the next task is told
// what is unknown instead of assuming those calls ran.
func (a *Agent) recover(ctx context.Context) {
	state, raw, err := a.deps.Store.LastCheckpoint(ctx, a.sess.ID)
	if err != nil || State(state).Terminal() {
		return
	}
	var ck struct {
		Steps int              `json:"steps"`
		Plan  []tools.PlanStep `json:"plan"`
	}
	_ = json.Unmarshal(raw, &ck)
	if len(ck.Plan) > 0 {
		a.env.Plan.Set(ck.Plan, "")
	}
	answered := map[string]bool{}
	for _, m := range a.messages {
		if m.Role == "tool" {
			answered[m.ToolCallID] = true
		}
	}
	var open []string
	if n := len(a.messages); n > 0 {
		for _, tc := range a.messages[n-1].ToolCalls {
			if !answered[tc.ID] {
				open = append(open, tc.Function.Name)
				a.appendMessages(ctx, llm.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name,
					Content: "interrupted: Kite stopped before this call returned. It may or may not have run; check the workspace before relying on it."})
			}
		}
	}
	a.resumed = fmt.Sprintf("The previous run of this session stopped unexpectedly in state %q after %d step(s) and never finished.", state, ck.Steps)
	if len(open) > 0 {
		a.resumed += " These calls have no result: " + strings.Join(open, ", ") + ". Inspect the workspace before assuming any of them took effect."
	}
	a.emit("resumed", map[string]any{"from_state": state, "steps": ck.Steps, "plan_steps": len(ck.Plan), "open_calls": open})
}

func build(ctx context.Context, deps Deps, sess *store.Session, ws *sandbox.Workspace, opts Options, parent *Agent) (*Agent, error) {
	if err := ValidateGraph(); err != nil {
		return nil, err
	}
	if parent != nil {
		// what a run may not have, its subagents may not have either
		opts.NoPlugins = opts.NoPlugins || parent.opts.NoPlugins
		opts.NoSecrets = opts.NoSecrets || parent.opts.NoSecrets
	}
	cfg := deps.Config
	engine, err := policy.New(sess.Permission, cfg.Policy, ws)
	if err != nil {
		return nil, err
	}
	// in a machine of its own a command may become root: it reaches
	// nothing of this computer
	engine.InOwnMachine(cfg.Sandbox.Isolation == sandbox.IsolationContainer)
	project, err := config.LoadProject(ws.Root)
	if err != nil {
		return nil, fmt.Errorf("read .kite/project.yaml: %w", err)
	}
	creds := vault.NewCredentials(cfg, deps.Vault)
	a := &Agent{
		deps: deps, cfg: cfg, opts: opts, sess: sess, ws: ws, project: project, engine: engine,
		creds: creds, clients: map[string]ModelClient{}, parent: parent,
	}
	for k, v := range deps.Clients {
		a.clients[k] = v
	}
	a.router = router.New(cfg, func(p string) bool {
		if _, ok := a.clients[p]; ok {
			return true
		}
		return creds.Has(p)
	})
	if deps.Health != nil {
		a.router.UseHealth(deps.Health)
	}
	if parent != nil {
		a.router = parent.router
		a.budget = parent.budget
	} else {
		a.budget = &sharedBudget{}
	}
	var secretValues []string
	if deps.Vault != nil {
		secretValues = deps.Vault.Values()
	}
	for p := range cfg.Providers {
		if k, _, ok := creds.Key(p); ok && k != "" {
			secretValues = append(secretValues, k)
		}
	}
	a.redact = vault.NewRedactor(secretValues...)
	a.mem = memory.New(deps.Store, ws.Root, sess.ID)
	a.mem.ProofOnly = deps.Config.Proof.Enabled
	a.foresightMode = opts.Foresight
	if a.foresightMode == "" {
		a.foresightMode = "risky"
	}

	a.env = &tools.Env{
		WS: ws,
		Exec: &sandbox.Executor{Workspace: ws, Timeout: time.Duration(cfg.Policy.CommandTimeoutSec) * time.Second,
			MaxOutput: cfg.Policy.MaxOutputBytes, Isolation: cfg.Sandbox.Isolation, Writable: cfg.Sandbox.Writable,
			AllowNetwork: engine.NetworkEnabled(), Redactor: a.redact, Hidden: []string{deps.KiteDir},
			Box: boxOwner(sess), BoxImage: cfg.Sandbox.Image, BoxMemory: cfg.Sandbox.Memory, BoxCPUs: cfg.Sandbox.CPUs,
			BoxUserNS: cfg.Sandbox.Container.UserNS, BoxNoSudo: cfg.Sandbox.Container.NoSudo},
		Changes:   tools.NewChangeTracker(ws),
		Plan:      &tools.Plan{},
		Memory:    a.mem,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		MaxOutput: cfg.Policy.MaxOutputBytes,
	}
	a.env.Spawn = a.spawn
	a.env.Protected = engine.IsProtected
	a.env.Redact = a.redact.Redact
	a.env.Procs = tools.NewProcs()
	a.env.Search = a.searchConfig()
	a.env.Ask = a.askUser
	a.env.Verify = func(ctx context.Context) (string, bool, error) {
		rep := a.verify(ctx)
		return rep.Text, rep.OK && !rep.Unreviewed, nil
	}

	all := tools.Builtins()
	all = append(all, findTools{a}, useSkill{a})
	if deps.Automations != nil && !opts.Subagent {
		a.env.Automations = deps.Automations
		all = append(all, tools.Automation()...)
	}
	a.reg = tools.NewRegistry(all...)
	if opts.Subagent && opts.Writer {
		a.reg = a.reg.Filter(func(t tools.Tool) bool {
			switch t.Name() {
			case "spawn_subagents", "remember", "verify", "ask_user", "git_commit", "git_branch", "start_process", "process_output", "stop_process":
				return false
			}
			return true
		})
	} else if opts.Subagent {
		a.reg = a.reg.Filter(func(t tools.Tool) bool {
			switch t.Name() {
			case "read_file", "list_files", "search", "git_status", "git_diff", "recall", "update_plan",
				"use_skill", "glob", "read_many", "outline", "json_query", "repo_map", "find_symbol", "git_log", "git_show", "git_blame", "sqlite_query", "calc":
				return true
			}
			return false
		})
	}
	// Apps start in the background: a slow or broken one must not hold up the
	// session. Their tools join the registry when they are ready.
	if !opts.NoPlugins && parent == nil && deps.KiteDir != "" {
		// a manifest that is not valid is reported and left out; the others start
		manifests, bad, err := mcp.LoadUsableManifests(deps.KiteDir)
		for _, b := range bad {
			a.emit("warning", map[string]any{"message": "plugins: skipped " + b.Error()})
		}
		if err != nil {
			a.emit("warning", map[string]any{"message": "plugins: " + err.Error()})
		} else if len(manifests) > 0 {
			timeout := time.Duration(cfg.Plugins.StartTimeoutSec) * time.Second
			// an app does not read what the policy protects in the workspace
			// (.env, keys) any more than a command does
			hidden := append([]string{deps.KiteDir}, tools.ProtectedFiles(ws.Root, engine.IsProtected, maxProtectedFiles)...)
			iso := &mcp.Isolation{Mode: cfg.PluginIsolation(), Hidden: hidden, Writable: cfg.Sandbox.Writable, AllowUnisolated: cfg.Plugins.AllowUnisolated}
			a.plugins = mcp.StartBackgroundIn(iso, manifests, ws, func(name string) (string, bool) {
				if deps.Vault == nil {
					return "", false
				}
				v, ok, err := deps.Vault.Get(name)
				return v, ok && err == nil
			}, timeout, func(st mcp.Status, ts []tools.Tool) {
				for _, t := range ts {
					if err := a.reg.Add(t); err != nil {
						a.emit("warning", map[string]any{"message": "app " + st.Name + ": " + err.Error()})
					}
				}
				a.emit("plugin", map[string]any{"name": st.Name, "status": st.State, "tools": st.Tools, "error": st.Error, "ms": st.Ms})
			})
		}
	}
	if !opts.NoPlugins && deps.KiteDir != "" && deps.Vault != nil {
		a.connectServices(deps.KiteDir, deps.Vault)
	}
	return a, nil
}

// connectServices gives the agent one tool per operation of every service
// the user connected with "kite connect". The credentials stay in the
// client; the redactor learns them so that an API that echoes a token back
// cannot show it to the model.
func (a *Agent) connectServices(kiteDir string, v *vault.Vault) {
	store := connect.NewStore(v)
	conns, err := store.List()
	if err != nil {
		a.emit("warning", map[string]any{"message": "connections: " + err.Error()})
		return
	}
	if len(conns) == 0 {
		return
	}
	catalog := connect.LoadCatalog(kiteDir)
	for _, conn := range conns {
		p, ok := catalog.Get(conn.Provider)
		if !ok {
			a.emit("warning", map[string]any{"message": fmt.Sprintf("connection %s: no provider called %s", conn.Name, conn.Provider)})
			continue
		}
		for _, s := range conn.Secrets() {
			a.redact.Add(s)
		}
		c := connect.NewClient(p, conn, store)
		c.OnSecret = a.redact.Add
		n := 0
		for _, t := range connect.Tools(c) {
			// a subagent that only investigates gets the operations that
			// only read; one that writes gets them all, behind the same gate
			if a.opts.Subagent && !a.opts.Writer {
				if ro, ok := t.(interface{ ReadOnly() bool }); !ok || !ro.ReadOnly() {
					continue
				}
			}
			if err := a.reg.Add(t); err != nil {
				a.emit("warning", map[string]any{"message": "connection " + p.Name + ": " + err.Error()})
				continue
			}
			n++
		}
		title := p.Title
		if title == "" {
			title = p.Name
		}
		a.services = append(a.services, fmt.Sprintf("%s (%s, %d tools)", conn.Name, title, n))
	}
}

// Plugins reports the state of the session's apps.
func (a *Agent) Plugins() []mcp.Status { return a.plugins.Statuses() }

// Close releases plugin processes.
func (a *Agent) Close() {
	a.dropSpool()
	a.env.Procs.StopAll()
	a.plugins.Close()
}

// Processes lists the session's background processes.
func (a *Agent) Processes() []tools.ProcInfo { return a.env.Procs.List() }

// StopProcesses ends every background process of the session.
func (a *Agent) StopProcesses() { a.env.Procs.StopAll() }

// StopProcess ends one background process.
func (a *Agent) StopProcess(id string) bool { return a.env.Procs.Stop(id) }

// searchConfig picks the web_search backend: a search key in the vault
// (brave_api_key, tavily_api_key) if there is one, else keyless DuckDuckGo.
// The key is used by Kite itself; the model never sees it.
func (a *Agent) searchConfig() *tools.SearchConfig {
	if a.deps.Vault != nil {
		for _, p := range []string{"brave", "tavily"} {
			if v, ok, err := a.deps.Vault.Get(p + "_api_key"); err == nil && ok && v != "" {
				return &tools.SearchConfig{Provider: p, Key: v}
			}
		}
	}
	return nil
}

// Session returns the session record.
func (a *Agent) Session() *store.Session { return a.sess }

// Workspace returns the workspace root.
func (a *Agent) Workspace() string { return a.ws.Root }

// Engine exposes the policy engine.
func (a *Agent) Engine() *policy.Engine { return a.engine }

// Changes returns the current file changes.
func (a *Agent) Changes() []tools.FileChange { return a.env.Changes.Changes() }

// Undo reverts files changed in this process.
func (a *Agent) Undo() error { return a.env.Changes.Undo() }

// ToolNames lists available tools.
func (a *Agent) ToolNames() []string { return tools.SortedNames(a.reg) }

// SetMode changes the router mode for later runs.
func (a *Agent) SetMode(m string) { a.opts.Mode = m; a.sess.Mode = m }

// Note records an event in the session on behalf of its host, e.g. the
// webhook delivery that started it.
func (a *Agent) Note(typ string, data map[string]any) { a.emit(typ, data) }

func (a *Agent) emit(typ string, data map[string]any) {
	ev := Event{SessionID: a.sess.ID, Type: typ, Time: time.Now(), Data: data}
	if t := a.traj.Load(); t != nil {
		t.Observe(typ, data)
	}
	if !ephemeral[typ] && a.deps.Store != nil {
		if stored, err := a.deps.Store.AppendEvent(context.Background(), a.sess.ID, typ, data); err == nil {
			ev.Seq = stored.Seq
		}
	}
	if a.deps.Sink != nil {
		a.deps.Sink(ev)
	}
}

func (a *Agent) appendMessages(ctx context.Context, msgs ...llm.Message) {
	a.mu.Lock()
	a.messages = append(a.messages, msgs...)
	a.mu.Unlock()
	anys := make([]any, len(msgs))
	for i, m := range msgs {
		anys[i] = m
	}
	if err := a.deps.Store.AppendMessages(ctx, a.sess.ID, anys...); err != nil {
		a.emit("warning", map[string]any{"message": "persist messages: " + err.Error()})
	}
}

func (a *Agent) verifyCommands() []string {
	cmds := a.project.Verify
	if len(cmds) == 0 {
		cmds = config.DetectVerify(a.ws.Root)
	}
	return append(append([]string(nil), cmds...), a.project.Hooks.BeforeDone...)
}

// checksFingerprint is the project file as it is on disk now.
func (a *Agent) checksFingerprint() string {
	data, err := config.ReadWorkspaceFile(a.ws.Root, filepath.FromSlash(policy.ProjectFile))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Run executes one user request to completion.
func (a *Agent) Run(ctx context.Context, input string) (*Result, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("empty task")
	}
	a.resetRunState(ctx)
	if a.sess.Title == "" {
		a.sess.Title = titleFrom(input)
	}
	a.sess.Status = store.StatusRunning
	a.warnIf(a.deps.Store.UpdateSession(ctx, a.sess), "save the session status")
	a.applyGuards(ctx)
	a.hideProtectedValues()
	a.emit("session", map[string]any{"id": a.sess.ID, "workspace": a.ws.Root, "mode": a.opts.Mode, "permission": a.engine.Mode(), "task": input, "invariants": a.opts.Invariants, "fsm": fsmVersion})
	// a task that starts with @name is addressed to a built-in agent
	a.persona, a.personaTask = agents.Mention(input)
	if a.opts.Subagent {
		a.persona = nil
	} else if a.persona == nil && a.project.Agent != "" {
		// the project names the agent its tasks run as
		if def, ok := agents.Get(a.project.Agent); ok {
			a.persona, a.personaTask = def, input
		} else {
			a.emit("warning", map[string]any{"message": fmt.Sprintf("agent: %s in %s names no built-in agent; the task runs without a role", a.project.Agent, policy.ProjectFile)})
		}
	}
	// An agent that works read-only narrows the run: while the task is its,
	// no file is changed, whatever permission the run was started with.
	// (Subagents are read-only altogether.)
	if !a.opts.Subagent {
		if a.persona != nil && a.persona.Permission == policy.ReadOnly {
			a.engine.NoWrites("@" + a.persona.Name)
		} else {
			a.engine.NoWrites("")
		}
	}
	if persona := a.persona; persona != nil {
		a.emit("agent", map[string]any{"name": persona.Name, "title": persona.Title, "description": persona.Description, "apps": persona.Apps, "writes": persona.Permission != policy.ReadOnly})
	}
	// the state of the task is kept in the project's progress file, if it has one
	a.progressMu.Lock()
	a.failedAttempts, a.continued = nil, ""
	a.progressMu.Unlock()
	a.progressTask = truncateStr(strings.Join(strings.Fields(input), " "), 240)
	a.keepProgress("running")
	// what "done" means when the task starts; a change is reported at its end
	checksBefore := a.checksFingerprint()
	defer func() {
		if after := a.checksFingerprint(); after != checksBefore {
			a.emit("warning", map[string]any{"message": "the project's checks (" + policy.ProjectFile + ") changed during this task: look at the change before you trust the next result"})
		}
	}()
	a.warnIsolation()
	// give quick apps a moment so their tools are there for the first step
	a.plugins.WaitReady(2 * time.Second)
	// the compile state is the machine's initial state; record it as a transition too
	a.emit("state", map[string]any{"from": "", "to": StateCompile, "reason": "task received", "step": 0})

	res, runErr := a.run(ctx, input)
	a.dropSpool()

	res.SessionID = a.sess.ID
	res.State = a.fsm.State
	res.Steps = a.fsm.Steps
	res.Repairs = a.fsm.Repairs
	res.Changes = a.env.Changes.Changes()
	res.Spec = a.spec
	res.CostUSD = a.runCost()
	if runErr != nil {
		res.Error = runErr.Error()
	}

	// The final trajectory check decides the outcome: a run that broke an
	// invariant is not done, whatever the state machine reached. It is
	// evaluated as if the run had finished in the state it claims, before
	// that state is written anywhere.
	claimed := res.State
	tr := a.traj.Load().CheckFinished(string(claimed))
	if !tr.OK && claimed == StateDone {
		res.State = StateFailed
		res.Verified = false
		first := tr.Violations[0]
		res.Error = fmt.Sprintf("trajectory invariant violated: %s (%s)", first.Rule, first.Subject)
		if runErr == nil {
			runErr = errors.New(res.Error)
		}
	}
	res.Unverified = res.State == StateUnverified
	res.Trajectory = &tr

	switch res.State {
	case StateDone:
		a.sess.Status = store.StatusDone
	case StateUnverified:
		a.sess.Status = store.StatusUnverified
	case StateCancelled:
		a.sess.Status = store.StatusCancelled
	default:
		a.sess.Status = store.StatusFailed
	}
	a.sess.State = string(res.State)
	if err := a.deps.Store.UpdateSession(context.Background(), a.sess); err != nil {
		a.emit("warning", map[string]any{"message": "could not save the session status: " + err.Error()})
	}

	if len(res.Changes) > 0 {
		a.emit("changes", map[string]any{"files": res.Changes})
	}
	if !a.opts.Subagent {
		a.learn(context.Background(), input, res)
	}
	a.emit("trajectory", map[string]any{"phase": "final", "ok": tr.OK, "facts": tr.Facts, "rules": tr.Rules,
		"invariants": tr.Invariants, "violations": tr.Violations})
	a.keepProgress(string(res.State))
	// "claimed" lets a replay of the log reach the same verdict: it is the
	// state the run had reached before the final check.
	a.emit("done", map[string]any{"state": res.State, "claimed": claimed, "cost_usd": res.CostUSD, "steps": res.Steps, "repairs": res.Repairs,
		"verified": res.Verified, "unverified": res.Unverified, "error": res.Error, "files_changed": len(res.Changes), "invariants_hold": tr.OK})
	return res, runErr
}

// runCost is what the current task cost. A subagent reports only its own
// calls, so a parent that adds its subagents' costs does not count the
// shared total twice; the lead agent reports the task's total, its
// subagents included.
func (a *Agent) runCost() float64 {
	if a.opts.Subagent {
		return a.own.snapshot().SpentTask - a.ownStart
	}
	return a.budget.snapshot().SpentTask
}

func (a *Agent) resetRunState(ctx context.Context) {
	a.ownStart = a.own.snapshot().SpentTask
	maxSteps := a.opts.MaxSteps
	if maxSteps <= 0 {
		maxSteps = a.cfg.Agent.MaxSteps
	}
	a.fsm = NewFSM(Bounds{MaxSteps: maxSteps, MaxRepairs: a.cfg.Agent.MaxRepairs})
	a.traj.Store(NewTrajectory(a.opts.Invariants))
	// a new request starts with a clean slate: the person may have changed
	// their mind about what was denied
	a.deniedMu.Lock()
	a.deniedCalls = nil
	a.deniedMu.Unlock()
	a.fsm.OnTransition = func(t Transition) {
		a.sess.State = string(t.To)
		ckErr := a.deps.Store.Checkpoint(context.Background(), a.sess.ID, string(t.To), map[string]any{
			"transition": t, "steps": a.fsm.Steps, "repairs": a.fsm.Repairs, "plan": a.planSnapshot(),
			"changes_version": a.env.Changes.Version, "messages": len(a.messages),
		})
		a.emit("state", map[string]any{"from": t.From, "to": t.To, "reason": t.Reason, "step": t.Step})
		a.warnIf(ckErr, "write the checkpoint for state "+string(t.To))
	}
	a.failures, a.denials = 0, 0
	a.toolErrors = nil
	a.verifiedVersion = -1
	a.runVersion = a.env.Changes.Version
	a.verifyFailed = false
	a.verifiedReal = false
	a.lastVerify = ""
	if a.parent == nil {
		a.budget.mu.Lock()
		a.budget.b = cost.Budget{TaskLimit: a.cfg.Budget.PerTaskUSD, DailyLimit: a.cfg.Budget.DailyUSD}
		if a.opts.BudgetUSD > 0 {
			a.budget.b.TaskLimit = a.opts.BudgetUSD
		}
		if a.opts.Mode == "cheap" && (a.budget.b.TaskLimit == 0 || a.budget.b.TaskLimit > 0.10) && a.opts.BudgetUSD == 0 {
			a.budget.b.TaskLimit = 0.10
		}
		if spent, err := a.deps.Store.SpentSince(ctx, startOfDay(time.Now())); err == nil {
			a.budget.b.SpentToday = spent
		}
		a.budget.mu.Unlock()
	}
}

// refreshSystemPrompt puts the system prompt first, and replaces it at the
// start of a task when what it is built from (skills, memory, the proof
// state, the project) changed since: a resumed session or a second task
// would otherwise keep a prompt that lists a skill set aside or misses a new
// one. The stored first message stays; the next resume rebuilds it again.
func (a *Agent) refreshSystemPrompt(ctx context.Context) {
	a.mu.Lock()
	a.promptStarted = len(a.messages) > 0
	if a.promptStarted && a.systemPersona == "" && a.messages[0].Role == "system" {
		// a resumed session: its role is the one its first prompt carried
		if m := personaRE.FindStringSubmatch(a.messages[0].Content); m != nil {
			a.systemPersona = m[1]
		}
	}
	a.mu.Unlock()
	sys := a.systemPrompt()
	a.mu.Lock()
	stale := len(a.messages) > 0 && a.messages[0].Role == "system" && a.messages[0].Content != sys
	if stale {
		a.messages[0].Content = sys
	}
	empty := len(a.messages) == 0
	a.mu.Unlock()
	if empty {
		a.appendMessages(ctx, llm.Message{Role: "system", Content: sys})
	}
}

// personaRE finds the role a stored system prompt was written for.
var personaRE = regexp.MustCompile(`(?m)^## You are working as @([a-z0-9-]+) \(`)

// promptPersona is the role the system prompt carries: the one the session
// began with, kept when the prompt is rebuilt, so that a role named in a
// later task stays with that task's request.
func (a *Agent) promptPersona() *agents.Agent {
	if !a.promptStarted {
		return a.persona
	}
	p, _ := agents.Get(a.systemPersona)
	return p
}

func (a *Agent) run(ctx context.Context, input string) (*Result, error) {
	res := &Result{}
	class := router.Classify(input)
	if err := a.waitOffPeak(ctx, class); err != nil {
		a.to(StateCancelled, "cancelled while waiting for the off-peak window")
		return res, err
	}
	// the check comes first: the system prompt lists the skills, and a
	// skill the check sets aside must not be in it
	if a.parent == nil {
		a.checkProofs(ctx)
	}
	a.refreshSystemPrompt(ctx)
	brief, used, err := a.mem.Brief(ctx, input)
	if err == nil {
		a.usedMemories = used
	}

	// 1. Intent compiler.
	a.prefetch(ctx, class)
	a.spec = a.compileSpec(ctx, input, class)
	if a.spec.Critical {
		class.Critical = true
	}
	a.emit("spec", map[string]any{"spec": a.spec, "formal": a.spec.Formal(), "class": class.Kind, "reason": class.Reason})
	if ctx.Err() != nil {
		a.to(StateCancelled, "cancelled")
		return res, ctx.Err()
	}

	// 2. Dynamic scheduler.
	plan := a.schedule(class, a.spec)
	a.emit("schedule", map[string]any{"workflow": plan.Workflow, "reason": plan.Reason, "verify": plan.Verify, "foresight": plan.Foresight})
	a.foresightMode = plan.Foresight

	var userMsg strings.Builder
	if persona := a.persona; persona != nil {
		rest := a.personaTask
		if rest == "" {
			rest = "Say in two sentences what you do, and ask what to work on."
		}
		if a.systemPersona == persona.Name {
			// the role is in the system prompt of this session already
			userMsg.WriteString(rest)
		} else {
			// a session that began without this role: the brief goes first
			userMsg.WriteString(persona.Brief() + "\n\n## The request\n\n" + rest)
		}
	} else {
		userMsg.WriteString(input)
	}
	if brief != "" {
		userMsg.WriteString("\n\n<memory>\n" + brief + "</memory>")
	}
	if a.spec.Compiled || len(a.spec.Postconditions) > 0 || len(a.spec.Invariants) > 0 {
		userMsg.WriteString("\n\n" + a.spec.Markdown())
	}
	pre, failedPre := a.checkPreconditions(ctx)
	if stop, why := a.preconditionsBlock(ctx, failedPre); stop {
		a.to(StateFailed, why)
		return res, errors.New(why)
	}
	if pre != "" {
		userMsg.WriteString("\n\n" + pre)
	}
	if plan.Workflow == WorkflowParallelEdit {
		note, err := a.parallelEdits(ctx, input, a.spec.Edits)
		switch {
		case err == nil:
			userMsg.WriteString("\n\n" + note)
		case ctx.Err() != nil:
			a.to(StateCancelled, "cancelled")
			return res, ctx.Err()
		default:
			a.emit("warning", map[string]any{"message": "parallel edits did not run: " + err.Error()})
			userMsg.WriteString("\n\n(Kite planned parallel edits but could not run them: " + err.Error() + ". Make the changes yourself.)")
		}
	}
	if plan.Workflow == WorkflowParallel {
		reports, err := a.spawn(ctx, a.spec.Subtasks)
		if err == nil {
			userMsg.WriteString("\n\n## Parallel research results (from isolated read-only subagents)\n")
			for i, r := range reports {
				fmt.Fprintf(&userMsg, "### %s\n%s\n", a.spec.Subtasks[i], r)
			}
		} else {
			a.emit("warning", map[string]any{"message": "parallel research failed: " + err.Error()})
		}
	}
	if a.resumed != "" {
		userMsg.WriteString("\n\n## Interrupted run\n" + a.resumed)
		a.resumed = ""
	}
	a.appendMessages(ctx, llm.Message{Role: "user", Content: userMsg.String()})

	if class.Kind == router.KindChat {
		a.to(StateExecute, "short question: no plan needed")
	} else {
		a.to(StatePlan, "multi-step task: plan first")
	}

	// 3. Execute / verify / repair loop.
	for {
		if err := ctx.Err(); err != nil {
			a.to(StateCancelled, "cancelled by user")
			return res, err
		}
		if err := a.refreshDailySpend(ctx); err != nil {
			a.to(StateFailed, err.Error())
			return res, fmt.Errorf("stopped: %w", err)
		}
		if over, why := a.budget.snapshot().Exceeded(); over {
			a.to(StateFailed, why)
			return res, fmt.Errorf("stopped: %s", why)
		}
		if over, why := a.keyOverBudget(ctx); over {
			a.to(StateFailed, why)
			return res, fmt.Errorf("stopped: %s", why)
		}
		if !a.fsm.Step() {
			a.to(StateFailed, "step limit reached")
			return res, fmt.Errorf("stopped after %d steps (agent.max_steps)", a.fsm.Bounds.MaxSteps)
		}
		a.maybeCompact(ctx)
		a.warnStepsLeft(ctx)

		resp, err := a.callModel(ctx, class)
		if err != nil {
			if ctx.Err() != nil {
				a.to(StateCancelled, "cancelled by user")
				return res, ctx.Err()
			}
			a.to(StateFailed, "model error: "+err.Error())
			return res, err
		}
		msg := resp.Message
		msg.Content = a.redact.Redact(msg.Content)
		// The history keeps redacted arguments; the calls run with the originals.
		calls := msg.ToolCalls
		if len(calls) > 0 {
			msg.ToolCalls = make([]llm.ToolCall, len(calls))
			for i, c := range calls {
				c.Function.Arguments = a.redact.Redact(c.Function.Arguments)
				msg.ToolCalls[i] = c
			}
		}
		a.appendMessages(ctx, msg)
		if msg.Content != "" {
			a.emit("assistant", map[string]any{"content": msg.Content, "tool_calls": len(msg.ToolCalls)})
		}

		if len(msg.ToolCalls) == 0 {
			if resp.FinishReason == "length" {
				a.appendMessages(ctx, llm.Message{Role: "user", Content: "Your answer was cut off by the output limit. Continue exactly where you stopped."})
				continue
			}
			if a.fsm.State == StatePlan {
				a.to(StateExecute, "model answered without tools")
			}
			res.Final = msg.Content
			if !plan.Verify && plan.Workflow == WorkflowDirect && a.cfg.Agent.AutoVerify && a.env.Changes.Version != a.runVersion {
				// a short question that ended up writing files is no longer
				// one: what it changed is verified like any other change
				plan.Verify = true
				a.emit("schedule", map[string]any{"workflow": plan.Workflow, "reason": "the answer changed files: verifying them", "verify": true, "foresight": plan.Foresight})
			}
			if plan.Verify && !a.opts.NoVerify && a.needsVerify() {
				a.to(StateVerify, "model reports completion")
				rep := a.verify(ctx)
				res.VerifyReport = rep.Text
				res.Verified = rep.OK && rep.Checked > 0 && !rep.Unreviewed
				if res.Verified {
					if err := a.finish(StateDone, rep.Summary); err != nil {
						res.Verified = false
						return res, err
					}
					return res, nil
				}
				if rep.OK {
					// Nothing failed because nothing was checked, or the review
					// could not run. That is not a verification.
					a.emit("verify_vacuous", map[string]any{"reason": rep.Summary})
					if err := a.finish(StateUnverified, rep.Summary); err != nil {
						res.Verified = false
						return res, err
					}
					return res, nil
				}
				a.failures++
				if a.fsm.Repairs >= a.fsm.Bounds.MaxRepairs {
					a.to(StateFailed, "verification still failing after repairs")
					return res, errors.New("verification failed: " + rep.Summary)
				}
				a.to(StateRepair, rep.Summary)
				a.appendMessages(ctx, llm.Message{Role: "user", Content: "Kite verification FAILED. Do not claim success.\n\n" + rep.Text +
					"\n\nWrite a short repair plan with update_plan (root cause first), fix the problem, then finish again. Repair attempt " +
					fmt.Sprintf("%d of %d.", a.fsm.Repairs, a.fsm.Bounds.MaxRepairs)})
				a.to(StateExecute, "repair plan")
				continue
			}
			if plan.Verify && !a.opts.NoVerify && a.verifiedReal && a.env.Changes.Version == a.verifiedVersion {
				// A verification already passed on exactly this state of the files.
				a.to(StateVerify, "model reports completion")
				res.VerifyReport = a.lastVerify
				res.Verified = true
				if err := a.finish(StateDone, "verified earlier in this run; no changes since"); err != nil {
					res.Verified = false
					return res, err
				}
				return res, nil
			}
			reason := "nothing to verify"
			switch {
			case a.opts.NoVerify:
				reason = "verification was switched off"
			case !plan.Verify:
				reason = "no verification planned for this kind of task"
			}
			a.emit("verify_vacuous", map[string]any{"reason": reason})
			if err := a.finish(StateUnverified, reason); err != nil {
				res.Verified = false
				return res, err
			}
			return res, nil
		}

		if a.fsm.State == StatePlan {
			reason := "plan written"
			if !onlyPlanCalls(msg.ToolCalls) {
				reason = "executing"
			}
			a.to(StateExecute, reason)
		}
		a.execToolCalls(ctx, calls)
	}
}

func onlyPlanCalls(calls []llm.ToolCall) bool {
	for _, c := range calls {
		if c.Function.Name != "update_plan" {
			return false
		}
	}
	return true
}

func (a *Agent) needsVerify() bool {
	if a.verifyFailed {
		return true // a failed verification is never waved through, changed files or not
	}
	if a.env.Changes.Version == a.verifiedVersion {
		return false
	}
	return a.env.Changes.Version > 0 || len(a.spec.Postconditions) > 0 && a.spec.Kind != string(router.KindChat) && a.spec.Kind != string(router.KindResearch)
}

func (a *Agent) planSnapshot() []tools.PlanStep {
	steps, _ := a.env.Plan.Snapshot()
	return steps
}

func (a *Agent) systemPrompt() string {
	shell, _ := sandbox.Shell()
	var sb strings.Builder
	fmt.Fprintf(&sb, `You are Kite, a precise, security-conscious software agent working in a local workspace.

Environment:
- Workspace root: %s (all relative paths resolve here)
- OS: %s/%s, shell for run_shell: %s
- Permission mode: %s. Every tool call passes a host-side policy gate; denied calls return a reason. Do not try to work around a denial: adapt or explain.

How to work:
1. For anything beyond a trivial answer, call update_plan first with short concrete steps, and keep it updated.
2. Investigate before editing: list_files, search, read_file. For independent investigations use spawn_subagents.
3. Batch your tool calls. Every reply is a full model round trip, so put every call that does not depend on another call's result into the same reply: five files are five read_file calls in one reply, two unrelated API lists are two calls in one reply. Calls of one reply run together (reads at the same time, changes in the order you gave). Use a separate reply only when you need a result first.
4. Make minimal, focused changes with edit_file (exact old_string from a fresh read_file) or write_file for new files.
5. Run the project's tests/build/lint with run_shell or verify before finishing. Fix failures you caused.
6. Use remember for durable facts, decisions, known bugs, preferences or reusable procedures worth keeping across sessions.
7. Never print, copy or exfiltrate secrets. Never use the network unless the task requires it.
8. Finish with a concise summary: what changed (files), how it was verified, anything left open. No filler.
`, filepathToSlash(a.ws.Root), runtime.GOOS, runtime.GOARCH, shell, a.engine.Mode())
	if v := a.verifyCommands(); len(v) > 0 {
		fmt.Fprintf(&sb, "\nProject verification commands: %s\n", strings.Join(v, " ; "))
	}
	if a.opts.Instructions != "" {
		fmt.Fprintf(&sb, "\nStanding instructions for this session:\n%s\n", a.opts.Instructions)
	}
	// The role of the agent the task is addressed to belongs here, with the
	// rules, where it is kept for the whole session; the project's own
	// instructions follow it.
	if persona := a.promptPersona(); persona != nil && !a.opts.Subagent {
		fmt.Fprintf(&sb, "\n%s\n", persona.Brief())
		a.systemPersona = persona.Name
	}
	if a.project.Instructions != "" {
		fmt.Fprintf(&sb, "\nProject instructions (.kite/project.yaml):\n%s\n", a.project.Instructions)
	}
	if list := a.skillList(); len(list) > 0 {
		sb.WriteString("\nSkills (instructions written for this project or user; call use_skill with the name before a task one of them fits):\n")
		for _, s := range list {
			fmt.Fprintf(&sb, "- %s: %s\n", s.Name, s.Description)
		}
	}
	if len(a.services) > 0 {
		fmt.Fprintf(&sb, "\nConnected services: %s. Their tools are named api__<connection>__<operation>; when they are not listed among your tools, find them with find_tools. Authentication is added for you: never ask for or handle their credentials.\n", strings.Join(a.services, ", "))
	}
	// project notes are read inside the workspace only, a protected path is
	// left out, and a secret Kite knows is taken out before the model sees it
	notes := memory.ProjectNotes(a.ws.Root, func(rel string) bool {
		return a.engine.IsProtected(filepath.Join(a.ws.Root, rel))
	})
	if notes != "" {
		fmt.Fprintf(&sb, "\nProject notes:\n%s", a.redact.Redact(notes))
	}
	return sb.String()
}

func filepathToSlash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

func titleFrom(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 80 {
		s = s[:80] + "…"
	}
	return s
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

var isolationWarned sync.Once

// warnIsolation says, once per process, that commands run without OS
// isolation although the configuration asked for it (sandbox.isolation: auto
// on a machine that has nothing to offer). The gate still decides what runs;
// what is missing is the layer underneath it.
func (a *Agent) warnIsolation() {
	if a.opts.Subagent || a.env.Exec == nil {
		return
	}
	plan, err := a.env.Exec.Plan()
	if err != nil || !plan.Degraded {
		return
	}
	isolationWarned.Do(func() {
		what := "commands run without OS isolation"
		if plan.Mode != sandbox.IsolationNone {
			what = "commands run with less OS isolation than this system offers (" + plan.Mode + ")"
		}
		a.emit("warning", map[string]any{"message": what + ": " + plan.Detail + ". Run `kite doctor` for details."})
	})
}

// applyGuards adds the guards remembered for this workspace to the run's
// invariants. It happens here, at the start of every run, so that a guard
// holds however the run was started: the dashboard, the API or `kite run`.
func (a *Agent) applyGuards(ctx context.Context) {
	if a.parent != nil || a.opts.Subagent || a.deps.Store == nil {
		return
	}
	gs, err := a.deps.Store.ListGuards(ctx, a.ws.Root)
	if err != nil {
		a.warnIf(err, "read the guards of this workspace")
		return
	}
	seen := map[string]bool{}
	for _, v := range a.opts.Invariants {
		seen[v] = true
	}
	added := false
	for _, g := range gs {
		if !seen[g.Invariant] && ValidInvariant(g.Invariant) {
			seen[g.Invariant] = true
			a.opts.Invariants = append(a.opts.Invariants, g.Invariant)
			added = true
		}
	}
	if added {
		if t := a.traj.Load(); t != nil {
			t.SetInvariants(a.opts.Invariants)
		}
	}
}

// stepsLeftWarning is how many model calls before the limit the model is told
// to finish.
const stepsLeftWarning = 5

// warnStepsLeft keeps a run from ending at the step limit with nothing. A
// model that is exploring keeps exploring: told once, it agrees and reads one
// more file. So the end of a run is enforced, not only announced:
//
//   - five calls before the limit it is told to deliver what it has;
//   - on the call before the last it gets only the tools that write files;
//   - on the last call it gets no tools, so the call is its answer.
func (a *Agent) warnStepsLeft(ctx context.Context) {
	max := a.fsm.Bounds.MaxSteps
	left := max - a.fsm.Steps + 1 // the call about to be made included
	a.toolLimit = ""
	if max < 3*stepsLeftWarning {
		return
	}
	say := func(text string) {
		a.appendMessages(ctx, llm.Message{Role: "user", Content: "[kite] " + text})
	}
	switch left {
	case stepsLeftWarning:
		say(fmt.Sprintf("%d of %d steps are left for this task. Stop exploring. Use them to deliver the result: write the files the task asks for now, with what you have, and say what is unfinished. Nothing is kept from a run that ends at the limit without its result. The last two steps are reserved: one for writing files only, one for your final answer.", left, max))
		a.emit("warning", map[string]any{"message": fmt.Sprintf("%d of %d steps left; the model was told to deliver the result now", left, max)})
	case 2:
		a.toolLimit = "write"
		say("Two steps are left. In this one only the tools that write files are available: write or complete the result now. The next step is your final answer.")
	case 1:
		a.toolLimit = "none"
		say("This is the last step and no tools are available. Give your final answer: what was done, what the result is and what is unfinished.")
	}
}

// writeTools are the tools that create or change files and do nothing else.
var writeTools = map[string]bool{"write_file": true, "edit_file": true, "multi_edit": true, "apply_patch": true}

// limitTools applies the end-of-run restriction to the tools offered.
func (a *Agent) limitTools(defs []llm.ToolDef) []llm.ToolDef {
	switch a.toolLimit {
	case "none":
		return nil
	case "write":
		var out []llm.ToolDef
		for _, d := range defs {
			if writeTools[d.Function.Name] {
				out = append(out, d)
			}
		}
		return out
	}
	return defs
}

// boxOwner is the session whose machine a session's commands run in: its
// own, or for a subagent its parent's, so that a subagent leaves no machine
// of its own behind.
func boxOwner(sess *store.Session) string {
	if sess.ParentID != "" {
		return sess.ParentID
	}
	return sess.ID
}
