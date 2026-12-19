// Package server is Kite's local HTTP API and web dashboard.
//
// The CLI is one client; the dashboard and any SDK are others. Everything is
// authenticated with API keys created by `kite keys create` (only hashes are stored).
package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/otlp"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
	"github.com/devmoos/kite/internal/version"
)

//go:embed web
var webFS embed.FS

// Server serves the API.
type Server struct {
	deps agent.Deps
	mu   sync.Mutex
	// apiRoutes are the patterns registered behind the key check, in order
	apiRoutes []string
	// openRoutes are the other patterns of the API (not the dashboard's files)
	openRoutes []string
	runs       map[string]*run
	// machineOps counts, per session, the sleeps and resets of its machine
	// that are under way; no turn starts while one is
	machineOps map[string]int
	// tracer sends traces of runs to a collector; nil when none is configured
	tracer  *otlp.Exporter
	broker  *broker
	limiter *limiter
	// failed counts requests without a valid key, per client address
	failed *limiter
	// guesses counts wrong passwords per account and address; acctGuesses
	// per account, whatever address they come from. An address that has
	// not failed passes acctGuesses, so a lockout cannot keep the owner
	// out. hashing is the number of passwords being checked at once.
	guesses     *limiter
	acctGuesses *limiter
	hashing     chan struct{}
	lockouts    lockoutLog
	csp         string
	streams     streamTokens
	// oidc holds sign-ins with an identity provider
	oidc   oidcState
	idem   idempotency
	logins logins
	hooks  hookState
	mux    *http.ServeMux
	// proxies are server.trusted_proxies, parsed
	proxies []*net.IPNet
}

type run struct {
	mu        sync.Mutex
	agent     *agent.Agent
	cancel    context.CancelFunc
	busy      bool
	turns     int // counts started turns, so an idle timer can tell if it is stale
	approvals map[string]chan agent.Approval
	pending   map[string]agent.ApprovalRequest
}

// processIdle is how long a session's background commands keep running after
// its last turn ended.
var processIdle = 30 * time.Minute

// New creates a server. deps.Sink and deps.Approver are set by the server.
func New(deps agent.Deps) *Server {
	if deps.Health == nil {
		// one record for the whole process: a provider that failed in one run
		// is avoided by the next instead of being rediscovered each time
		deps.Health = router.HealthFor(deps.Config)
	}
	s := &Server{deps: deps, runs: map[string]*run{}, broker: newBroker(), limiter: newLimiter(deps.Config.Server.RatePerMinute), failed: newLimiter(30),
		guesses: &limiter{rate: 1.0 / 30, burst: 10, buckets: map[string]*bucket{}}, acctGuesses: &limiter{rate: 1.0 / 30, burst: 10, buckets: map[string]*bucket{}}, hashing: make(chan struct{}, 4), csp: pageCSP()}
	s.proxies, _ = deps.Config.Server.ProxyNets() // a bad entry is reported by config validation
	if deps.Config.Telemetry.TracesTo != "" {
		// a bad address is reported by config validation
		s.tracer, _ = otlp.New(deps.Config.Telemetry, func(name string) (string, bool) {
			if deps.Vault == nil {
				return "", false
			}
			v, ok, err := deps.Vault.Get(name)
			return v, ok && err == nil
		}, version.Version)
	}
	s.routes()
	return s
}

// writeLimit bounds how long an answer may take to send. Event streams are
// open-ended and exempt.
const writeLimit = 5 * time.Minute

