package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/hooks"
	"github.com/devmoos/kite/internal/vault"
)

// ---------- webhooks ----------
//
// POST /hooks/{name} needs no API key: a service cannot send one. A delivery
// is accepted only with the hook's signature, once per delivery ID, within
// the signature's time window, and at most hookRunsPerHour times an hour.
// Listing hooks needs a key; adding and removing them is local only.

const hookRunsPerHour = 30

type hookLog struct {
	At      time.Time `json:"at"`
	Event   string    `json:"event,omitempty"`
	Result  string    `json:"result"` // "started", "ignored", "duplicate", "refused", "limited", "failed", "ping"
	Session string    `json:"session_id,omitempty"`
	Detail  string    `json:"detail,omitempty"`
}

type hookState struct {
	mu   sync.Mutex
	seen hooks.Seen
	runs map[string][]time.Time
	last map[string]hookLog
}

func (h *hookState) record(name string, l hookLog) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last = map[string]hookLog{}
	}
	h.last[name] = l
}

func (h *hookState) lastOf(name string) *hookLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	if l, ok := h.last[name]; ok {
		return &l
	}
	return nil
}

// allow takes one of the hook's runs for the hour.
func (h *hookState) allow(name string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = map[string][]time.Time{}
	}
	kept := h.runs[name][:0]
	for _, t := range h.runs[name] {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	if len(kept) >= hookRunsPerHour {
		h.runs[name] = kept
		return false
	}
	h.runs[name] = append(kept, now)
	return true
}

func (s *Server) hookStore(w http.ResponseWriter) *hooks.Store {
	if s.deps.Vault == nil {
		writeErr(w, 503, "this server has no secret vault")
		return nil
	}
	if !s.deps.Vault.Unlocked() {
		writeErr(w, 423, vault.ErrLocked.Error())
		return nil
	}
	return hooks.NewStore(s.deps.Vault)
}

type hookRow struct {
	hooks.Public
	Path string   `json:"path"`
	Last *hookLog `json:"last,omitempty"`
}

func (s *Server) listHooks(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"local": s.localRequest(r), "locked": false, "hooks": []hookRow{}, "kinds": hooks.Kinds}
	if s.deps.Vault == nil {
		writeJSON(w, 200, out)
		return
	}
	if !s.deps.Vault.Unlocked() {
		out["locked"] = true
		writeJSON(w, 200, out)
		return
	}
	list, err := hooks.NewStore(s.deps.Vault).List()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rows := make([]hookRow, 0, len(list))
	for _, h := range list {
		rows = append(rows, hookRow{Public: h.Public(), Path: "/hooks/" + h.Name, Last: s.hooks.lastOf(h.Name)})
	}
	out["hooks"] = rows
	writeJSON(w, 200, out)
}

type addHookReq struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Secret     string   `json:"secret"`
	Workspace  string   `json:"workspace"`
	Task       string   `json:"task"`
	Permission string   `json:"permission"`
	Mode       string   `json:"mode"`
	BudgetUSD  float64  `json:"budget_usd"`
	Events     []string `json:"events"`
}

func (s *Server) addHook(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "webhooks can only be changed from the machine Kite runs on")
		return
	}
	st := s.hookStore(w)
	if st == nil {
		return
	}
	var req addHookReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	h, generated, code, err := s.putHook(st, req)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	out := map[string]any{"hook": h.Public(), "path": "/hooks/" + h.Name}
	if generated {
		// shown once, like an API key: the service needs it to sign
		out["secret"] = h.Secret
	}
	writeJSON(w, 201, out)
}

// putHook checks a new hook and stores it. generated says that Kite made the
// secret; the status goes with the error.
func (s *Server) putHook(st *hooks.Store, req addHookReq) (h *hooks.Hook, generated bool, status int, err error) {
	h = &hooks.Hook{Name: strings.TrimSpace(req.Name), Kind: req.Kind, Secret: req.Secret, Workspace: req.Workspace,
		Task: req.Task, Permission: req.Permission, Mode: req.Mode, BudgetUSD: req.BudgetUSD, Events: req.Events, Created: time.Now().UTC()}
	if h.Kind == "" {
		h.Kind = hooks.Generic
	}
	if h.Permission == "" {
		h.Permission = "read-only"
	}
	generated = h.Secret == ""
	if generated {
		h.Secret = hooks.NewSecret()
	}
	if h.Workspace != "" {
		if abs, err := filepath.Abs(h.Workspace); err == nil {
			h.Workspace = abs
		}
		if fi, err := os.Stat(h.Workspace); err != nil || !fi.IsDir() {
			return nil, false, 400, errors.New("workspace does not exist or is not a directory")
		}
		if err := s.checkWorkspace(h.Workspace); err != nil {
			return nil, false, 400, err
		}
	}
	if h.Mode != "" && !validMode(h.Mode) {
		return nil, false, 400, errors.New("unknown mode " + h.Mode)
	}
	if _, exists, _ := st.Get(h.Name); exists {
		return nil, false, 409, errors.New("a hook with this name exists; remove it first")
	}
	if err := st.Put(h); err != nil {
		return nil, false, 400, err
	}
	return h, generated, 0, nil
}

