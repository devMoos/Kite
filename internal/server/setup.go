package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// deleteSession removes a finished session and its history. Spending and
// the audit log stay. A running session must be stopped first.
func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.refusesForeign(w, r, id, "delete") {
		return
	}
	if s.Busy(id) {
		writeErr(w, 409, "the task is running: stop it first")
		return
	}
	if err := s.deps.Store.DeleteSession(r.Context(), id); err != nil {
		notFoundOr(w, err)
		return
	}
	s.mu.Lock()
	delete(s.runs, id)
	s.mu.Unlock()
	if s.deps.Config.Sandbox.Isolation == sandbox.IsolationContainer {
		go sandbox.RemoveBox(sandbox.BoxName(id)) // the session's machine goes with it
	}
	writeJSON(w, 200, map[string]any{"deleted": true})
}

// machineIdle is how long a session's machine may sit unused before the
// server stops it.
const machineIdle = 30 * time.Minute

// sessionMachine says where the commands of a session run: in a machine of
// its own (and whether that is running) or on the server itself.
func (s *Server) sessionMachine(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	cfg := s.deps.Config.Sandbox
	if cfg.Isolation != sandbox.IsolationContainer {
		writeJSON(w, 200, map[string]any{"own": false, "isolation": cfg.Isolation})
		return
	}
	name := sandbox.BoxName(sess.ID)
	state, idle := sandbox.BoxState(name)
	image := cfg.Image
	if image == "" {
		image = sandbox.DefaultBoxImage
	}
	out := map[string]any{"own": true, "isolation": cfg.Isolation, "name": name, "state": state, "image": image,
		"memory": cfg.Memory, "cpus": cfg.CPUs}
	if state == "running" {
		left := machineIdle - idle
		if left < 0 {
			left = 0
		}
		out["sleeps_in_seconds"] = int(left.Seconds())
		out["memory_used_bytes"] = sandbox.BoxMemory(name)
	}
	writeJSON(w, 200, out)
}

// machineAction puts a session's machine to sleep, wakes it, or resets it
// (removes it, so the next command starts in a fresh one). The workspace is
// not part of the machine and is never touched. Sleep and reset end what
// runs in the machine, so a session with a task running refuses them.
func (s *Server) machineAction(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, err)
		return
	}
	if s.deps.Config.Sandbox.Isolation != sandbox.IsolationContainer {
		writeErr(w, 409, "sessions have no machine of their own on this server")
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeErr(w, 400, "send {\"action\": \"sleep\" | \"wake\" | \"reset\"}")
		return
	}
	if (req.Action == "sleep" || req.Action == "reset") && s.refusesForeign(w, r, sess.ID, req.Action) {
		return
	}
	name := sandbox.BoxName(sess.ID)
	state, _ := sandbox.BoxState(name)
	if req.Action == "sleep" || req.Action == "reset" {
		release, ok := s.holdMachine(sess.ID)
		if !ok {
			writeErr(w, 409, "a task is running in this machine; cancel it first")
			return
		}
		defer release()
	}
	switch req.Action {
	case "sleep":
		if state == "running" {
			err = sandbox.StopBox(name)
		}
	case "wake":
		switch state {
		case "none":
			writeErr(w, 409, "this session has no machine yet; it gets one with its first command")
			return
		case "asleep":
			err = sandbox.StartBox(name)
		}
	case "reset":
		sandbox.RemoveBox(name)
	default:
		writeErr(w, 400, "action must be sleep, wake or reset")
		return
	}
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	by := "user"
	if k := apiKey(r); k.Name != "" {
		by = k.Name
	}
	// the machine has changed already; an entry that could not be written
	// is at least said, so the gap in the log is not silent
	if _, err := s.deps.Store.Audit(r.Context(), store.AuditRecord{SessionID: sess.ID, Tool: "machine", Kind: "session",
		Summary: req.Action + " " + name, Decision: "allow", Reason: "asked in the dashboard or over the API", DecidedBy: by}); err != nil {
		log.Printf("audit: %s of machine %s by %s was not recorded: %v", req.Action, name, by, err)
	}
	state, _ = sandbox.BoxState(name)
	writeJSON(w, 200, map[string]any{"ok": true, "state": state})
}

