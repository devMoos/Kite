package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

func TestKeyCandidates(t *testing.T) {
	names := func(key string) string {
		var out []string
		for _, p := range keyCandidates(key) {
			out = append(out, p.Name)
		}
		return strings.Join(out, ",")
	}
	for key, want := range map[string]string{
		"sk-or-v1-abc":        "openrouter",
		"sk-ant-api03-xyz":    "anthropic",
		"gsk_abc":             "groq",
		"xai-abc":             "xai",
		"AIzaSyabc":           "gemini",
		"nvapi-abc":           "nvidia",
		"sk-proj-abc":         "openai",
		"sk-0123456789abcdef": "openai,deepseek,kimi,qwen,opencode-go,opencode",
		"0123456789abcdef0123456789abcdef.AbCdEfGhIjKlMnOp": "glm",
		"AbCdEfGhIjKlMnOpQrStUvWxYz012345":                  "mistral",
		"hello":                                             "",
	} {
		if got := names(key); got != want {
			t.Errorf("%q: %q, want %q", key, got, want)
		}
	}
}

func TestDescribe(t *testing.T) {
	or := `{"data":[
	 {"id":"anthropic/claude-sonnet-4.5","name":"Anthropic: Claude Sonnet 4.5","created":200,"description":"Claude Sonnet 4.5 is great. It does many things.","context_length":1000000,
	  "pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003"},"top_provider":{"max_completion_tokens":64000},
	  "architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},"supported_parameters":["tools","temperature"]},
	 {"id":"openai/text-embedding-3-large","context_length":8192},
	 {"id":"google/gemini-2.5-flash-image","architecture":{"output_modalities":["image","text"]}},
	 {"id":"meta-llama/llama-3.3-70b-instruct:free","pricing":{"prompt":"0","completion":"0"},"supported_parameters":["tools"]},
	 {"id":"some/no-tools","supported_parameters":["temperature"]},
	 {"id":"openrouter/auto","pricing":{"prompt":"-1","completion":"-1"}}
	]}`
	var list struct{ Data []rawModel }
	if err := json.Unmarshal([]byte(or), &list); err != nil {
		t.Fatal(err)
	}
	cat := buildCatalog(knownProvider{Name: "openrouter"}, list.Data)
	if cat.Skipped != 2 || len(cat.Models) != 4 { // the embedding and the image model
		t.Fatalf("skipped %d, kept %d: %+v", cat.Skipped, len(cat.Models), cat.Models)
	}
	var sonnet CatalogModel
	for _, m := range cat.Models {
		if m.ID == "anthropic/claude-sonnet-4.5" {
			sonnet = m
		}
	}
	if sonnet.InputUSD != 3 || sonnet.OutputUSD != 15 || sonnet.CachedUSD != 0.3 || !sonnet.PriceKnown ||
		sonnet.ContextWindow != 1000000 || !sonnet.ContextKnown || sonnet.MaxOutput != 64000 ||
		sonnet.Tools == nil || !*sonnet.Tools || !hasTag(sonnet.Tags, "vision") || !hasTag(sonnet.Tags, "coding") ||
		sonnet.Description != "Claude Sonnet 4.5 is great. It does many things." {
		t.Fatalf("sonnet: %+v", sonnet)
	}
	for _, m := range cat.Models {
		switch m.ID {
		case "openrouter/auto":
			if m.PriceKnown {
				t.Errorf("variable price taken as known: %+v", m)
			}
		case "meta-llama/llama-3.3-70b-instruct:free":
			if !hasTag(m.Tags, "free") {
				t.Errorf("free model: %+v", m)
			}
		}
	}

	// a provider that lists ids only: Kite's own knowledge fills in
	m, ok := describe(rawModel{ID: "deepseek-reasoner"})
	if !ok || m.ContextKnown || m.ContextWindow != 128000 || !hasTag(m.Tags, "reasoning") || m.PriceKnown || m.Description == "" {
		t.Fatalf("deepseek-reasoner: %+v", m)
	}
	if m, _ := describe(rawModel{ID: "models/gemini-2.5-pro"}); m.ID != "gemini-2.5-pro" || !hasTag(m.Tags, "long context") {
		t.Fatalf("gemini id: %+v", m)
	}
	if _, ok := describe(rawModel{ID: "whisper-large-v3"}); ok {
		t.Fatal("an audio model kept")
	}
	if m, _ := describe(rawModel{ID: "my-own-finetune"}); m.ContextWindow != 32768 || m.Description == "" {
		t.Fatalf("unknown model: %+v", m)
	}
}

