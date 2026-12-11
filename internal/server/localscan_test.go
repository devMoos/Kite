package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// A model server running on this computer is found by its port, offered,
// and set up with one call: no key, and Kite works on it at once.
func TestLocalScan(t *testing.T) {
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("a local server was sent a key")
		}
		w.Write([]byte(`{"object":"list","data":[{"id":"qwen2.5-coder-7b"},{"id":"llama-3.2-3b"},{"id":"nomic-embed-text"}]}`))
	}))
	defer studio.Close()
	// a port where something else listens: not a model server
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>hello</html>")) }))
	defer other.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	old := localServers
	localServers = []localServer{
		{"lmstudio", "LM Studio", studio.URL + "/v1"},
		{"llamacpp", "llama.cpp", other.URL + "/v1"},
		{"jan", "Jan", closedURL + "/v1"},
	}
	defer func() { localServers = old }()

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

	if code, _ := setupCall(t, s.getLocal, "GET", "/", "", true); code != 403 {
		t.Fatalf("remote scan: %d", code)
	}
	code, got := setupCall(t, s.getLocal, "GET", "/", "", false)
	if code != 200 || got["running"] != float64(1) {
		t.Fatalf("scan: %d %v", code, got)
	}
	servers := got["servers"].([]any)
	first := servers[0].(map[string]any)
	if first["name"] != "lmstudio" || first["running"] != true || first["set_up"] != false || len(first["models"].([]any)) != 3 {
		t.Fatalf("found server: %v", first)
	}
	// the configured keyless providers are listed too, as not running
	names := map[string]bool{}
	for _, v := range servers {
		row := v.(map[string]any)
		names[row["name"].(string)] = true
		if row["name"] != "lmstudio" && row["running"] != false {
			t.Fatalf("not running: %v", row)
		}
	}
	if !names["ollama"] || names["llamacpp"] || names["jan"] {
		t.Fatalf("listed: %v", names)
	}
	if _, got := setupCall(t, s.getSetup, "GET", "/", "", false); got["local_ready"] != false {
		t.Fatalf("local_ready before: %v", got["local_ready"])
	}

	if code, _ := setupCall(t, s.useLocal, "POST", "/", `{"name":"lmstudio"}`, true); code != 403 {
		t.Fatalf("remote use: %d", code)
	}
	if code, _ := setupCall(t, s.useLocal, "POST", "/", `{"name":"nope"}`, false); code != 404 {
		t.Fatalf("unknown server: %d", code)
	}
	if code, _ := setupCall(t, s.useLocal, "POST", "/", `{"name":"jan"}`, false); code != 422 {
		t.Fatalf("server that is not running: %d", code)
	}
	code, got = setupCall(t, s.useLocal, "POST", "/", `{"name":"lmstudio"}`, false)
	if code != 200 || got["provider"] != "lmstudio" || got["chat_models"] != float64(2) {
		t.Fatalf("use: %d %v", code, got)
	}
	p, ok := cfg.Providers["lmstudio"]
	if !ok || !p.Local || p.BaseURL != studio.URL+"/v1" {
		t.Fatalf("provider: %+v", p)
	}
	// no cloud key here: the local model leads the ordinary tiers and the local one
	lead := cfg.Tiers["standard"][0]
	if m := cfg.Models[lead]; m.Provider != "lmstudio" {
		t.Fatalf("standard tier leads with %q (%+v)", lead, m)
	}
	if m := cfg.Models[cfg.Tiers["local"][0]]; m.Provider != "lmstudio" {
		t.Fatalf("local tier: %v", cfg.Tiers["local"])
	}
	if _, got := setupCall(t, s.getSetup, "GET", "/", "", false); got["local_ready"] != true {
		t.Fatalf("local_ready after: %v", got["local_ready"])
	}
	_, got = setupCall(t, s.getLocal, "GET", "/", "", false)
	if first := got["servers"].([]any)[0].(map[string]any); first["set_up"] != true || first["provider"] != "lmstudio" {
		t.Fatalf("after use: %v", first)
	}

	// asked not to lead: only the local tier changes
	before := append([]string(nil), cfg.Tiers["standard"]...)
	if code, _ := setupCall(t, s.useLocal, "POST", "/", `{"name":"lmstudio","use_first":false}`, false); code != 200 {
		t.Fatalf("use again: %d", code)
	}
	if len(cfg.Tiers["standard"]) != len(before) {
		t.Fatalf("standard tier changed: %v", cfg.Tiers["standard"])
	}
}
