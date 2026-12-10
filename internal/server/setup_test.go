package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// setupCall runs a handler as a request from this machine, or from another
// one when remote is set.
func setupCall(t *testing.T, h http.HandlerFunc, method, path, body string, remote bool, pathValues ...string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:50000"
	if remote {
		r.RemoteAddr = "192.0.2.7:50000"
	}
	for i := 0; i+1 < len(pathValues); i += 2 {
		r.SetPathValue(pathValues[i], pathValues[i+1])
	}
	w := httptest.NewRecorder()
	h(w, r)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestSetup(t *testing.T) {
	var gotAuth string
	prov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if gotAuth != "Bearer good-key" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	defer prov.Close()

	dir := t.TempDir()
	cfg, err := config.LoadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	off := false
	cfg.Updates.Check = &off
	for _, p := range cfg.Providers {
		for _, env := range p.KeyEnv {
			t.Setenv(env, "")
		}
	}
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := vault.Open(dir)
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: dir, Vault: v})

	code, got := setupCall(t, s.getSetup, "GET", "/setup", "", false)
	if code != 200 || got["needs_setup"] != true {
		t.Fatalf("fresh setup: %d %v", code, got)
	}

	// only from this machine
	if code, _ := setupCall(t, s.addProvider, "POST", "/setup/providers", `{}`, true); code != 403 {
		t.Fatalf("remote add: %d", code)
	}
	if code, _ := setupCall(t, s.updateSettings, "PATCH", "/setup/settings", `{"max_steps":5}`, true); code != 403 {
		t.Fatalf("remote settings: %d", code)
	}

	// bad input
	for _, body := range []string{
		`{"name":"Bad Name","base_url":"` + prov.URL + `/v1","model":"m"}`,
		`{"name":"mine","base_url":"ftp://x","model":"m"}`,
		`{"name":"mine","base_url":"` + prov.URL + `/v1"}`,
		`{"name":"mine","base_url":"` + prov.URL + `/v1","model":"m","input_usd":-1}`,
	} {
		if code, _ := setupCall(t, s.addProvider, "POST", "/setup/providers", body, false); code != 400 {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}

	body := `{"name":"mine","base_url":"` + prov.URL + `/v1/","key":"bad-key","model":"mine-large","input_usd":0.5,"output_usd":1.5,"use_first":true}`
	if code, got := setupCall(t, s.addProvider, "POST", "/setup/providers", body, false); code != 201 {
		t.Fatalf("add provider: %d %v", code, got)
	}
	if code, _ := setupCall(t, s.addProvider, "POST", "/setup/providers", body, false); code != 409 {
		t.Fatalf("duplicate provider: %d", code)
	}
	if cfg.Providers["mine"].BaseURL != prov.URL+"/v1" || cfg.Models["mine"].ID != "mine-large" || cfg.Tiers["standard"][0] != "mine" {
		t.Fatalf("config not updated: %+v %+v %v", cfg.Providers["mine"], cfg.Models["mine"], cfg.Tiers["standard"])
	}
	saved, err := config.LoadFile(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if saved.Models["mine"].Price.Output != 1.5 || saved.Tiers["fast"][0] != "mine" {
		t.Fatalf("config file not saved: %+v %v", saved.Models["mine"], saved.Tiers["fast"])
	}
	if data, _ := os.ReadFile(cfg.Path()); strings.Contains(string(data), "bad-key") {
		t.Fatal("the key was written to the config file")
	}

	// the stored key is refused, then replaced and accepted
	code, got = setupCall(t, s.testProvider, "POST", "/", "", false, "name", "mine")
	if code != 200 || got["ok"] != false || !strings.Contains(got["error"].(string), "refused") {
		t.Fatalf("test with a bad key: %d %v", code, got)
	}
	if code, _ := setupCall(t, s.setProviderKey, "PUT", "/", `{"key":"  good-key "}`, false, "name", "mine"); code != 200 {
		t.Fatalf("set key: %d", code)
	}
	if code, got = setupCall(t, s.testProvider, "POST", "/", "", false, "name", "mine"); got["ok"] != true || gotAuth != "Bearer good-key" {
		t.Fatalf("test with a good key: %d %v (auth %q)", code, got, gotAuth)
	}
	if code, _ := setupCall(t, s.setProviderKey, "PUT", "/", `{"key":"x"}`, false, "name", "nope"); code != 404 {
		t.Fatalf("key for an unknown provider: %d", code)
	}
	if code, _ := setupCall(t, s.setProviderKey, "PUT", "/", `{"key":"x"}`, true, "name", "mine"); code != 403 {
		t.Fatalf("remote key: %d", code)
	}

	// the key is never returned; the provider shows as ready
	code, got = setupCall(t, s.getSetup, "GET", "/setup", "", false)
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "good-key") {
		t.Fatal("setup leaks the key")
	}
	if got["needs_setup"] != false {
		t.Fatalf("still needs setup: %s", raw)
	}
	ready := false
	for _, p := range got["providers"].([]any) {
		if m := p.(map[string]any); m["name"] == "mine" {
			ready = m["ready"] == true && m["source"] == "vault"
		}
	}
	if !ready {
		t.Fatalf("provider not ready: %s", raw)
	}

	if code, _ := setupCall(t, s.removeProviderKey, "DELETE", "/", "", false, "name", "mine"); code != 200 {
		t.Fatalf("remove key: %d", code)
	}
	if code, _ := setupCall(t, s.removeProviderKey, "DELETE", "/", "", false, "name", "mine"); code != 404 {
		t.Fatalf("remove a missing key: %d", code)
	}

	// agent settings
	if code, got := setupCall(t, s.updateSettings, "PATCH", "/", `{"default_mode":"cheap","permission":"ask","budget_per_task_usd":2,"max_steps":40,"auto_verify":false}`, false); code != 200 {
		t.Fatalf("settings: %d %v", code, got)
	}
	if cfg.DefaultMode != "cheap" || cfg.Policy.Permission != "ask" || cfg.Budget.PerTaskUSD != 2 || cfg.Agent.MaxSteps != 40 || cfg.Agent.AutoVerify {
		t.Fatalf("settings not applied: %+v %+v %+v", cfg.DefaultMode, cfg.Policy.Permission, cfg.Agent)
	}
	for _, bad := range []string{`{"default_mode":"turbo"}`, `{"permission":"root"}`, `{"budget_daily_usd":-1}`, `{"max_steps":0}`} {
		if code, _ := setupCall(t, s.updateSettings, "PATCH", "/", bad, false); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if cfg.DefaultMode != "cheap" || cfg.Agent.MaxSteps != 40 {
		t.Fatal("a refused change was applied")
	}
	if saved, _ := config.LoadFile(cfg.Path()); saved.Policy.Permission != "ask" {
		t.Fatalf("settings not saved: %q", saved.Policy.Permission)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.20:11434":          "http://192.168.1.20:11434/v1",
		" 10.0.0.5 ":                  "http://10.0.0.5/v1",
		"gpu-box:8000/":               "http://gpu-box:8000/v1",
		"https://api.example.com/v1/": "https://api.example.com/v1",
		"http://[::1]:1234/api/v1":    "http://[::1]:1234/api/v1",
	} {
		if got, err := normalizeBaseURL(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://x", "http://user:pw@host", "http://host/v1?x=1", "http://"} {
		if got, err := normalizeBaseURL(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

// A model server on another computer is added by its address alone: Kite
// finds its models, and a server without a key needs none.
func TestAddServerByAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"object":"list","data":[{"id":"qwen3-coder:30b"},{"id":"llama3.3:70b"}]}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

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

	code, got := setupCall(t, s.discoverModels, "POST", "/", `{"base_url":"`+addr+`"}`, false)
	ms, _ := got["models"].([]any)
	if code != 200 || got["ok"] != true || got["base_url"] != srv.URL+"/v1" || len(ms) != 2 || ms[0] != "llama3.3:70b" {
		t.Fatalf("discover: %d %v", code, got)
	}
	if code, _ := setupCall(t, s.discoverModels, "POST", "/", `{"base_url":"`+addr+`"}`, true); code != 403 {
		t.Fatalf("remote discover: %d", code)
	}
	_, got = setupCall(t, s.discoverModels, "POST", "/", `{"base_url":"127.0.0.1:1"}`, false)
	if got["ok"] != false || !strings.Contains(got["error"].(string), "cannot reach") {
		t.Fatalf("discover a closed port: %v", got)
	}

	body := `{"name":"gpu-box","base_url":"` + addr + `","model":"qwen3-coder:30b"}`
	if code, got := setupCall(t, s.addProvider, "POST", "/", body, false); code != 201 {
		t.Fatalf("add: %d %v", code, got)
	}
	p := cfg.Providers["gpu-box"]
	if p.BaseURL != srv.URL+"/v1" || !p.Local || cfg.Tiers["local"][0] != "gpu-box" {
		t.Fatalf("added: %+v local tier %v", p, cfg.Tiers["local"])
	}
	if !vault.NewCredentials(cfg, s.deps.Vault).Has("gpu-box") {
		t.Fatal("a keyless server is not usable")
	}

	// a refused config leaves the running one as it was
	before := len(cfg.Providers)
	if code, _ := setupCall(t, s.addProvider, "POST", "/", `{"name":"other","base_url":"`+addr+`","model":"m","context_window":-5,"output_usd":-1}`, false); code != 400 {
		t.Fatalf("bad add: %d", code)
	}
	if len(cfg.Providers) != before {
		t.Fatal("a refused provider was kept")
	}
}

func TestDeleteSessionHTTP(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: dir})
	if err := st.CreateSession(context.Background(), &store.Session{ID: "ses_x", Workspace: dir}); err != nil {
		t.Fatal(err)
	}
	if code, _ := setupCall(t, s.deleteSession, "DELETE", "/", "", false, "id", "ses_x"); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := setupCall(t, s.deleteSession, "DELETE", "/", "", false, "id", "ses_x"); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}