func TestPickModels(t *testing.T) {
	ids := []string{"gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5-2025-08-07", "gpt-4.1", "gpt-4o-mini", "text-embedding-3-small", "o3"}
	var raws []rawModel
	for _, id := range ids {
		raws = append(raws, rawModel{ID: id})
	}
	got := pickModels(buildCatalog(knownProvider{Name: "openai"}, raws))
	want := map[string]string{"strong": "gpt-5", "standard": "gpt-5-mini", "fast": "gpt-5-nano", "long": "gpt-4.1"}
	for tier, id := range want {
		if got[tier] == nil || got[tier].ID != id {
			t.Errorf("%s: %+v, want %s", tier, got[tier], id)
		}
	}
	// unknown names still get a model in every tier
	got = pickModels(buildCatalog(knownProvider{Name: "x"}, []rawModel{{ID: "house-model-a"}, {ID: "house-model-b"}}))
	for _, tier := range []string{"strong", "standard", "fast", "long"} {
		if got[tier] == nil {
			t.Errorf("no %s pick for unknown models", tier)
		}
	}
}

func TestAutoSetup(t *testing.T) {
	var openaiHits, orHits atomic.Int32
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orHits.Add(1)
		// like OpenRouter: anyone may list the models, only /key checks the key
		if r.URL.Path == "/api/v1/key" {
			if r.Header.Get("Authorization") != "Bearer sk-or-v1-good" {
				w.WriteHeader(401)
			}
			return
		}
		w.Write([]byte(`{"data":[
		 {"id":"anthropic/claude-opus-4.1","created":30,"context_length":200000,"pricing":{"prompt":"0.000015","completion":"0.000075"},"supported_parameters":["tools"]},
		 {"id":"anthropic/claude-sonnet-4.5","created":40,"context_length":1000000,"pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":["tools"]},
		 {"id":"anthropic/claude-haiku-4.5","created":40,"context_length":200000,"pricing":{"prompt":"0.000001","completion":"0.000005"},"supported_parameters":["tools"]},
		 {"id":"openai/text-embedding-3-small"}
		]}`))
	}))
	defer or.Close()
	oa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiHits.Add(1)
		w.WriteHeader(401)
	}))
	defer oa.Close()
	saved := knownProviders
	defer func() { knownProviders = saved }()
	knownProviders = []knownProvider{
		{Name: "openrouter", Label: "OpenRouter", BaseURL: or.URL + "/api/v1", Prefixes: []string{"sk-or-"}, VerifyPath: "/key"},
		{Name: "openai", Label: "OpenAI", BaseURL: oa.URL + "/v1", Prefixes: []string{"sk-"}},
	}

	dir := t.TempDir()
	cfg, err := config.LoadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["openrouter"] = config.Provider{BaseURL: or.URL + "/api/v1"}
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: dir, Vault: vault.Open(dir)})

	if code, _ := setupCall(t, s.autoSetup, "POST", "/", `{"key":"sk-or-v1-good"}`, true); code != 403 {
		t.Fatalf("remote: %d", code)
	}
	if code, got := setupCall(t, s.autoSetup, "POST", "/", `{"key":"hello"}`, false); code != 422 || !strings.Contains(got["error"].(string), "does not look like") {
		t.Fatalf("unknown key shape: %d %v", code, got)
	}
	if code, got := setupCall(t, s.autoSetup, "POST", "/", `{"key":"sk-or-v1-bad"}`, false); code != 422 || !strings.Contains(got["error"].(string), "OpenRouter") {
		t.Fatalf("refused key: %d %v", code, got)
	}
	if openaiHits.Load() != 0 {
		t.Fatal("an OpenRouter key was sent to another provider")
	}

	code, got := setupCall(t, s.autoSetup, "POST", "/", `{"key":"sk-or-v1-good"}`, false)
	if code != 200 || got["provider"] != "openrouter" || got["chat_models"] != float64(3) || got["found"] != float64(4) {
		t.Fatalf("auto: %d %v", code, got)
	}
	tiers := got["tiers"].(map[string]any)
	if tiers["strong"] != "openrouter-anthropic-claude-opus-4.1" || tiers["standard"] != "openrouter-anthropic-claude-sonnet-4.5" ||
		tiers["fast"] != "openrouter-anthropic-claude-haiku-4.5" || tiers["long"] != "openrouter-anthropic-claude-sonnet-4.5" {
		t.Fatalf("tiers: %v", tiers)
	}
	sonnet := cfg.Models["openrouter-anthropic-claude-sonnet-4.5"]
	if sonnet.ID != "anthropic/claude-sonnet-4.5" || sonnet.ContextWindow != 1000000 || sonnet.Price.Output != 15 || cfg.Tiers["standard"][0] != "openrouter-anthropic-claude-sonnet-4.5" {
		t.Fatalf("config: %+v %v", sonnet, cfg.Tiers["standard"])
	}
	if k, _, ok := vault.NewCredentials(cfg, s.deps.Vault).Key("openrouter"); !ok || k != "sk-or-v1-good" {
		t.Fatal("key not stored")
	}
	if data, _ := os.ReadFile(cfg.Path()); strings.Contains(string(data), "sk-or-v1-good") {
		t.Fatal("key in the config file")
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "sk-or-v1-good") {
		t.Fatal("key in the answer")
	}

	// the scan is kept and says which models are set up
	code, got = setupCall(t, s.providerModels, "GET", "/", "", false, "name", "openrouter")
	if code != 200 || len(got["models"].([]any)) != 3 {
		t.Fatalf("models: %d %v", code, got)
	}
	used := 0
	for _, m := range got["models"].([]any) {
		if m.(map[string]any)["alias"] != nil {
			used++
		}
	}
	if used != 3 {
		t.Fatalf("set-up models marked: %d", used)
	}

	// running it again does not add copies
	before := len(cfg.Models)
	if code, _ := setupCall(t, s.autoSetup, "POST", "/", `{"key":"sk-or-v1-good"}`, false); code != 200 || len(cfg.Models) != before || len(cfg.Tiers["standard"]) != len(dedupe(cfg.Tiers["standard"])) {
		t.Fatalf("second run: %d, %d models (was %d), %v", code, len(cfg.Models), before, cfg.Tiers["standard"])
	}

	// removing a model takes it out of every tier
	if code, got := setupCall(t, s.toggleProviderModel, "POST", "/", `{"id":"anthropic/claude-haiku-4.5","use":false}`, false, "name", "openrouter"); code != 200 {
		t.Fatalf("remove: %d %v", code, got)
	}
	if _, ok := cfg.Models["openrouter-anthropic-claude-haiku-4.5"]; ok || contains(cfg.Tiers["fast"], "openrouter-anthropic-claude-haiku-4.5") {
		t.Fatalf("still set up: %v", cfg.Tiers["fast"])
	}
	if code, got := setupCall(t, s.toggleProviderModel, "POST", "/", `{"id":"anthropic/claude-haiku-4.5","use":true,"tier":"fast"}`, false, "name", "openrouter"); code != 200 || cfg.Tiers["fast"][0] != got["alias"] {
		t.Fatalf("add back: %d %v %v", code, got, cfg.Tiers["fast"])
	}
	if code, _ := setupCall(t, s.toggleProviderModel, "POST", "/", `{"id":"nope","use":true}`, false, "name", "openrouter"); code != 404 {
		t.Fatalf("unknown model: %d", code)
	}

	// a rescan with the stored key
	if code, got := setupCall(t, s.scanProvider, "POST", "/", "", false, "name", "openrouter"); code != 200 || len(got["models"].([]any)) != 3 {
		t.Fatalf("scan: %d %v", code, got)
	}
	if orHits.Load() == 0 {
		t.Fatal("no request reached the provider")
	}

	// a public model list without a way to check the key proves nothing
	knownProviders[0].VerifyPath = ""
	if code, _ := setupCall(t, s.autoSetup, "POST", "/", `{"key":"sk-or-v1-good"}`, false); code != 422 {
		t.Fatalf("unverifiable key accepted: %d", code)
	}

	// removing the provider takes its models, tier places and key with it
	if code, got := setupCall(t, s.removeProvider, "DELETE", "/", "", false, "name", "openrouter"); code != 200 || got["models_removed"] != float64(4) { // the three set up and the default openrouter-flash
		t.Fatalf("remove provider: %d %v", code, got)
	}
	for _, list := range cfg.Tiers {
		for _, n := range list {
			if strings.HasPrefix(n, "openrouter-anthropic") {
				t.Fatalf("tier still has %s", n)
			}
		}
	}
	if _, _, ok := vault.NewCredentials(cfg, s.deps.Vault).Key("openrouter"); ok {
		t.Fatal("key kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "catalog", "openrouter.json")); !os.IsNotExist(err) {
		t.Fatalf("scan kept: %v", err)
	}
	if code, _ := setupCall(t, s.removeProvider, "DELETE", "/", "", false, "name", "openrouter"); code != 404 {
		t.Fatalf("remove again: %d", code)
	}
}

