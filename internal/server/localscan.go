package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/vault"
)

// ---------- model servers on this computer ----------
//
// People who run models themselves start Ollama, LM Studio or a similar
// server, each on its own well-known port. Kite asks those ports, and every
// keyless server already in the configuration, which models they serve, so a
// running one is offered at once instead of asking for a cloud key.

// localServer is a model server at its usual address on this computer.
type localServer struct {
	Name, Label, BaseURL string
}

// A variable so the tests can point the scan at their own servers.
var localServers = []localServer{
	{"ollama", "Ollama", "http://127.0.0.1:11434/v1"},
	{"lmstudio", "LM Studio", "http://127.0.0.1:1234/v1"},
	{"llamacpp", "llama.cpp", "http://127.0.0.1:8080/v1"},
	{"vllm", "vLLM", "http://127.0.0.1:8000/v1"},
	{"jan", "Jan", "http://127.0.0.1:1337/v1"},
	{"gpt4all", "GPT4All", "http://127.0.0.1:4891/v1"},
	{"koboldcpp", "KoboldCpp", "http://127.0.0.1:5001/v1"},
}

// localScanTimeout bounds one server's answer: a local server answers in
// milliseconds, and a closed port refuses at once.
const localScanTimeout = 1500 * time.Millisecond

// localRow is one server of a scan.
type localRow struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	BaseURL string `json:"base_url"`
	// Running: the server answered with a model list.
	Running bool     `json:"running"`
	Models  []string `json:"models"`
	// Provider is the configured provider at this address, if any.
	Provider string `json:"provider,omitempty"`
	// SetUp: a model the server serves is set up for the agent.
	SetUp bool `json:"set_up"`

	raws []rawModel
}

// localCandidates are the well-known servers and the keyless providers of
// the configuration, each address once. Caller holds cfgMu.
func localCandidates(c *config.Config) []localRow {
	rows := []localRow{}
	seen := map[string]int{}
	add := func(name, label, base string) *localRow {
		base = strings.TrimRight(base, "/")
		if i, ok := seen[base]; ok {
			return &rows[i]
		}
		seen[base] = len(rows)
		rows = append(rows, localRow{Name: name, Label: label, BaseURL: base, Models: []string{}})
		return &rows[len(rows)-1]
	}
	for _, s := range localServers {
		add(s.Name, s.Label, s.BaseURL)
	}
	names := make([]string, 0, len(c.Providers))
	for name := range c.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := c.Providers[name]
		if !p.Local {
			continue
		}
		row := add(name, name, p.BaseURL)
		row.Provider = name
	}
	return rows
}

// scanLocal asks every candidate for its models, all at once.
func scanLocal(ctx context.Context, rows []localRow) {
	var wg sync.WaitGroup
	for i := range rows {
		wg.Add(1)
		go func(row *localRow) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, localScanTimeout)
			defer cancel()
			raws, _, msg := fetchModels(ctx, row.BaseURL, nil)
			if msg != "" {
				return
			}
			row.Running, row.raws = true, raws
			for _, r := range raws {
				if id := strings.TrimSpace(r.ID); id != "" && len(row.Models) < 200 {
					row.Models = append(row.Models, id)
				}
			}
			sort.Strings(row.Models)
		}(&rows[i])
	}
	wg.Wait()
}

// markLocalSetUp notes which running servers already have a served model set
// up. Caller holds cfgMu.
func markLocalSetUp(c *config.Config, rows []localRow) {
	for i := range rows {
		row := &rows[i]
		if row.Provider == "" {
			continue
		}
		for _, m := range c.Models {
			if m.Provider == row.Provider && contains(row.Models, m.ID) {
				row.SetUp = true
				break
			}
		}
	}
}

// localReady reports whether the agent's ordinary tiers hold a model of a
// keyless server: Kite then works with no cloud key at all.
func localReady(c *config.Config) bool {
	for _, tier := range []string{"fast", "standard", "strong"} {
		for _, alias := range c.Tiers[tier] {
			if m, ok := c.Models[alias]; ok && c.Providers[m.Provider].Local {
				return true
			}
		}
	}
	return false
}

// getLocal answers GET /setup/local: the model servers found running on
// this computer, and the configured keyless ones.
func (s *Server) getLocal(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	cfgMu.Lock()
	rows := localCandidates(s.deps.Config)
	cfgMu.Unlock()
	scanLocal(r.Context(), rows)
	cfgMu.Lock()
	markLocalSetUp(s.deps.Config, rows)
	cfgMu.Unlock()
	// running servers first; of the rest only those the person set up
	out := []localRow{}
	running := 0
	for _, row := range rows {
		if row.Running {
			running++
			out = append(out, row)
		}
	}
	for _, row := range rows {
		if !row.Running && row.Provider != "" {
			out = append(out, row)
		}
	}
	writeJSON(w, 200, map[string]any{"servers": out, "running": running})
}

// useLocal answers POST /setup/local {"name": "ollama"}: it sets up the
// models of a server found running here. With "use_first" they also lead
// the agent's ordinary tiers; left out, they do when no cloud model is
// ready, so that Kite works at once.
func (s *Server) useLocal(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	var req struct {
		Name     string `json:"name"`
		UseFirst *bool  `json:"use_first"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeErr(w, 400, `body must be {"name": "..."}: a server from GET /setup/local`)
		return
	}
	cfgMu.Lock()
	rows := localCandidates(s.deps.Config)
	cfgMu.Unlock()
	var row *localRow
	for i := range rows {
		if rows[i].Name == strings.TrimSpace(req.Name) {
			row = &rows[i]
		}
	}
	if row == nil {
		writeErr(w, 404, "no such local server")
		return
	}
	one := []localRow{*row}
	scanLocal(r.Context(), one)
	row = &one[0]
	if !row.Running {
		writeErr(w, 422, row.Label+" does not answer at "+row.BaseURL+". Is it running?")
		return
	}

	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	// the provider already at this address keeps its name; a different
	// provider under the server's name is left alone
	name := row.Name
	if cp, ok := c.Providers[name]; ok && strings.TrimRight(cp.BaseURL, "/") != row.BaseURL {
		name += "-local"
	}
	for n, cp := range c.Providers {
		if strings.TrimRight(cp.BaseURL, "/") == row.BaseURL {
			name = n
		}
	}
	p := knownProvider{Name: name, Label: row.Label, BaseURL: row.BaseURL, Local: true}
	cat := buildCatalog(p, row.raws)
	if len(cat.Models) == 0 {
		writeErr(w, 422, row.Label+" is running but serves no chat models yet. Load or pull one first.")
		return
	}
	first := !hasCloudKey(c, s)
	if req.UseFirst != nil {
		first = *req.UseFirst
	}
	picked, err := s.applyCatalog(p, cat, first)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := s.saveCatalog(cat); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, autoResult{Provider: p.Name, Label: p.Label, Found: len(row.raws), ChatModels: len(cat.Models), Tiers: picked, Catalog: cat})
}

// hasCloudKey reports whether a cloud provider has a key. Caller holds cfgMu.
func hasCloudKey(c *config.Config, s *Server) bool {
	creds := vault.NewCredentials(c, s.deps.Vault)
	for name, p := range c.Providers {
		if _, _, ok := creds.Key(name); ok && !p.Local {
			return true
		}
	}
	return false
}