// holdMachine keeps turns from starting in a session until release is
// called, and reports false when one is running already. The check and the
// hold are one step under the server's lock, the same lock start takes, so
// no turn can begin between the check and the sleep or reset that follows.
// The locks are not held while the machine is stopped: that can take seconds.
func (s *Server) holdMachine(sessionID string) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rn := s.runs[sessionID]; rn != nil {
		rn.mu.Lock()
		busy := rn.busy
		rn.mu.Unlock()
		if busy {
			return nil, false
		}
	}
	if s.machineOps == nil {
		s.machineOps = map[string]int{}
	}
	s.machineOps[sessionID]++
	return func() {
		s.mu.Lock()
		if s.machineOps[sessionID]--; s.machineOps[sessionID] <= 0 {
			delete(s.machineOps, sessionID)
		}
		s.mu.Unlock()
	}, true
}

// listMachines lists every session's machine, for an administrator of the
// server (tenants never reach this route).
func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	if k := apiKey(r); k.Role != "" && k.Role != store.RoleAdmin {
		writeErr(w, 403, "the list of machines is for an admin key")
		return
	}
	if s.deps.Config.Sandbox.Isolation != sandbox.IsolationContainer {
		writeJSON(w, 200, map[string]any{"own": false, "machines": []any{}})
		return
	}
	list := []map[string]any{}
	for _, b := range sandbox.Boxes() {
		id := strings.TrimPrefix(b.Name, "kite-")
		sess, err := s.deps.Store.GetSession(r.Context(), id)
		if err != nil || sandbox.BoxName(sess.ID) != b.Name {
			continue // a machine without its session
		}
		m := map[string]any{"name": b.Name, "session_id": sess.ID, "title": sess.Title, "workspace": sess.Workspace, "state": "asleep"}
		if b.Running {
			m["state"] = "running"
			m["memory_used_bytes"] = sandbox.BoxMemory(b.Name)
		}
		list = append(list, m)
	}
	writeJSON(w, 200, map[string]any{"own": true, "machines": list, "memory": s.deps.Config.Sandbox.Memory})
}

// ---------- setup: model providers and agent settings ----------
//
// The dashboard's Settings page. Reading needs an API key; every change is
// local only, as `kite auth set` and `kite config set` are. Keys go to the
// encrypted vault and are never returned.

// cfgMu serializes changes to the configuration and its file.
var cfgMu sync.Mutex

type modelProviderRow struct {
	Name    string   `json:"name"`
	BaseURL string   `json:"base_url"`
	Local   bool     `json:"local"`
	Ready   bool     `json:"ready"`
	Source  string   `json:"source,omitempty"` // vault, env:NAME or local
	Models  []string `json:"models"`
}

type agentSettings struct {
	DefaultMode    string   `json:"default_mode"`
	Permission     string   `json:"permission"`
	Network        bool     `json:"network"`
	PerTaskUSD     float64  `json:"budget_per_task_usd"`
	DailyUSD       float64  `json:"budget_daily_usd"`
	AutoVerify     bool     `json:"auto_verify"`
	MaxSteps       int      `json:"max_steps"`
	WorkspaceRoots []string `json:"workspace_roots"`
}

