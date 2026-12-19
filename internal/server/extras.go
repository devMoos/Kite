package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/devmoos/kite/internal/skills"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/agents"
	"github.com/devmoos/kite/internal/auditexport"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/harness"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/update"
	"github.com/devmoos/kite/internal/vault"
	"github.com/devmoos/kite/internal/version"
)

// notifyKey is the broker channel every notification is published on.
const notifyKey = "*"

func (s *Server) extraRoutes(api func(string, http.HandlerFunc)) {
	api("GET /notifications", s.listNotifications)
	api("POST /notifications/read", s.readNotifications)
	api("GET /notifications/events", s.notificationEvents)
	api("GET /update", s.updateInfo)
	api("GET /stats", s.stats)
	api("GET /forecast", s.forecast)
	api("GET /guards", s.listGuards)
	api("POST /guards", s.addGuard)
	api("DELETE /guards", s.removeGuard)
	api("POST /sessions/{id}/trajectory", s.whatIf)
	api("POST /sessions/{id}/revert", s.revert)
	api("GET /sessions/{id}/receipt", s.receipt)
	api("GET /sessions/{id}/processes", s.listProcesses)
	api("POST /sessions/{id}/processes/{pid}/stop", s.stopProcess)
	api("POST /plugins", s.installPlugin)
	api("PATCH /plugins/{name}", s.togglePlugin)
	api("DELETE /plugins/{name}", s.removePlugin)
	api("POST /plugins/{name}/test", s.testPlugin)
	api("GET /connections", s.listConnections)
	api("GET /connections/providers/{name}", s.showProvider)
	api("POST /connections", s.addConnection)
	api("POST /connections/{name}/test", s.testConnection)
	api("DELETE /connections/{name}", s.removeConnection)
	api("GET /skills", s.listSkills)
	api("GET /proofs", s.listProofs)
	api("POST /proofs/decide", s.decideProof)
	api("GET /users", s.listUsers)
	api("POST /users/invite", s.inviteUser)
	api("DELETE /users/invites/{id}", s.withdrawInvite)
	api("POST /users/{id}/reset", s.resetUser)
	api("POST /users/{id}/unlock", s.unlockUser)
	api("POST /users/{id}/role", s.setUserRole)
	api("DELETE /users/{id}", s.removeUser)
	api("GET /agents", s.listAgents)
	api("GET /harness", s.harnessReport)
	api("POST /harness/init", s.harnessInit)
	api("GET /skills/{name}", s.showSkill)
	api("POST /skills", s.createSkill)
	api("GET /secrets", s.listSecrets)
	api("PUT /secrets/{name}", s.putSecret)
	api("DELETE /secrets/{name}", s.deleteSecret)
	api("POST /secrets/unlock", s.unlockSecrets)
	api("GET /schedules", s.listSchedules)
	api("POST /schedules", s.addScheduleHTTP)
	api("DELETE /schedules/{name}", s.removeScheduleHTTP)
	api("PATCH /schedules/{name}", s.toggleScheduleHTTP)
	api("POST /schedules/{name}/run", s.runScheduleHTTP)
	api("DELETE /sessions/{id}", s.deleteSession)
	api("GET /folders", s.listFolders)
	api("GET /folders/projects", s.findProjects)
	api("POST /folders/pick", s.pickFolder)
	api("POST /folders/new", s.newFolder)
	api("GET /setup", s.getSetup)
	api("PATCH /setup/settings", s.updateSettings)
	api("POST /setup/providers", s.addProvider)
	api("DELETE /setup/providers/{name}", s.removeProvider)
	api("POST /setup/discover", s.discoverModels)
	api("POST /setup/auto", s.autoSetup)
	api("GET /setup/local", s.getLocal)
	api("POST /setup/local", s.useLocal)
	api("POST /setup/providers/{name}/scan", s.scanProvider)
	api("GET /setup/providers/{name}/models", s.providerModels)
	api("POST /setup/providers/{name}/models", s.toggleProviderModel)
	api("PUT /setup/providers/{name}/key", s.setProviderKey)
	api("DELETE /setup/providers/{name}/key", s.removeProviderKey)
	api("POST /setup/providers/{name}/test", s.testProvider)
}