// Handler returns the HTTP handler. Every answer but an event stream gets a
// write deadline, so a client that stops reading cannot hold a connection.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/events") && !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeLimit))
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", s.csp)
		if s.overHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// /v1 is the versioned name of the same API: /v1/sessions is /sessions
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/"); ok {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/" + rest
			r2.URL.RawPath = ""
			r = r2
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	m := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	m.Handle("GET /", http.FileServer(http.FS(sub)))
	// routes without the key check: each answers for itself who may call it
	open := func(pattern string, h http.HandlerFunc) {
		s.openRoutes = append(s.openRoutes, pattern)
		m.HandleFunc(pattern, h)
	}
	open("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": version.Version})
	})
	open("GET /oauth/callback", s.oauthCallback)
	open("GET /auth/oidc", s.oidcInfo)
	open("GET /auth/oidc/login", s.oidcLogin)
	open("GET /auth/oidc/callback", s.oidcCallback)
	open("POST /auth/oidc/exchange", s.oidcTrade)
	open("POST /auth/oidc/signout", s.oidcSignout)
	open("GET /auth/password", s.passwordInfo)
	open("POST /auth/password/login", s.passwordLogin)
	open("POST /auth/password/change", s.passwordChange)
	open("POST /auth/invite", s.inviteInfo)
	open("GET /auth/invite", s.inviteInfoGet)
	open("POST /auth/signup", s.signup)
	open("POST /auth/reset", s.resetPassword)
	open("GET /auth/signins", s.listSignins)
	open("DELETE /auth/signins/{id}", s.endSignin)
	open("POST /hooks/{name}", s.deliver)
	open("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.openAPI()) })
	api := func(pattern string, h http.HandlerFunc) {
		s.apiRoutes = append(s.apiRoutes, pattern)
		m.Handle(pattern, s.auth(h))
	}
	api("POST /sessions", s.idempotent(s.createSession))
	api("GET /sessions", s.listSessions)
	api("GET /sessions/{id}", s.getSession)
	api("GET /sessions/{id}/machine", s.sessionMachine)
	api("POST /sessions/{id}/machine", s.machineAction)
	api("GET /machines", s.listMachines)
	api("POST /sessions/{id}/messages", s.postMessage)
	api("GET /sessions/{id}/events", s.events)
	api("GET /sessions/{id}/cost", s.sessionCost)
	api("GET /sessions/{id}/diff", s.sessionDiff)
	api("GET /sessions/{id}/audit", s.sessionAudit)
	api("GET /sessions/{id}/trajectory", s.sessionTrajectory)
	api("GET /sessions/{id}/approvals", s.listApprovals)
	api("POST /sessions/{id}/approvals/{aid}", s.answerApproval)
	api("POST /sessions/{id}/cancel", s.cancel)
	api("GET /cost", s.globalCost)
	api("GET /metrics", s.metrics)
	api("GET /audit", s.globalAudit)
	api("GET /models", s.models)
	api("GET /plugins", s.plugins)
	api("GET /keys", s.keys)
	api("POST /keys", s.createKey)
	api("POST /keys/{id}/revoke", s.revokeKey)
	api("POST /keys/{id}/budget", s.keyBudget)
	api("GET /memory", s.memoryList)
	api("GET /files", s.listFiles)
	api("POST /auth/stream-token", s.streamToken)
	api("GET /hooks", s.listHooks)
	api("POST /hooks", s.addHook)
	api("DELETE /hooks/{name}", s.removeHook)
	api("GET /hooks/{name}/secret", s.hookSecret)
	s.extraRoutes(api)
	s.mux = m
}

type ctxKey int

const keyCtx ctxKey = 1

func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Requests without a valid key are counted per address before any
		// key is checked, so guessing keys is slow and costs no lookups.
		// The request is counted as a failure first and uncounted once its
		// key proves good, so requests sent at once cannot all slip past a
		// check made before any of them was counted.
		// An address past the limit is still let in with a key that is
		// good: the lockout is for guessing, and a valid key is not a guess
		// (an office behind one NAT would otherwise lose its dashboard to a
		// single bad client).
		ip := "ip:" + s.clientIP(r)
		locked := !s.failed.allow(ip)
		fail := func(code int, msg string) {
			if locked {
				w.Header().Set("Retry-After", "30")
				code, msg = 429, "too many requests without a valid API key; wait and try again"
			}
			writeErr(w, code, msg)
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var k *store.APIKey
		if token == "" && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events") {
			// EventSource cannot set headers. Prefer a short-lived stream
			// token (POST /auth/stream-token); the key itself is still
			// accepted in ?token= for older clients.
			if st := r.URL.Query().Get("stream_token"); st != "" {
				// a stream token dies with the key that asked for it
				if k = s.streams.key(st); k == nil || !s.deps.Store.APIKeyActive(r.Context(), k.ID) {
					k = nil
					fail(401, "stream token is unknown or expired")
					return
				}
			} else {
				token = r.URL.Query().Get("token")
			}
		}
		if k == nil {
			if token == "" {
				fail(401, "missing API key: send Authorization: Bearer <key> (create one with `kite keys create`)")
				return
			}
			var err error
			if strings.HasPrefix(token, "kses_") {
				// a sign-in with the identity provider
				if k = s.signedIn(r.Context(), token); k == nil {
					fail(401, "the sign-in has ended; sign in again")
					return
				}
			} else if k, err = s.deps.Store.VerifyAPIKey(r.Context(), token); err != nil {
				fail(401, "invalid or revoked API key")
				return
			}
		}
		if !locked {
			s.failed.refund(ip)
		}
		if !s.limiter.allow(k.ID) {
			w.Header().Set("Retry-After", "10")
			writeErr(w, 429, "rate limit exceeded")
			return
		}
		if reason := roleRefuses(k.Role, r.Method, r.URL.Path); reason != "" {
			writeErr(w, 403, reason)
			return
		}
		if tenantRefuses(k.Tenant, r.Method, r.URL.Path) {
			writeErr(w, 404, "not found")
			return
		}
		if !s.ownsSession(w, r, k) {
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), keyCtx, k)))
	})
}