func (s *Server) getSetup(w http.ResponseWriter, r *http.Request) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	creds := vault.NewCredentials(c, s.deps.Vault)
	byProvider := map[string][]string{}
	for alias, m := range c.Models {
		byProvider[m.Provider] = append(byProvider[m.Provider], alias)
	}
	rows := []modelProviderRow{}
	cloudReady := false
	for name, p := range c.Providers {
		_, src, ok := creds.Key(name)
		models := byProvider[name]
		sort.Strings(models)
		if models == nil {
			models = []string{}
		}
		rows = append(rows, modelProviderRow{Name: name, BaseURL: p.BaseURL, Local: p.Local, Ready: ok, Source: src, Models: models})
		if ok && !p.Local {
			cloudReady = true
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Local != rows[j].Local {
			return !rows[i].Local
		}
		return rows[i].Name < rows[j].Name
	})
	writeJSON(w, 200, map[string]any{
		"local":       s.localRequest(r),
		"locked":      s.deps.Vault != nil && !s.deps.Vault.Unlocked(),
		"needs_setup": !cloudReady,
		// a keyless server leads the tiers: Kite works without a cloud key
		"local_ready": localReady(c),
		"providers":   rows,
		"settings": agentSettings{DefaultMode: c.DefaultMode, Permission: c.Policy.Permission, Network: c.Policy.Network,
			PerTaskUSD: c.Budget.PerTaskUSD, DailyUSD: c.Budget.DailyUSD, AutoVerify: c.Agent.AutoVerify, MaxSteps: c.Agent.MaxSteps,
			WorkspaceRoots: s.workspaceRoots()},
		"modes":       config.Modes,
		"permissions": config.Permissions,
	})
}

func (s *Server) setupLocal(w http.ResponseWriter, r *http.Request) bool {
	if !s.localRequest(r) {
		writeErr(w, 403, "settings can only be changed from the machine Kite runs on")
		return false
	}
	return true
}

func (s *Server) setupVault(w http.ResponseWriter) bool {
	if s.deps.Vault == nil {
		writeErr(w, 503, "this server has no secret vault")
		return false
	}
	if !s.deps.Vault.Unlocked() {
		writeErr(w, 423, vault.ErrLocked.Error())
		return false
	}
	return true
}

func (s *Server) setProviderKey(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) || !s.setupVault(w) {
		return
	}
	name := r.PathValue("name")
	cfgMu.Lock()
	_, ok := s.deps.Config.Providers[name]
	cfgMu.Unlock()
	if !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil || strings.TrimSpace(req.Key) == "" {
		writeErr(w, 400, `body must be {"key": "..."}`)
		return
	}
	if err := s.deps.Vault.Set(vault.ProviderSecret(name), strings.TrimSpace(req.Key)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) removeProviderKey(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) || !s.setupVault(w) {
		return
	}
	ok, err := s.deps.Vault.Delete(vault.ProviderSecret(r.PathValue("name")))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no stored key for this provider")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// testProvider asks the provider for its model list with the stored key.
func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	name := r.PathValue("name")
	cfgMu.Lock()
	p, ok := s.deps.Config.Providers[name]
	cfgMu.Unlock()
	if !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	key, _, has := vault.NewCredentials(s.deps.Config, s.deps.Vault).Key(name)
	if !has {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "no API key"})
		return
	}
	ok, msg := checkProvider(r.Context(), p, key)
	if kp := knownProviderByName(name); ok && kp != nil && kp.VerifyPath != "" && strings.TrimRight(p.BaseURL, "/") == kp.BaseURL && !keyAccepted(r.Context(), *kp, key) {
		ok, msg = false, "the provider refused the key"
	}
	writeJSON(w, 200, map[string]any{"ok": ok, "error": msg})
}