// sink is where every run's events go: to the live subscribers, and to the
// notification log when the event is one a person should hear about.
func (s *Server) sink(ev agent.Event) {
	s.broker.publish(ev)
	s.tracer.Observe(ev)
	switch ev.Type {
	case "approval_request", "done", "trajectory", "deferred":
		s.notifyEvent(ev)
	}
}

func (s *Server) notifyEvent(ev agent.Event) {
	s.mu.Lock()
	rn := s.runs[ev.SessionID] // only top-level runs: subagents report through their parent
	s.mu.Unlock()
	if rn == nil {
		return
	}
	d := ev.Data
	str := func(k string) string { v, _ := d[k].(string); return v }
	title := rn.agent.Session().Title
	if title == "" {
		title = ev.SessionID
	}
	n := &store.Notification{SessionID: ev.SessionID, Title: title}
	switch ev.Type {
	case "approval_request":
		n.Kind = "approval"
		n.Body = "Waiting for your approval: " + summaryOf(d["action"])
		if q := str("question"); q != "" {
			n.Body = "Kite asks: " + q
		} else if sec := str("secret"); sec != "" {
			n.Body = "Wants to use secret " + sec + " for " + str("target")
		}
	case "done":
		state := fmt.Sprint(d["state"])
		switch state {
		case "done":
			n.Kind = "done"
			n.Body = "Finished"
			if v, _ := d["verified"].(bool); v {
				n.Body = "Finished and verified"
			}
		case "unverified":
			n.Kind = "unverified"
			n.Body = "Finished, not verified"
		case "cancelled":
			return
		default:
			n.Kind = "failed"
			n.Body = "Failed"
			if e := str("error"); e != "" {
				n.Body = "Failed: " + truncate(e, 160)
			}
		}
	case "trajectory":
		if ok, _ := d["ok"].(bool); ok {
			return
		}
		n.Kind = "violation"
		n.Body = "A run invariant was broken"
	case "deferred":
		n.Kind = "deferred"
		n.Body = "Waiting for the off-peak price window (" + str("model") + ")"
	}
	s.pushNotification(n)
}

func summaryOf(action any) string {
	b, _ := json.Marshal(action)
	var a struct {
		Summary string `json:"summary"`
		Tool    string `json:"tool"`
	}
	_ = json.Unmarshal(b, &a)
	if a.Summary != "" {
		return truncate(a.Summary, 140)
	}
	return a.Tool
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (s *Server) pushNotification(n *store.Notification) {
	added, err := s.deps.Store.AddNotification(context.Background(), n)
	if err != nil || !added {
		return
	}
	b, _ := json.Marshal(n)
	var data map[string]any
	_ = json.Unmarshal(b, &data)
	s.broker.publish(agent.Event{SessionID: notifyKey, Type: "notification", Time: n.CreatedAt, Data: data})
}

func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, unread, err := s.deps.Store.ListNotifications(r.Context(), limit, apiKey(r).ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "unread": unread})
}

func (s *Server) readNotifications(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"` // empty: all
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
	if err := s.deps.Store.MarkNotificationsRead(r.Context(), req.IDs, apiKey(r).ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// notificationEvents streams new notifications (SSE).
func (s *Server) notificationEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, unsub := s.broker.subscribe(notifyKey)
	defer unsub()
	fmt.Fprint(w, ": ready\n\n")
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case ev := <-ch:
			writeSSE(w, 0, ev.Type, ev.Data)
		}
		flusher.Flush()
	}
}

// checkUpdate looks for a newer release and notifies once per version.
func (s *Server) checkUpdate(ctx context.Context, maxAge time.Duration) update.Info {
	if !s.deps.Config.Updates.Enabled() || s.deps.KiteDir == "" {
		return update.Info{Current: version.Version, Error: "the release check is turned off (updates.check: false)"}
	}
	info := update.Check(ctx, s.deps.KiteDir, version.Version, maxAge)
	if info.Available {
		s.pushNotification(&store.Notification{ID: "upd_" + info.Latest, Kind: "update", Title: "Kite " + info.Latest + " is available",
			Body: "You have " + info.Current + ". " + truncate(info.Notes, 200), URL: info.URL})
	}
	return info
}