func apiKey(r *http.Request) *store.APIKey {
	k, _ := r.Context().Value(keyCtx).(*store.APIKey)
	return k
}

type createReq struct {
	Workspace  string  `json:"workspace"`
	Task       string  `json:"task"`
	Mode       string  `json:"mode"`
	Permission string  `json:"permission"`
	Model      string  `json:"model"`
	BudgetUSD  float64 `json:"budget_usd"`
	NoVerify   bool    `json:"no_verify"`
	OffPeak    bool    `json:"off_peak"`
	// Invariants are guardrails for the whole run: no_write:<glob>,
	// only_write:<glob>, no_command:<command>, no_network.
	Invariants []string `json:"invariants"`
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req createReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	_, sess, code, err := s.launch(r.Context(), req, apiKey(r).ID)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, 201, sess)
}

// launch checks a session request, creates the session and starts its task.
// It returns the HTTP status to answer with when it fails.
func (s *Server) launch(ctx context.Context, req createReq, keyID string) (*run, store.Session, int, error) {
	fail := func(code int, format string, args ...any) (*run, store.Session, int, error) {
		return nil, store.Session{}, code, fmt.Errorf(format, args...)
	}
	if req.Workspace == "" {
		return fail(400, "workspace is required (absolute path to a project directory)")
	}
	if st, err := os.Stat(req.Workspace); err != nil || !st.IsDir() {
		return fail(400, "workspace does not exist or is not a directory")
	}
	tenant := s.deps.Store.KeyTenant(ctx, keyID)
	if tenant != "" {
		// a tenant works only in the directories given to it
		if s.checkWorkspaceIn(s.tenantRoots(tenant), req.Workspace) != nil {
			return fail(400, "workspace is outside the directories of tenant %s (tenants.%s.workspace_roots in config.yaml)", tenant, tenant)
		}
	} else if err := s.checkWorkspace(req.Workspace); err != nil {
		return fail(400, "%s", err.Error())
	}
	if why := s.keyOverBudget(ctx, keyID); why != "" {
		return fail(402, "%s; raise it with: kite keys budget <id> <usd>", why)
	}
	cfg := s.deps.Config
	if req.Permission == "" {
		req.Permission = cfg.Policy.Permission
	}
	if config.PermissionRank(req.Permission) < 0 {
		return fail(400, "permission must be one of %v", config.Permissions)
	}
	if config.PermissionRank(req.Permission) > config.PermissionRank(cfg.Server.MaxPermission) {
		return fail(403, "permission %q exceeds server.max_permission %q", req.Permission, cfg.Server.MaxPermission)
	}
	if req.Mode != "" && !validMode(req.Mode) {
		return fail(400, "mode must be one of %v", config.Modes)
	}
	if len(req.Invariants) > 16 {
		return fail(400, "at most 16 invariants")
	}
	for _, inv := range req.Invariants {
		if !agent.ValidInvariant(inv) {
			return fail(400, "invalid invariant %q: use no_write:<glob>, only_write:<glob>, no_command:<command> or no_network", inv)
		}
	}
	rn := &run{approvals: map[string]chan agent.Approval{}, pending: map[string]agent.ApprovalRequest{}}
	deps := s.deps
	deps.Approver = &apiApprover{run: rn}
	deps.Sink = s.sink
	deps.Automations = automations{s}
	if tenant != "" {
		deps.Automations = nil
	}
	a, err := agent.New(ctx, deps, req.Workspace, req.Permission, agent.Options{
		NoPlugins: tenant != "", NoSecrets: tenant != "",
		Mode: req.Mode, Pin: req.Model, BudgetUSD: req.BudgetUSD, NoVerify: req.NoVerify, OffPeak: req.OffPeak, Invariants: s.workspaceInvariants(ctx, req.Workspace, req.Invariants), APIKeyID: keyID,
	})
	if err != nil {
		return fail(400, "%s", err.Error())
	}
	rn.agent = a
	s.mu.Lock()
	s.runs[a.Session().ID] = rn
	s.mu.Unlock()
	snapshot := *a.Session() // the run goroutine mutates the live session
	if req.Task != "" {
		s.start(rn, req.Task)
	}
	return rn, snapshot, 0, nil
}