// checkProvider calls GET {base}/models. Its messages never carry the key.
func checkProvider(ctx context.Context, p config.Provider, key string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/models", nil)
	if err != nil {
		return false, "the base URL is not valid"
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range p.Headers {
		if !strings.Contains(v, "{session}") {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return false, "cannot reach the provider: " + err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode < 300:
		return true, ""
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return false, fmt.Sprintf("the provider refused the key (HTTP %d)", resp.StatusCode)
	case resp.StatusCode == 404:
		// some providers have no model list; the key may still be fine
		return true, "the provider has no model list to check against; the key is saved"
	}
	return false, fmt.Sprintf("the provider answered HTTP %d", resp.StatusCode)
}

var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// normalizeBaseURL accepts what a person types for a model server, from a
// bare address ("192.168.1.20:11434") to a full URL, and returns the base
// URL of its OpenAI-compatible API: http:// when no scheme is given, /v1
// when no path is.
func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("the server address is required, e.g. 192.168.1.20:11434 or https://api.example.com/v1")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the server address must be an IP address or host, optionally with a port and path, e.g. 192.168.1.20:11434")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1"
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// discoverModels asks a model server which models it serves, so a server on
// another computer can be added by its address alone.
func (s *Server) discoverModels(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	var req struct {
		BaseURL string `json:"base_url"`
		Key     string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	base, err := normalizeBaseURL(req.BaseURL)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	models, msg := listModels(r.Context(), base, strings.TrimSpace(req.Key))
	if models == nil {
		models = []string{}
	}
	writeJSON(w, 200, map[string]any{"base_url": base, "models": models, "ok": msg == "", "error": msg})
}

// listModels calls GET {base}/models. Its messages never carry the key.
func listModels(ctx context.Context, base, key string) ([]string, string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, "the address is not valid"
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, "cannot reach the server: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Sprintf("the server wants an API key (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Sprintf("the server answered HTTP %d: is it an OpenAI-compatible API (Ollama, vLLM, LM Studio, llama.cpp)?", resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list); err != nil {
		return nil, "the server's answer is not an OpenAI-compatible model list"
	}
	var out []string
	for _, m := range list.Data {
		if m.ID != "" && len(out) < 500 {
			out = append(out, m.ID)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, "the server serves no models yet"
	}
	return out, ""
}

// addProvider adds an OpenAI-compatible provider with one model, and puts
// the model first in every cloud tier when asked to.
func (s *Server) addProvider(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) || !s.setupVault(w) {
		return
	}
	var req struct {
		Name          string  `json:"name"`
		BaseURL       string  `json:"base_url"`
		Key           string  `json:"key"`
		Model         string  `json:"model"`
		ContextWindow int     `json:"context_window"`
		InputUSD      float64 `json:"input_usd"`
		OutputUSD     float64 `json:"output_usd"`
		UseFirst      bool    `json:"use_first"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	req.Name, req.Model = strings.TrimSpace(req.Name), strings.TrimSpace(req.Model)
	if !providerName.MatchString(req.Name) {
		writeErr(w, 400, "name: 1 to 32 lowercase letters, digits or -")
		return
	}
	base, err := normalizeBaseURL(req.BaseURL)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	req.BaseURL = base
	if req.Model == "" {
		writeErr(w, 400, "model is required: the model ID the provider expects")
		return
	}
	if req.ContextWindow <= 0 {
		req.ContextWindow = 128000
	}
	if req.InputUSD < 0 || req.OutputUSD < 0 {
		writeErr(w, 400, "prices cannot be negative")
		return
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	if _, exists := c.Providers[req.Name]; exists {
		writeErr(w, 409, "a provider with this name exists")
		return
	}
	if _, exists := c.Models[req.Name]; exists {
		writeErr(w, 409, "a model with this name exists")
		return
	}
	key := strings.TrimSpace(req.Key)
	providers := make(map[string]config.Provider, len(c.Providers)+1)
	for k, v := range c.Providers {
		providers[k] = v
	}
	// A server that needs no key (Ollama, vLLM, LM Studio on another
	// computer of yours) counts as local: usable without a key, and offered
	// in the local tier.
	providers[req.Name] = config.Provider{BaseURL: req.BaseURL, Local: key == ""}
	models := make(map[string]config.Model, len(c.Models)+1)
	for k, v := range c.Models {
		models[k] = v
	}
	models[req.Name] = config.Model{Provider: req.Name, ID: req.Model, ContextWindow: req.ContextWindow,
		Price: config.Price{Input: req.InputUSD, Output: req.OutputUSD}}
	tiers := make(map[string][]string, len(c.Tiers))
	for k, v := range c.Tiers {
		tiers[k] = append([]string(nil), v...)
	}
	if req.UseFirst {
		for _, t := range []string{"fast", "standard", "strong", "long"} {
			tiers[t] = append([]string{req.Name}, tiers[t]...)
		}
	}
	if key == "" {
		tiers["local"] = append([]string{req.Name}, tiers["local"]...)
	}
	next := *c
	next.Providers, next.Models, next.Tiers = providers, models, tiers
	if err := next.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if key != "" {
		if err := s.deps.Vault.Set(vault.ProviderSecret(req.Name), key); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	c.Providers, c.Models, c.Tiers = providers, models, tiers
	if err := c.Save(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"ok": true, "name": req.Name})
}

// removeProvider takes a provider out of the configuration with its models,
// their places in the tiers, its stored key and its last scan.
func (s *Server) removeProvider(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) || !s.setupVault(w) {
		return
	}
	name := r.PathValue("name")
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	if _, ok := c.Providers[name]; !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	providers := make(map[string]config.Provider, len(c.Providers))
	for k, v := range c.Providers {
		if k != name {
			providers[k] = v
		}
	}
	models := make(map[string]config.Model, len(c.Models))
	gone := map[string]bool{}
	for k, v := range c.Models {
		if v.Provider == name {
			gone[k] = true
			continue
		}
		models[k] = v
	}
	tiers := make(map[string][]string, len(c.Tiers))
	for k, list := range c.Tiers {
		kept := []string{}
		for _, n := range list {
			if !gone[n] {
				kept = append(kept, n)
			}
		}
		tiers[k] = kept
	}
	next := *c
	next.Providers, next.Models, next.Tiers = providers, models, tiers
	if err := next.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if _, err := s.deps.Vault.Delete(vault.ProviderSecret(name)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	c.Providers, c.Models, c.Tiers = providers, models, tiers
	if err := c.Save(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if providerName.MatchString(name) {
		_ = os.Remove(s.catalogPath(name))
	}
	writeJSON(w, 200, map[string]any{"ok": true, "models_removed": len(gone)})
}

// updateSettings changes the agent defaults and saves the configuration.
func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	var req struct {
		DefaultMode *string  `json:"default_mode"`
		Permission  *string  `json:"permission"`
		Network     *bool    `json:"network"`
		PerTaskUSD  *float64 `json:"budget_per_task_usd"`
		DailyUSD    *float64 `json:"budget_daily_usd"`
		AutoVerify  *bool    `json:"auto_verify"`
		MaxSteps    *int     `json:"max_steps"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	next := *c
	if req.DefaultMode != nil {
		next.DefaultMode = *req.DefaultMode
	}
	if req.Permission != nil {
		next.Policy.Permission = *req.Permission
	}
	if req.Network != nil {
		next.Policy.Network = *req.Network
	}
	if req.PerTaskUSD != nil {
		next.Budget.PerTaskUSD = *req.PerTaskUSD
	}
	if req.DailyUSD != nil {
		next.Budget.DailyUSD = *req.DailyUSD
	}
	if req.AutoVerify != nil {
		next.Agent.AutoVerify = *req.AutoVerify
	}
	if req.MaxSteps != nil {
		next.Agent.MaxSteps = *req.MaxSteps
	}
	if next.Budget.PerTaskUSD < 0 || next.Budget.DailyUSD < 0 {
		writeErr(w, 400, "budgets cannot be negative (0 means no limit)")
		return
	}
	if next.Agent.MaxSteps < 1 || next.Agent.MaxSteps > 1000 {
		writeErr(w, 400, "max_steps must be between 1 and 1000")
		return
	}
	if err := next.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	c.DefaultMode, c.Policy.Permission, c.Policy.Network = next.DefaultMode, next.Policy.Permission, next.Policy.Network
	c.Budget.PerTaskUSD, c.Budget.DailyUSD = next.Budget.PerTaskUSD, next.Budget.DailyUSD
	c.Agent.AutoVerify, c.Agent.MaxSteps = next.Agent.AutoVerify, next.Agent.MaxSteps
	if err := c.Save(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