// StartBackground starts the scheduler and the daily release check. It
// returns at once.
func (s *Server) StartBackground(ctx context.Context) {
	go s.runScheduler(ctx)
	if s.deps.Config.Sandbox.Isolation == sandbox.IsolationContainer {
		// a machine nobody uses is stopped; it wakes with the next command
		go func() {
			sandbox.AdoptBoxes()
			t := time.NewTicker(5 * time.Minute)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					sandbox.StopIdleBoxes(machineIdle)
				}
			}
		}()
	}
	if s.deps.Config.Audit.ExportTo != "" {
		go s.runAuditExport(ctx)
	}
	if !s.deps.Config.Updates.Enabled() {
		return
	}
	go func() {
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			s.checkUpdate(ctx, 24*time.Hour)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (s *Server) updateInfo(w http.ResponseWriter, r *http.Request) {
	maxAge := 24 * time.Hour
	if r.URL.Query().Get("refresh") == "1" {
		maxAge = time.Minute
	}
	writeJSON(w, 200, s.checkUpdate(r.Context(), maxAge))
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	st, err := s.deps.Store.StatsVisible(r.Context(), days, apiKey(r).ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"stats": st, "merged_requests": agent.MergedRequests()})
}

func (s *Server) forecast(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mode := q.Get("mode")
	if mode == "" {
		mode = s.deps.Config.DefaultMode
	}
	f, err := s.deps.Store.Forecast(r.Context(), q.Get("workspace"), mode)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := map[string]any{"forecast": f}
	var models []string
	for _, ms := range s.deps.Config.Tiers {
		models = append(models, ms...)
	}
	if wait, model, ok := agent.OffPeakWait(s.deps.Config, models, time.Now()); ok {
		out["off_peak"] = map[string]any{"model": model, "wait_s": int(wait.Seconds()), "open": wait == 0}
	}
	writeJSON(w, 200, out)
}

func (s *Server) listGuards(w http.ResponseWriter, r *http.Request) {
	if ws := r.URL.Query().Get("workspace"); ws != "" {
		if err := s.checkWorkspace(ws); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	gs, err := s.deps.Store.ListGuards(r.Context(), r.URL.Query().Get("workspace"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"guards": gs})
}

type guardReq struct {
	Workspace string `json:"workspace"`
	Invariant string `json:"invariant"`
	Source    string `json:"source"`
}

func (s *Server) addGuard(w http.ResponseWriter, r *http.Request) {
	var req guardReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	req.Invariant = strings.TrimSpace(req.Invariant)
	if req.Workspace == "" || !agent.ValidInvariant(req.Invariant) {
		writeErr(w, 400, "workspace and a valid invariant are required: no_write:<glob>, only_write:<glob>, no_command:<command> or no_network")
		return
	}
	if err := s.checkWorkspace(req.Workspace); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if gs, _ := s.deps.Store.ListGuards(r.Context(), req.Workspace); len(gs) >= 32 {
		writeErr(w, 400, "at most 32 guards per project")
		return
	}
	if err := s.deps.Store.AddGuard(r.Context(), req.Workspace, req.Invariant, truncate(req.Source, 200)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.listGuardsFor(w, r, req.Workspace)
}

func (s *Server) removeGuard(w http.ResponseWriter, r *http.Request) {
	// a guard protects every later run in the project; a limited key may
	// add one but not take one away
	if limitedKey(w, r) {
		return
	}
	q := r.URL.Query()
	if err := s.checkWorkspace(q.Get("workspace")); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := s.deps.Store.RemoveGuard(r.Context(), q.Get("workspace"), q.Get("invariant")); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.listGuardsFor(w, r, q.Get("workspace"))
}

func (s *Server) listGuardsFor(w http.ResponseWriter, r *http.Request, ws string) {
	gs, err := s.deps.Store.ListGuards(r.Context(), ws)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"guards": gs})
}