func validMode(m string) bool {
	for _, x := range config.Modes {
		if x == m {
			return true
		}
	}
	return false
}

func (s *Server) start(rn *run, task string) bool {
	// The server's lock is held until the turn is marked as running, so a
	// sleep or reset of the machine sees either no turn or this one.
	s.mu.Lock()
	rn.mu.Lock()
	if rn.busy || s.machineOps[rn.agent.Session().ID] > 0 {
		rn.mu.Unlock()
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	rn.busy, rn.cancel = true, cancel
	rn.turns++
	turn := rn.turns
	rn.mu.Unlock()
	go func() {
		defer func() {
			rn.mu.Lock()
			rn.busy, rn.cancel = false, nil
			rn.mu.Unlock()
			cancel()
			// Background commands outlive the turn so their result can be
			// used (a preview server), but not forever.
			time.AfterFunc(processIdle, func() {
				rn.mu.Lock()
				stale := rn.busy || rn.turns != turn
				rn.mu.Unlock()
				if !stale {
					rn.agent.StopProcesses()
				}
			})
		}()
		_, _ = rn.agent.Run(ctx, task)
	}()
	return true
}

func (s *Server) getRun(ctx context.Context, id string) (*run, error) {
	sess, err := s.deps.Store.GetSession(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rn, ok := s.runs[sess.ID]; ok {
		return rn, nil
	}
	rn := &run{approvals: map[string]chan agent.Approval{}, pending: map[string]agent.ApprovalRequest{}}
	deps := s.deps
	deps.Approver = &apiApprover{run: rn}
	deps.Sink = s.sink
	deps.Automations = automations{s}
	// a tenant's run gets none of the installation's apps, connections,
	// secrets, schedules or webhooks
	ofTenant := s.deps.Store.KeyTenant(ctx, sess.APIKeyID) != ""
	if ofTenant {
		deps.Automations = nil
	}
	a, err := agent.Resume(ctx, deps, sess.ID, agent.Options{NoPlugins: ofTenant, NoSecrets: ofTenant})
	if err != nil {
		return nil, err
	}
	rn.agent = a
	s.runs[sess.ID] = rn
	return rn, nil
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Content) == "" {
		writeErr(w, 400, `body must be {"content": "..."}`)
		return
	}
	rn, err := s.getRun(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	if !s.start(rn, req.Content) {
		writeErr(w, 409, "session is busy; wait for the current task or cancel it")
		return
	}
	writeJSON(w, 202, map[string]any{"accepted": true, "session_id": rn.agent.Session().ID})
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	s.mu.Lock()
	rn := s.runs[sess.ID]
	s.mu.Unlock()
	cancelled := false
	if rn != nil {
		rn.mu.Lock()
		if rn.cancel != nil {
			rn.cancel()
			cancelled = true
		}
		rn.mu.Unlock()
	}
	writeJSON(w, 200, map[string]any{"cancelled": cancelled})
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit > 500 {
		limit = 500
	}
	list, next, err := s.deps.Store.ListSessionsPage(r.Context(), limit, apiKey(r).ID, r.URL.Query().Get("before"))
	if errors.Is(err, store.ErrBadCursor) {
		writeErr(w, 400, "before must be the Next-Cursor of an earlier page")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if next != "" {
		// the body stays a plain list; the way to the next page is a header
		w.Header().Set("Next-Cursor", next)
	}
	if list == nil {
		list = []*store.Session{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	s.mu.Lock()
	rn := s.runs[sess.ID]
	s.mu.Unlock()
	busy := false
	if rn != nil {
		rn.mu.Lock()
		busy = rn.busy
		rn.mu.Unlock()
	}
	writeJSON(w, 200, map[string]any{"session": sess, "busy": busy})
}

// events streams Server-Sent Events, replaying stored events after ?after=<seq>.
// With ?format=json (or without an event-stream Accept header) it returns stored events as JSON.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if r.URL.Query().Get("format") == "json" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		evs, err := s.deps.Store.ListEvents(r.Context(), sess.ID, after, 5000)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if evs == nil {
			evs = []*store.Event{}
		}
		writeJSON(w, 200, evs)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, unsub := s.broker.subscribe(sess.ID)
	defer unsub()
	evs, err := s.deps.Store.ListEvents(r.Context(), sess.ID, after, 5000)
	if err != nil {
		return
	}
	last := after
	for _, e := range evs {
		writeSSE(w, e.Seq, e.Type, map[string]any{"seq": e.Seq, "type": e.Type, "time": e.Time, "data": e.Data})
		last = e.Seq
	}
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			if ev.Seq != 0 && ev.Seq <= last {
				continue
			}
			if ev.Seq != 0 {
				last = ev.Seq
			}
			writeSSE(w, ev.Seq, ev.Type, ev)
			flusher.Flush()
		}
	}
}

func writeSSE(w http.ResponseWriter, seq int64, typ string, v any) {
	data, _ := json.Marshal(v)
	if seq > 0 {
		fmt.Fprintf(w, "id: %d\n", seq)
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data)
}

func (s *Server) sessionCost(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	f := store.CostFilter{SessionID: sess.ID}
	total, _ := s.deps.Store.CostBy(r.Context(), "total", f)
	byModel, _ := s.deps.Store.CostBy(r.Context(), "model", f)
	out := map[string]any{"session_id": sess.ID, "by_model": nonNil(byModel)}
	if len(total) > 0 {
		out["total"] = total[0]
		out["cache_hit_rate"] = total[0].CacheHitRate()
		out["formatted"] = cost.Format(total[0].CostUSD)
	}
	writeJSON(w, 200, out)
}

func (s *Server) sessionDiff(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	evs, err := s.deps.Store.ListEvents(r.Context(), sess.ID, 0, 100000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var latest json.RawMessage
	for _, e := range evs {
		if e.Type == "changes" {
			latest = e.Data
		}
	}
	if latest == nil {
		latest = json.RawMessage(`{"files":[]}`)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(latest)
}

func (s *Server) sessionAudit(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	recs, err := s.deps.Store.ListAudit(r.Context(), sess.ID, 1000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, nonNil(recs))
}

// sessionTrajectory re-checks a session's invariants from its event log.
func (s *Server) sessionTrajectory(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	rep, err := agent.CheckSession(r.Context(), s.deps.Store, sess.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if rep.Violations == nil {
		rep.Violations = []agent.Violation{}
	}
	if rep.Invariants == nil {
		rep.Invariants = []string{}
	}
	writeJSON(w, 200, rep)
}

func (s *Server) globalAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	// who signed in is for the administrators of the whole server
	k := apiKey(r)
	recs, next, err := s.deps.Store.ListAuditPageWith(r.Context(), k.ID, (k.Role == "" || k.Role == store.RoleAdmin) && k.Tenant == "", limit, before)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if next > 0 {
		w.Header().Set("Next-Cursor", strconv.FormatInt(next, 10))
	}
	writeJSON(w, 200, nonNil(recs))
}

func (s *Server) globalCost(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 {
		days = 30
	}
	f := store.CostFilter{Since: time.Now().AddDate(0, 0, -days), VisibleTo: apiKey(r).ID}
	if r.URL.Query().Get("mine") == "1" {
		f.APIKeyID = apiKey(r).ID
	}
	out := map[string]any{"days": days}
	for _, g := range []string{"total", "model", "provider", "day", "session"} {
		rows, err := s.deps.Store.CostBy(r.Context(), g, f)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		out[g] = nonNil(rows)
	}
	now := time.Now()
	today, _ := s.deps.Store.SpentSince(r.Context(), time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()))
	b := s.deps.Config.Budget
	out["budget"] = map[string]any{"daily_usd": b.DailyUSD, "per_task_usd": b.PerTaskUSD, "downgrade_at": b.DowngradeAt, "spent_today": today}
	keys := s.keySpend(r, startOfToday(now))
	out["keys"] = keys
	if k := apiKey(r); k != nil && k.Tenant != "" {
		// a tenant sees its own spend and no installation budget
		spent := 0.0
		for _, row := range keys {
			v, _ := row["spent_today"].(float64)
			spent += v
		}
		out["budget"] = map[string]any{"spent_today": spent}
	}
	writeJSON(w, 200, out)
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config
	creds := vault.NewCredentials(cfg, s.deps.Vault)
	type row struct {
		Name      string       `json:"name"`
		Provider  string       `json:"provider"`
		ID        string       `json:"id"`
		Context   int          `json:"context_window"`
		Price     config.Price `json:"price"`
		Available bool         `json:"available"`
		Tiers     []string     `json:"tiers"`
	}
	var out []row
	for _, n := range cfg.ModelNames() {
		m := cfg.Models[n]
		var tiers []string
		for t, names := range cfg.Tiers {
			for _, x := range names {
				if x == n {
					tiers = append(tiers, t)
				}
			}
		}
		out = append(out, row{n, m.Provider, m.ID, m.ContextWindow, m.Price, creds.Has(m.Provider), tiers})
	}
	writeJSON(w, 200, map[string]any{"models": out, "tiers": cfg.Tiers, "default_mode": cfg.DefaultMode})
}

func (s *Server) plugins(w http.ResponseWriter, r *http.Request) {
	// one broken manifest is reported, not a reason to show no apps at all
	ms, bad, err := mcp.LoadUsableManifests(s.deps.KiteDir)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	problems := []string{}
	for _, e := range bad {
		problems = append(problems, e.Error())
	}
	type entry struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Setup       string   `json:"setup,omitempty"`
		Permissions []string `json:"permissions"`
		Secrets     []string `json:"secrets"`
	}
	info := []entry{}
	for _, n := range mcp.CatalogNames() {
		c := mcp.Catalog[n]
		info = append(info, entry{Name: n, Description: c.Description, Setup: c.Setup, Permissions: nonNil(c.Permissions), Secrets: nonNil(c.Secrets())})
	}
	writeJSON(w, 200, map[string]any{"installed": nonNil(ms), "catalog": mcp.CatalogNames(), "catalog_info": info, "local": s.localRequest(r), "errors": problems})
}

// A key made over the API is limited: it sees only itself and cannot make or
// revoke keys. Otherwise one leaked key could mint replacements that survive
// its own revocation.
func limitedKey(w http.ResponseWriter, r *http.Request) bool {
	if k := apiKey(r); k != nil && k.Limited {
		writeErr(w, 403, "this key was made over the API and cannot manage keys; use a key made with `kite keys create`")
		return true
	}
	return false
}

func (s *Server) keys(w http.ResponseWriter, r *http.Request) {
	ks, err := s.deps.Store.ListAPIKeys(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if cur := apiKey(r); cur != nil && cur.Limited {
		own := []store.APIKey{}
		for _, k := range ks {
			if k.ID == cur.ID {
				own = append(own, k)
			}
		}
		ks = own
	}
	writeJSON(w, 200, nonNil(ks))
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	if limitedKey(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
		Role string `json:"role"`
		// Tenant puts the key into a tenant of config.yaml; it cannot be changed later.
		Tenant string `json:"tenant"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeErr(w, 400, `body must be {"name": "..."}`)
		return
	}
	if !store.ValidRole(req.Role) {
		writeErr(w, 400, "role must be admin, operator or viewer")
		return
	}
	by := ""
	if cur := apiKey(r); cur != nil {
		by = cur.ID
	}
	if _, ok := s.deps.Config.Tenants[req.Tenant]; req.Tenant != "" && !ok {
		writeErr(w, 400, "no tenant "+req.Tenant+" in config.yaml (tenants:)")
		return
	}
	k, token, err := s.deps.Store.CreateAPIKeyIn(r.Context(), req.Tenant, strings.TrimSpace(req.Name), by, req.Role)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"key": k, "token": token})
}

// keyOverBudget is the reason a key may start no more runs today, or "".
func (s *Server) keyOverBudget(ctx context.Context, keyID string) string {
	if keyID == "" {
		return ""
	}
	limit, spent, err := s.deps.Store.KeyBudget(ctx, keyID, startOfToday(time.Now()))
	if err != nil || limit <= 0 || spent < limit {
		return ""
	}
	return fmt.Sprintf("the daily budget of this API key, %s, is reached (spent %s today)", cost.Format(limit), cost.Format(spent))
}

func startOfToday(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
}

// keySpend is what each key the caller may see has spent today, with its
// limit. A limited key sees only itself.
func (s *Server) keySpend(r *http.Request, since time.Time) []map[string]any {
	out := []map[string]any{}
	ks, err := s.deps.Store.ListAPIKeys(r.Context())
	if err != nil {
		return out
	}
	cur := apiKey(r)
	for _, k := range ks {
		if k.Revoked || (cur != nil && cur.Limited && cur.ID != k.ID) || (cur != nil && cur.Tenant != k.Tenant) {
			continue
		}
		_, spent, err := s.deps.Store.KeyBudget(r.Context(), k.ID, since)
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"id": k.ID, "name": k.Name, "spent_today": spent, "budget_usd_daily": k.BudgetUSDDaily})
	}
	return out
}

// keyBudget sets the daily limit of a key (0 removes it).
func (s *Server) keyBudget(w http.ResponseWriter, r *http.Request) {
	if limitedKey(w, r) {
		return
	}
	var req struct {
		BudgetUSDDaily *float64 `json:"budget_usd_daily"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || req.BudgetUSDDaily == nil || *req.BudgetUSDDaily < 0 {
		writeErr(w, 400, `body must be {"budget_usd_daily": <a number, 0 for no limit>}`)
		return
	}
	ok, err := s.deps.Store.SetAPIKeyBudget(r.Context(), r.PathValue("id"), *req.BudgetUSDDaily)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such key")
		return
	}
	writeJSON(w, 200, map[string]any{"budget_usd_daily": *req.BudgetUSDDaily})
}

func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request) {
	if limitedKey(w, r) {
		return
	}
	id := r.PathValue("id")
	if cur := apiKey(r); cur != nil && (cur.ID == id || cur.Prefix == id) {
		writeErr(w, 409, "refusing to revoke the key used for this request")
		return
	}
	ok, err := s.deps.Store.RevokeAPIKey(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such key")
		return
	}
	writeJSON(w, 200, map[string]any{"revoked": true})
}

func (s *Server) memoryList(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("workspace")
	if ws == "" {
		writeErr(w, 400, "workspace query parameter is required")
		return
	}
	if err := s.checkWorkspace(ws); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ms, err := s.deps.Store.ListMemories(r.Context(), ws, nil, 500)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, nonNil(ms))
}