// hookSecret shows a hook's signing secret again, on the machine Kite runs
// on only: a hook the agent proposed is stored without anyone having seen it.
func (s *Server) hookSecret(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "a webhook's secret is only shown on the machine Kite runs on")
		return
	}
	st := s.hookStore(w)
	if st == nil {
		return
	}
	h, ok, err := st.Get(r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such hook")
		return
	}
	writeJSON(w, 200, map[string]any{"name": h.Name, "secret": h.Secret})
}

func (s *Server) removeHook(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "webhooks can only be changed from the machine Kite runs on")
		return
	}
	st := s.hookStore(w)
	if st == nil {
		return
	}
	ok, err := st.Delete(r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such hook")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// deliver is the unauthenticated route a service calls.
func (s *Server) deliver(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ip := "ip:" + s.clientIP(r)
	if !s.failed.has(ip) {
		w.Header().Set("Retry-After", "30")
		writeErr(w, 429, "too many refused deliveries; wait and try again")
		return
	}
	// the same answer for a missing hook and a bad signature: a caller
	// without the secret learns nothing about which hooks exist
	refuse := func(detail string) {
		s.failed.allow(ip)
		if detail != "" {
			s.hooks.record(name, hookLog{At: time.Now().UTC(), Result: "refused", Detail: detail})
		}
		writeErr(w, 401, "signature missing or wrong")
	}
	if s.deps.Vault == nil || !s.deps.Vault.Unlocked() {
		writeErr(w, 503, "webhooks are unavailable while the vault is locked")
		return
	}
	h, ok, err := hooks.NewStore(s.deps.Vault).Get(name)
	if err != nil {
		writeErr(w, 500, "cannot read hooks")
		return
	}
	body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, hooks.MaxBody))
	if !ok {
		refuse("")
		return
	}
	if rerr != nil {
		writeErr(w, 413, "delivery is larger than 1 MB")
		return
	}
	now := time.Now()
	d, err := hooks.Verify(h, r.Header, body, now)
	if err != nil {
		if errors.Is(err, hooks.ErrStale) {
			refuse("signed timestamp outside the five-minute window")
			return
		}
		refuse("bad signature")
		return
	}
	logIt := func(l hookLog) {
		l.At, l.Event = now.UTC(), d.Event
		s.hooks.record(name, l)
	}
	switch {
	case d.Challenge != "":
		logIt(hookLog{Result: "ping", Detail: "Slack URL check"})
		writeJSON(w, 200, map[string]string{"challenge": d.Challenge})
		return
	case d.Ping:
		logIt(hookLog{Result: "ping"})
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if !h.Wants(d.Event) {
		logIt(hookLog{Result: "ignored", Detail: "event not in the hook's list"})
		writeJSON(w, 200, map[string]any{"ok": true, "ignored": true})
		return
	}
	// A delivery starts one run. Its id alone does not say that: some
	// services put the id in a header their signature does not cover, so the
	// same signed delivery sent again under a new id would pass. What was
	// signed is remembered as well: the body and the MAC Kite verified, not
	// the headers as sent, which a replay can respell (hex in capitals).
	// GitHub signs no timestamp, so this is kept in the database for a week
	// and survives a restart.
	sum := sha256.Sum256(body)
	signed := name + "/signed/" + hex.EncodeToString(sum[:]) + "/" + d.MAC
	if (d.ID != "" && !s.firstDelivery(r.Context(), name+"/"+d.ID, now)) || !s.firstDelivery(r.Context(), signed, now) {
		logIt(hookLog{Result: "duplicate"})
		writeJSON(w, 200, map[string]any{"ok": true, "duplicate": true})
		return
	}
	if !s.hooks.allow(name, now) {
		logIt(hookLog{Result: "limited", Detail: "more than 30 runs in the last hour"})
		w.Header().Set("Retry-After", "600")
		writeErr(w, 429, "this hook started too many runs in the last hour")
		return
	}
	budget := h.BudgetUSD
	if budget == 0 {
		budget = 1
	}
	rn, sess, code, err := s.launch(r.Context(), createReq{Workspace: h.Workspace, Permission: h.Permission, Mode: h.Mode, BudgetUSD: budget}, "")
	if err != nil {
		logIt(hookLog{Result: "failed", Detail: err.Error()})
		writeErr(w, code, err.Error())
		return
	}
	rn.agent.Note("hook", map[string]any{"name": name, "kind": h.Kind, "event": d.Event, "delivery": d.ID})
	s.start(rn, h.TaskFor(d, body))
	logIt(hookLog{Result: "started", Session: sess.ID})
	writeJSON(w, 202, map[string]any{"session_id": sess.ID})
}

// deliveryTTL is how long a delivery is remembered.
const deliveryTTL = 7 * 24 * time.Hour

// firstDelivery reports whether key was not seen within deliveryTTL and
// records it, in the database when there is one. A database that fails
// falls back to memory, which still stops a replay until a restart.
func (s *Server) firstDelivery(ctx context.Context, key string, now time.Time) bool {
	if s.deps.Store != nil {
		if first, err := s.deps.Store.FirstDelivery(ctx, key, now, deliveryTTL); err == nil {
			return first && s.hooks.seen.First(key, now)
		}
	}
	return s.hooks.seen.First(key, now)
}
