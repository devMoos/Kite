package server

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestSecretsAPIIsLocalOnlyAndNeverReturnsValues(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	v := vault.Open(dir)
	cfg := config.Default()
	off := false
	cfg.Updates.Check = &off
	cfg.Server.WorkspaceRoots = []string{os.TempDir()} // tests work in temp directories
	s := New(agent.Deps{Config: cfg, Store: st, Vault: v, KiteDir: dir})
	h := s.Handler()
	_, token, _ := st.CreateAPIKey(context.Background(), "test")
	do := func(method, path, remote string, hdr map[string]string, body any) (int, string) {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		req.RemoteAddr = remote
		for k, val := range hdr {
			req.Header.Set(k, val)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	const local, remote = "127.0.0.1:50000", "203.0.113.9:50000"
	const value = "s3cret-value-abcdef"

	if code, _ := do("PUT", "/secrets/api_token", remote, nil, map[string]string{"value": value}); code != 403 {
		t.Fatalf("remote write: %d", code)
	}
	if code, _ := do("PUT", "/secrets/api_token", local, map[string]string{"X-Forwarded-For": "203.0.113.9"}, map[string]string{"value": value}); code != 403 {
		t.Fatalf("proxied write: %d", code)
	}
	if code, _ := do("PUT", "/secrets/bad%20name", local, nil, map[string]string{"value": value}); code == 200 {
		t.Fatal("bad name accepted")
	}
	if code, body := do("PUT", "/secrets/api_token", local, nil, map[string]string{"value": value}); code != 200 {
		t.Fatalf("local write: %d %s", code, body)
	}
	if got, ok, _ := v.Get("api_token"); !ok || got != value {
		t.Fatalf("vault holds %q", got)
	}
	_ = st.RecordSecretUse(context.Background(), "api_token", "ses_1", "http_request", "api.example.com")

	// listing works from anywhere with a key, and never carries a value
	code, body := do("GET", "/secrets", remote, nil, nil)
	if code != 200 || strings.Contains(body, value) || !strings.Contains(body, `"api_token"`) || !strings.Contains(body, "api.example.com") || !strings.Contains(body, `"local": false`) {
		t.Fatalf("list: %d %s", code, body)
	}
	for _, p := range []string{"/secrets/api_token", "/secrets/api_token/value"} {
		if code, body := do("GET", p, local, nil, nil); code == 200 && strings.Contains(body, value) {
			t.Fatalf("GET %s returned the value", p)
		}
	}

	// passphrase lock: a fresh process sees a locked vault until it is unlocked locally
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	v.Forget()
	if code, body := do("GET", "/secrets", local, nil, nil); code != 200 || !strings.Contains(body, `"locked": true`) || strings.Contains(body, "api_token") {
		t.Fatalf("locked list: %d %s", code, body)
	}
	if code, _ := do("PUT", "/secrets/other", local, nil, map[string]string{"value": value}); code != 423 {
		t.Fatalf("write while locked: %d", code)
	}
	if code, _ := do("POST", "/secrets/unlock", remote, nil, map[string]string{"passphrase": "correct horse"}); code != 403 {
		t.Fatalf("remote unlock: %d", code)
	}
	if code, _ := do("POST", "/secrets/unlock", local, nil, map[string]string{"passphrase": "wrong"}); code != 403 {
		t.Fatalf("wrong passphrase: %d", code)
	}
	if code, _ := do("POST", "/secrets/unlock", local, nil, map[string]string{"passphrase": "correct horse"}); code != 200 {
		t.Fatalf("unlock: %d", code)
	}
	if code, _ := do("DELETE", "/secrets/api_token", remote, nil, nil); code != 403 {
		t.Fatalf("remote delete: %d", code)
	}
	if code, _ := do("DELETE", "/secrets/api_token", local, nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if _, ok, _ := v.Get("api_token"); ok {
		t.Fatal("secret still there")
	}
}
