package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// ---------- proof ----------
//
// What a workspace's runs learned and where each lesson or skill stands
// (see docs/PROOF.md). Reading needs a key that may use the workspace. A
// decision (approve, reject, retire) changes what every later run is told,
// so it needs an admin key, like guards and skills. Admission itself costs
// model runs and is started from the command line.

// proofView is one artifact as the dashboard and the SDKs see it.
type proofView struct {
	Name         string    `json:"name"` // lesson:12, skill:release
	Kind         string    `json:"kind"`
	Ref          string    `json:"ref"`
	State        string    `json:"state"`
	Used         bool      `json:"used"`           // whether runs are given it now
	What         string    `json:"what"`           // its text, shortened
	Gone         bool      `json:"gone,omitempty"` // the lesson or skill no longer exists
	Changed      bool      `json:"changed,omitempty"`
	Decision     string    `json:"decision,omitempty"`
	Human        string    `json:"human,omitempty"`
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

func (s *Server) proofView(ctx context.Context, p store.Proof) proofView {
	v := proofView{Name: p.Kind + ":" + p.Ref, Kind: p.Kind, Ref: p.Ref, State: p.State, Regressions: []string{}, Unstable: []string{}, Failures: p.Failures, UpdatedAt: p.UpdatedAt}
	text, found, _ := agent.ProofArtifactText(ctx, s.deps.Store, s.deps.KiteDir, p.Workspace, p.Kind, p.Ref)
	v.Gone = !found
	v.Changed = found && proof.Hash([]byte(text)) != p.ContentHash
	v.Used = proof.Served(p.State) && found && !v.Changed
	v.What = truncate(strings.Join(strings.Fields(text), " "), 400)
	var env proof.Env
	if json.Unmarshal([]byte(p.Env), &env) == nil {
		v.Model = env.Model
	}
	var t proof.Test
	if p.Verdict != "" && json.Unmarshal([]byte(p.Verdict), &t) == nil {
		v.Decision, v.Human, v.Note = t.Decision, t.Human, t.Note
		v.Pairs, v.Improvements, v.CostUSD = len(t.Pairs), t.Improvements, t.CostUSD
		v.Tasks = t.Tasks
		if t.Regressions != nil {
			v.Regressions = t.Regressions
		}
		if t.Unstable != nil {
			v.Unstable = t.Unstable
		}
		v.Explain = t.Explain()
	}
	return v
}

func (s *Server) listProofs(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("workspace")
	// a workspace is named by its clean path: one that climbs is refused
	// before it is compared with the roots
	if strings.Contains(ws, "..") || !s.mayUseWorkspace(r, ws) {
		writeErr(w, 400, "workspace query parameter is required and must be a workspace this key may use")
		return
	}
	all, err := s.deps.Store.ListProofs(r.Context(), ws)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]proofView, 0, len(all))
	for _, p := range all {
		out = append(out, s.proofView(r.Context(), p))
	}
	writeJSON(w, 200, map[string]any{"enabled": s.deps.Config.Proof.Enabled, "proofs": out})
}

func (s *Server) decideProof(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Workspace string `json:"workspace"`
		Name      string `json:"name"`     // lesson:12, skill:release
		Decision  string `json:"decision"` // approve, reject, retire
		Note      string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	ws := req.Workspace
	if strings.Contains(ws, "..") || !s.mayUseWorkspace(r, ws) {
		writeErr(w, 400, "workspace is required and must be a workspace this key may use")
		return
	}
	kind, ref, ok := strings.Cut(req.Name, ":")
	if !ok || ref == "" {
		writeErr(w, 400, "name it lesson:<id> or skill:<name>")
		return
	}
	p, err := agent.DecideProof(r.Context(), s.deps.Store, s.deps.KiteDir, ws, kind, ref, req.Decision, req.Note)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, s.proofView(r.Context(), *p))
}