func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	s.mu.Lock()
	rn := s.runs[sess.ID]
	s.mu.Unlock()
	out := []agent.ApprovalRequest{}
	if rn != nil {
		rn.mu.Lock()
		for _, p := range rn.pending {
			out = append(out, p)
		}
		rn.mu.Unlock()
	}
	writeJSON(w, 200, out)
}

func (s *Server) answerApproval(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Decision string `json:"decision"` // allow, always, deny
		Answer   string `json:"answer"`   // the reply to a question (ask_user)
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	ans := agent.Approval(req.Decision)
	if strings.TrimSpace(req.Answer) != "" {
		ans = agent.Answer(req.Answer)
	} else if ans != agent.ApproveOnce && ans != agent.ApproveAlways && ans != agent.ApproveDeny {
		writeErr(w, 400, `decision must be "allow", "always" or "deny", or send {"answer": "..."} to a question`)
		return
	}
	if code, err := s.answer(r.Context(), r.PathValue("id"), r.PathValue("aid"), ans); err != nil {
		if code == 0 {
			notFoundOr(w, err)
		} else {
			writeErr(w, code, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// answer hands a decision (or a reply to a question) to a waiting approval.
// A code of 0 means the session lookup itself failed.
func (s *Server) answer(ctx context.Context, sessionID, aid string, ans agent.Approval) (int, error) {
	sess, err := s.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	rn := s.runs[sess.ID]
	s.mu.Unlock()
	if rn == nil {
		return 404, errors.New("no pending approval")
	}
	rn.mu.Lock()
	ch, ok := rn.approvals[aid]
	if _, isAnswer := agent.AnswerText(ans); ok && isAnswer != (rn.pending[aid].Question != "") && ans != agent.ApproveDeny {
		rn.mu.Unlock()
		return 400, errors.New(`a question takes {"answer": "..."} or {"decision": "deny"}; an approval takes a decision`)
	}
	if ok {
		delete(rn.approvals, aid)
		delete(rn.pending, aid)
	}
	rn.mu.Unlock()
	if !ok {
		return 404, errors.New("no pending approval with that id")
	}
	ch <- ans
	return 200, nil
}

// apiApprover waits for an answer posted to /sessions/{id}/approvals/{aid}.
type apiApprover struct{ run *run }

func (a *apiApprover) Approve(ctx context.Context, req agent.ApprovalRequest) (agent.Approval, error) {
	ch := make(chan agent.Approval, 1)
	a.run.mu.Lock()
	a.run.approvals[req.ID] = ch
	a.run.pending[req.ID] = req
	a.run.mu.Unlock()
	defer func() {
		a.run.mu.Lock()
		delete(a.run.approvals, req.ID)
		delete(a.run.pending, req.ID)
		a.run.mu.Unlock()
	}()
	select {
	case ans := <-ch:
		return ans, nil
	case <-ctx.Done():
		return agent.ApproveDeny, ctx.Err()
	case <-time.After(15 * time.Minute):
		return agent.ApproveDeny, errors.New("approval timed out")
	}
}

// broker fans out live events to SSE subscribers.
type broker struct {
	mu   sync.Mutex
	subs map[string]map[chan agent.Event]bool
}

func newBroker() *broker { return &broker{subs: map[string]map[chan agent.Event]bool{}} }

func (b *broker) subscribe(id string) (chan agent.Event, func()) {
	ch := make(chan agent.Event, 512)
	b.mu.Lock()
	if b.subs[id] == nil {
		b.subs[id] = map[chan agent.Event]bool{}
	}
	b.subs[id][ch] = true
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs[id], ch)
		b.mu.Unlock()
	}
}

func (b *broker) publish(ev agent.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[ev.SessionID] {
		select {
		case ch <- ev:
		default: // slow client: drop (it can replay stored events with ?after=)
		}
	}
}

// limiter is a per-key token bucket.
type limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[string]*bucket
	pruned  time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(perMinute int) *limiter {
	if perMinute <= 0 {
		perMinute = 120
	}
	return &limiter{rate: float64(perMinute) / 60, burst: float64(perMinute), buckets: map[string]*bucket{}}
}

// has reports whether key still has a token, without taking one.
func (l *limiter) has(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		return true
	}
	return b.tokens+time.Since(b.last).Seconds()*l.rate >= 1
}

// clean reports whether key has not used any token: never seen, or full again.
func (l *limiter) clean(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	return b == nil || b.tokens+time.Since(b.last).Seconds()*l.rate >= l.burst
}

// forget drops the keys that start with prefix.
func (l *limiter) forget(prefix string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := range l.buckets {
		if strings.HasPrefix(k, prefix) {
			delete(l.buckets, k)
		}
	}
}

// refund gives back the token a request took before it was known to be
// good. Taking first and returning after is what keeps a burst of requests
// sent at once from all passing a check made before any of them is counted.
func (l *limiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.buckets[key]; b != nil && b.tokens < l.burst {
		b.tokens++
	}
}

// prune forgets the keys whose bucket is full again: they are the same as
// keys never seen. Called with the lock held.
func (l *limiter) prune(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.buckets) >= 4096 && now.Sub(l.pruned) > time.Minute {
		l.pruned = now
		l.prune(now)
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func notFoundOr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "session not found")
		return
	}
	writeErr(w, 400, err.Error())
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Shutdown cancels all running tasks and stops plugins.
func (s *Server) Shutdown() {
	defer func() {
		// what the collector has not been sent yet, with a few seconds to take it
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.tracer.Close(ctx)
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rn := range s.runs {
		rn.mu.Lock()
		if rn.cancel != nil {
			rn.cancel()
		}
		rn.mu.Unlock()
		rn.agent.Close()
	}
}