// A key Kite cannot place is set up from the provider's address: the key
// must open the model list, which is scanned like a known provider's.
func TestAutoSetupCustomProvider(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer lab-key-123" {
			w.WriteHeader(401)
			return
		}
		// OpenCode's shape: limits, modalities, tools and prices per million
		w.Write([]byte(`{"object":"list","data":[
		 {"id":"lab-coder-2","type":"chat","created":20,"limit":{"context":400000,"output":64000},"modalities":{"input":["text","image/png"],"output":["text"]},"capabilities":{"tools":{"supported":true}},"cost":{"text":{"input":{"price":0.5,"cache":{"read":0.05}},"output":{"price":2}}}},
		 {"id":"lab-mini","type":"chat","created":10,"limit":{"context":128000},"capabilities":{"tools":{"supported":true}}},
		 {"id":"lab-embed","type":"embedding"}
		]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg, err := config.LoadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: dir, Vault: vault.Open(dir)})

	// a key of no known shape: the answer says to ask for the address
	if code, got := setupCall(t, s.autoSetup, "POST", "/", `{"key":"lab-key-123"}`, false); code != 422 || got["unknown"] != true {
		t.Fatalf("unknown key: %d %v", code, got)
	}
	if hits.Load() != 0 {
		t.Fatal("a key of unknown shape was sent somewhere")
	}
	body := func(key string) string {
		return `{"key":"` + key + `","base_url":"` + srv.URL + `","name":"My Lab"}`
	}
	if code, _ := setupCall(t, s.autoSetup, "POST", "/", body("lab-key-123"), true); code != 403 {
		t.Fatalf("remote: %d", code)
	}
	if code, got := setupCall(t, s.autoSetup, "POST", "/", body("wrong"), false); code != 422 || got["unknown"] != false || !strings.Contains(got["error"].(string), "refused the key") {
		t.Fatalf("wrong key: %d %v", code, got)
	}

	code, got := setupCall(t, s.autoSetup, "POST", "/", body("lab-key-123"), false)
	if code != 200 || got["provider"] != "my-lab" || got["label"] != "My Lab" || got["chat_models"] != float64(2) || got["found"] != float64(3) {
		t.Fatalf("custom: %d %v", code, got)
	}
	if p := cfg.Providers["my-lab"]; p.BaseURL != srv.URL+"/v1" {
		t.Fatalf("provider: %+v", p)
	}
	coder, ok := cfg.Models["my-lab-lab-coder-2"]
	if !ok || coder.ContextWindow != 400000 || coder.MaxOutput != 64000 || coder.Price.Input != 0.5 || coder.Price.Output != 2 || coder.Price.CachedInput != 0.05 || !contains(coder.Tags, "vision") {
		t.Fatalf("model: %v %+v", ok, coder)
	}
	if len(got["tiers"].(map[string]any)) == 0 {
		t.Fatal("no tier uses the new models")
	}
	if k, _, ok := vault.NewCredentials(cfg, s.deps.Vault).Key("my-lab"); !ok || k != "lab-key-123" {
		t.Fatal("key not stored")
	}
	if data, _ := os.ReadFile(cfg.Path()); strings.Contains(string(data), "lab-key-123") {
		t.Fatal("key in the config file")
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "lab-key-123") {
		t.Fatal("key in the answer")
	}
}

// OpenCode Go's model list is public: its key is proven on a usage address
// outside the base URL.
func TestOpenCodeGoKeyCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/inference/go/v1/usage":
			if r.Header.Get("Authorization") != "Bearer sk-go-good" {
				w.WriteHeader(401)
			}
		case "/inference/go/openai/v1/models":
			w.Write([]byte(`{"data":[{"id":"kimi-k3","type":"chat","limit":{"context":256000},"capabilities":{"tools":{"supported":true}}}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	saved := knownProviders
	defer func() { knownProviders = saved }()
	knownProviders = []knownProvider{{Name: "opencode-go", Label: "OpenCode Go", BaseURL: srv.URL + "/inference/go/openai/v1", Prefixes: []string{"sk-"}, VerifyPath: srv.URL + "/inference/go/v1/usage"}}
	if p, _, err := detectProvider(t.Context(), "sk-go-bad"); err == nil {
		t.Fatalf("bad key accepted by %s", p.Name)
	}
	p, raws, err := detectProvider(t.Context(), "sk-go-good")
	if err != nil || p.Name != "opencode-go" || len(raws) != 1 {
		t.Fatalf("good key: %v %v %d", p, err, len(raws))
	}
	if m, ok := describe(raws[0]); !ok || m.ContextWindow != 256000 || m.Tools == nil || !*m.Tools {
		t.Fatalf("describe: %v %+v", ok, m)
	}
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range list {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