// workspaceInvariants merges the guards remembered for a workspace into the
// invariants given with a run.
func (s *Server) workspaceInvariants(ctx context.Context, ws string, given []string) []string {
	gs, _ := s.deps.Store.ListGuards(ctx, ws)
	seen := map[string]bool{}
	var out []string
	for _, v := range given {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, g := range gs {
		if !seen[g.Invariant] {
			seen[g.Invariant] = true
			out = append(out, g.Invariant)
		}
	}
	return out
}

// whatIf replays a stored run with extra invariants and reports which of the
// actions that ran would have been blocked by them.
func (s *Server) whatIf(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	var req struct {
		Invariants []string `json:"invariants"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil || len(req.Invariants) == 0 || len(req.Invariants) > 16 {
		writeErr(w, 400, "send 1 to 16 invariants")
		return
	}
	for i, inv := range req.Invariants {
		req.Invariants[i] = strings.TrimSpace(inv)
		if !agent.ValidInvariant(req.Invariants[i]) {
			writeErr(w, 400, fmt.Sprintf("invalid invariant %q: use no_write:<glob>, only_write:<glob>, no_command:<command> or no_network", inv))
			return
		}
	}
	base, err := agent.CheckSession(r.Context(), s.deps.Store, sess.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rep, err := agent.CheckSessionWith(r.Context(), s.deps.Store, sess.ID, req.Invariants)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	had := map[agent.Violation]bool{}
	for _, v := range base.Violations {
		had[v] = true
	}
	blocked := []agent.Violation{}
	for _, v := range rep.Violations {
		if !had[v] {
			blocked = append(blocked, v)
		}
	}
	writeJSON(w, 200, map[string]any{"invariants": req.Invariants, "would_block": blocked, "facts": rep.Facts, "rules": rep.Rules})
}

// revert restores the files a run changed. The originals are held by the
// process that ran it, so this works until the server restarts.
func (s *Server) revert(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	s.mu.Lock()
	rn := s.runs[sess.ID]
	s.mu.Unlock()
	if rn == nil {
		writeErr(w, 409, "the originals are no longer held: the server was restarted since this run. Use your version control to undo.")
		return
	}
	rn.mu.Lock()
	busy := rn.busy
	rn.mu.Unlock()
	if busy {
		writeErr(w, 409, "the run is still working: stop it first")
		return
	}
	n, err := rn.agent.UndoChanges()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"reverted": n})
}

func (s *Server) receipt(w http.ResponseWriter, r *http.Request) {
	rec, err := agent.MakeReceipt(r.Context(), s.deps.Store, r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	if key, err := agent.ReceiptKeyIn(s.deps.Vault, s.deps.KiteDir); err == nil {
		rec.Sign(key)
	}
	writeJSON(w, 200, rec)
}

// ---------- secrets ----------
//
// Secret values never leave this machine through the API: there is no route
// that returns one. Adding, replacing and deleting is only accepted from the
// machine itself (a loopback connection that did not come through a proxy).

type secretRow struct {
	Name     string           `json:"name"`
	Kind     string           `json:"kind"` // "secret" or "provider"
	UsedBy   []string         `json:"used_by"`
	Uses     int              `json:"uses"`
	LastUsed *store.SecretUse `json:"last_used,omitempty"`
}

type wantedSecret struct {
	Name string   `json:"name"`
	By   []string `json:"by"`
}

// localRequest reports whether a request comes from this machine itself: a
// loopback peer with no forwarding header. A peer named in
// server.trusted_proxies is never local, whatever its headers say: a proxy on
// this host that strips or omits X-Forwarded-For would otherwise make every
// remote request look local.
func (s *Server) localRequest(r *http.Request) bool {
	if s.trustedProxy(peerIP(r)) {
		return false
	}
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-Ip") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) localOnly(w http.ResponseWriter, r *http.Request) bool {
	if s.deps.Vault == nil {
		writeErr(w, 503, "this server has no secret vault")
		return false
	}
	if !s.localRequest(r) {
		writeErr(w, 403, "secrets can only be changed from the machine Kite runs on")
		return false
	}
	return true
}

func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) {
	v := s.deps.Vault
	if v == nil {
		writeErr(w, 503, "this server has no secret vault")
		return
	}
	out := map[string]any{"protected": v.Locked(), "locked": !v.Unlocked(), "local": s.localRequest(r),
		"secrets": []secretRow{}, "wanted": []wantedSecret{}}
	users := map[string][]string{}
	if ms, _, err := mcp.LoadUsableManifests(s.deps.KiteDir); err == nil {
		for _, m := range ms {
			for _, n := range m.Secrets() {
				users[n] = append(users[n], m.Name)
			}
		}
	}
	have := map[string]bool{}
	if v.Unlocked() {
		names, err := v.Names()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		usage, _ := s.deps.Store.SecretUsageByName(r.Context())
		rows := make([]secretRow, 0, len(names))
		for _, n := range names {
			have[n] = true
			row := secretRow{Name: n, Kind: "secret", UsedBy: nonNil(users[n])}
			if strings.HasPrefix(n, "provider.") {
				row.Kind = "provider"
			}
			if u, ok := usage[n]; ok {
				row.Uses = u.Uses
				last := u.Last
				row.LastUsed = &last
			}
			rows = append(rows, row)
		}
		out["secrets"] = rows
		wanted := []wantedSecret{}
		for n, by := range users {
			if !have[n] {
				wanted = append(wanted, wantedSecret{Name: n, By: by})
			}
		}
		sort.Slice(wanted, func(i, j int) bool { return wanted[i].Name < wanted[j].Name })
		out["wanted"] = wanted
	}
	writeJSON(w, 200, out)
}

func (s *Server) putSecret(w http.ResponseWriter, r *http.Request) {
	if !s.localOnly(w, r) {
		return
	}
	var req struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || strings.TrimSpace(req.Value) == "" {
		writeErr(w, 400, `body must be {"value": "..."}`)
		return
	}
	name := r.PathValue("name")
	if !vault.ValidName(name) {
		writeErr(w, 400, "secret names use letters, digits, dot, dash and underscore")
		return
	}
	if err := s.deps.Vault.Set(name, strings.TrimSpace(req.Value)); err != nil {
		s.vaultErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "name": name})
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	if !s.localOnly(w, r) {
		return
	}
	ok, err := s.deps.Vault.Delete(r.PathValue("name"))
	if err != nil {
		s.vaultErr(w, err)
		return
	}
	if !ok {
		writeErr(w, 404, "no secret with that name")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) unlockSecrets(w http.ResponseWriter, r *http.Request) {
	if !s.localOnly(w, r) {
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if err := s.deps.Vault.Unlock(req.Passphrase); err != nil {
		s.vaultErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "locked": false})
}

func (s *Server) vaultErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, vault.ErrLocked):
		writeErr(w, 423, "the vault is locked; unlock it with the passphrase first")
	case errors.Is(err, vault.ErrPassphrase):
		writeErr(w, 403, "wrong passphrase")
	default:
		writeErr(w, 400, err.Error())
	}
}

// ---------- apps (plugins) ----------
//
// Installing or enabling an app means Kite will run its command, so these
// routes are accepted only from the machine itself, like the secret routes.

func (s *Server) pluginLocal(w http.ResponseWriter, r *http.Request) bool {
	if !s.localRequest(r) {
		writeErr(w, 403, "apps can only be changed from the machine Kite runs on")
		return false
	}
	return true
}

func (s *Server) findPlugin(name string) (*mcp.Manifest, error) {
	ms, _, err := mcp.LoadUsableManifests(s.deps.KiteDir)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.Name == name {
			return m, nil
		}
	}
	return nil, nil
}

func (s *Server) installPlugin(w http.ResponseWriter, r *http.Request) {
	if !s.pluginLocal(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	m, ok := mcp.Catalog[req.Name]
	if !ok {
		writeErr(w, 404, "not in the catalog; custom apps are added with `kite plugin add <name> --command ...`")
		return
	}
	m.Enabled = true
	if err := mcp.SaveManifest(s.deps.KiteDir, &m); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) togglePlugin(w http.ResponseWriter, r *http.Request) {
	if !s.pluginLocal(w, r) {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Enabled == nil {
		writeErr(w, 400, `body must be {"enabled": true|false}`)
		return
	}
	m, err := s.findPlugin(r.PathValue("name"))
	if err != nil || m == nil {
		writeErr(w, 404, "no app with that name")
		return
	}
	m.Enabled = *req.Enabled
	if err := mcp.SaveManifest(s.deps.KiteDir, m); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) removePlugin(w http.ResponseWriter, r *http.Request) {
	if !s.pluginLocal(w, r) {
		return
	}
	if err := mcp.RemoveManifest(s.deps.KiteDir, r.PathValue("name")); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// testPlugin starts one app, lists its tools and stops it again.
func (s *Server) testPlugin(w http.ResponseWriter, r *http.Request) {
	if !s.pluginLocal(w, r) {
		return
	}
	m, err := s.findPlugin(r.PathValue("name"))
	if err != nil || m == nil {
		writeErr(w, 404, "no app with that name")
		return
	}
	dir, err := os.MkdirTemp("", "kite-app-test-")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	one := *m
	one.Enabled = true
	timeout := time.Duration(s.deps.Config.Plugins.StartTimeoutSec) * time.Second
	iso := &mcp.Isolation{Mode: s.deps.Config.PluginIsolation(), Hidden: []string{s.deps.KiteDir}, Writable: s.deps.Config.Sandbox.Writable, AllowUnisolated: s.deps.Config.Plugins.AllowUnisolated}
	mgr := mcp.StartBackgroundIn(iso, []*mcp.Manifest{&one}, ws, func(name string) (string, bool) {
		if s.deps.Vault == nil {
			return "", false
		}
		v, ok, err := s.deps.Vault.Get(name)
		return v, ok && err == nil
	}, timeout, nil)
	defer mgr.Close()
	mgr.WaitReady(mcp.DefaultStartTimeout + timeout + time.Second)
	st := mgr.Statuses()[0]
	names := []string{}
	for _, t := range mgr.Tools() {
		names = append(names, t.Name())
	}
	sort.Strings(names)
	writeJSON(w, 200, map[string]any{"name": st.Name, "ok": st.State == "ready", "status": st.State, "error": st.Error, "ms": st.Ms, "tools": names})
}

// ---------- background processes and apps of a session ----------

func (s *Server) liveRun(id string) *run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[id]
}

// listProcesses returns the session's background processes and app states.
func (s *Server) listProcesses(w http.ResponseWriter, r *http.Request) {
	rn := s.liveRun(r.PathValue("id"))
	if rn == nil {
		writeJSON(w, 200, map[string]any{"processes": []any{}, "apps": []any{}})
		return
	}
	writeJSON(w, 200, map[string]any{"processes": nonNil(rn.agent.Processes()), "apps": nonNil(rn.agent.Plugins())})
}

func (s *Server) stopProcess(w http.ResponseWriter, r *http.Request) {
	rn := s.liveRun(r.PathValue("id"))
	if rn == nil || !rn.agent.StopProcess(r.PathValue("pid")) {
		writeErr(w, 404, "no such process")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "processes": nonNil(rn.agent.Processes())})
}

// ---------- skills ----------

// skillWorkspace returns the workspace query parameter if it is a usable
// absolute directory, or "" (then only the user's own skills are listed).
// mayUseWorkspace is the check every route that takes a workspace makes: a
// key of a tenant reaches only the folders given to that tenant, any other
// key the folders of the server.
func (s *Server) mayUseWorkspace(r *http.Request, ws string) bool {
	if ws == "" {
		return false
	}
	if k := apiKey(r); k != nil {
		if tenant := s.deps.Store.KeyTenant(r.Context(), k.ID); tenant != "" {
			return s.checkWorkspaceIn(s.tenantRoots(tenant), ws) == nil
		}
	}
	return s.checkWorkspace(ws) == nil
}

func (s *Server) skillWorkspace(r *http.Request) string {
	ws := r.URL.Query().Get("workspace")
	if !s.mayUseWorkspace(r, ws) {
		return ""
	}
	if info, err := os.Stat(ws); err != nil || !info.IsDir() {
		return ""
	}
	return ws
}

// harnessReport says which layers of the agent harness are in place in a
// project: its rules, checks, skills, evals and the rest, each with the next
// step when something is missing.
func (s *Server) harnessReport(w http.ResponseWriter, r *http.Request) {
	ws := s.skillWorkspace(r)
	if ws == "" {
		writeErr(w, 400, "workspace is required and must be a folder Kite may work in")
		return
	}
	in := harness.Input{Workspace: ws, KiteDir: s.deps.KiteDir, Config: s.deps.Config, Memories: -1, Tasks: -1}
	if s.deps.Vault != nil {
		if conns, err := connect.NewStore(s.deps.Vault).List(); err == nil {
			for _, c := range conns {
				in.Connections = append(in.Connections, c.Name)
			}
		}
	}
	if mems, err := s.deps.Store.ListMemories(r.Context(), ws, nil, 1000); err == nil {
		in.Memories = len(mems)
	}
	writeJSON(w, 200, harness.Check(in))
}

// harnessInit writes the files a project needs for the superagent: its
// rules, its checks, a progress and a memory file, a task template and a
// starting eval suite. A file that is there is never changed. It writes into
// the project, so only the machine Kite runs on may ask for it.
func (s *Server) harnessInit(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "a project can only be set up from the machine Kite runs on")
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON body")
		return
	}
	if !s.mayUseWorkspace(r, req.Workspace) {
		writeErr(w, 400, "workspace is required and must be a folder Kite may work in")
		return
	}
	// Setup opens the workspace as a root and writes only inside it; a
	// workspace that is not a folder fails there
	files, err := harness.Setup(req.Workspace)
	switch {
	case errors.Is(err, harness.ErrNotFolder):
		writeErr(w, 400, "workspace is not a folder")
		return
	case errors.Is(err, config.ErrOutsideWorkspace):
		writeErr(w, 400, "a file of the project is a link that points outside the workspace; Kite does not write through it")
		return
	case err != nil:
		writeErr(w, 500, "the project could not be set up: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"files": files})
}

// listAgents is the agents that ship with Kite: a task that starts with
// @name runs under that agent's brief.
func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"agents": agents.List()})
}

func (s *Server) listSkills(w http.ResponseWriter, r *http.Request) {
	ws := s.skillWorkspace(r)
	all := skills.Load(ws, s.deps.KiteDir)
	if all == nil {
		all = []skills.Skill{}
	}
	out := map[string]any{"skills": all, "user_dir": skills.UserDir(s.deps.KiteDir), "local": s.localRequest(r)}
	if ws != "" {
		out["project_dir"] = skills.ProjectDir(ws)
	}
	writeJSON(w, 200, out)
}

func (s *Server) showSkill(w http.ResponseWriter, r *http.Request) {
	for _, sk := range skills.Load(s.skillWorkspace(r), s.deps.KiteDir) {
		if sk.Name == r.PathValue("name") {
			body, err := skills.Body(sk)
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"skill": sk, "body": body})
			return
		}
	}
	writeErr(w, 404, "no such skill")
}

// createSkill writes a starter SKILL.md. Local only: it creates files on
// this machine.
func (s *Server) createSkill(w http.ResponseWriter, r *http.Request) {
	if !s.localRequest(r) {
		writeErr(w, 403, "skills can only be created from the machine Kite runs on")
		return
	}
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Workspace   string `json:"workspace"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON body")
		return
	}
	dir := skills.UserDir(s.deps.KiteDir)
	if req.Workspace != "" {
		if !filepath.IsAbs(req.Workspace) {
			writeErr(w, 400, "workspace must be an absolute path")
			return
		}
		if err := s.checkWorkspace(req.Workspace); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if info, err := os.Stat(req.Workspace); err != nil || !info.IsDir() {
			writeErr(w, 400, "workspace does not exist or is not a directory")
			return
		}
		dir = skills.ProjectDir(req.Workspace)
	}
	path, err := skills.Create(dir, req.Name, req.Description)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"path": path})
}

// runAuditExport sends the audit chain and a signed head to
// audit.export_to whenever the newest copy is older than the configured
// interval. A failure is recorded for `kite doctor` and tried again at the
// next tick.
func (s *Server) runAuditExport(ctx context.Context) {
	t := time.NewTicker(15 * time.Minute)
	defer t.Stop()
	for {
		cfg := s.deps.Config.Audit
		if auditexport.Due(s.deps.KiteDir, cfg.ExportEvery()) {
			headers, err := auditexport.Headers(cfg.ExportHeaders, func(name string) (string, bool) {
				if s.deps.Vault == nil {
					return "", false
				}
				v, ok, err := s.deps.Vault.Get(name)
				return v, ok && err == nil
			})
			if err != nil {
				auditexport.Failed(s.deps.KiteDir, err)
			} else {
				_, _, _ = auditexport.Send(ctx, s.deps.Store, s.deps.Vault, s.deps.KiteDir, cfg.ExportTo, headers)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
