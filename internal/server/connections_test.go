package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// The connections API: anyone with a key may see what is connected, without
// any credential in the answer; only the machine itself may add, test or
// remove; a browser sign-in is finished only with the state issued for it.
func TestConnectionsAPI(t *testing.T) {
	const token = "tok_live_a1b2c3d4e5f6a7b8"
	mux := http.NewServeMux()
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "Bearer "+token && a != "Bearer oauth-token-123456" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `{"login":"ann"}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "c0de" || r.Form.Get("code_verifier") == "" || r.Form.Get("client_secret") != "client-secret-xyz" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		fmt.Fprint(w, `{"access_token":"oauth-token-123456","refresh_token":"refresh-token-654321","expires_in":3600}`)
	})
	api := httptest.NewServer(mux)
	defer api.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	if err := os.MkdirAll(connect.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	def := "name: desk\ntitle: Desk\nbase_url: " + api.URL + "\nvars: [{name: region, default: eu}]\nauth: {type: bearer, help: Make a token.}\ntest: /me\n" +
		"oauth: {authorize_url: 'https://login.example.com/authorize', token_url: '" + api.URL + "/token'}\n" +
		"operations:\n  - {name: me, description: Me., path: /me}\n  - {name: wipe, description: Wipe., method: DELETE, path: /all, destructive: true}\n"
	if err := os.WriteFile(filepath.Join(connect.Dir(dir), "desk.yaml"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	v := vault.Open(dir)
	cfg := config.Default()
	off := false
	cfg.Updates.Check = &off
	s := New(agent.Deps{Config: cfg, Store: st, Vault: v, KiteDir: dir})
	h := s.Handler()
	_, key, _ := st.CreateAPIKey(context.Background(), "test")
	const local, remote = "127.0.0.1:50000", "203.0.113.9:50000"
	do := func(method, path, from string, body any) (int, string) {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Host = "127.0.0.1:7878"
		if !strings.HasPrefix(path, "/oauth/") {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		req.RemoteAddr = from
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var compact bytes.Buffer
		if json.Compact(&compact, rec.Body.Bytes()) == nil {
			return rec.Code, compact.String()
		}
		return rec.Code, rec.Body.String()
	}

	code, body := do("GET", "/connections", remote, nil)
	if code != 200 || !strings.Contains(body, `"name":"github"`) || !strings.Contains(body, `"name":"desk"`) || !strings.Contains(body, `"local":false`) {
		t.Fatalf("list: %d %s", code, body[:min(len(body), 300)])
	}
	if code, body := do("GET", "/connections/providers/desk", remote, nil); code != 200 || !strings.Contains(body, `"kind":"destroy"`) || !strings.Contains(body, `"kind":"read"`) {
		t.Fatalf("provider: %d %s", code, body)
	}
	add := map[string]any{"provider": "desk", "token": token}
	if code, _ := do("POST", "/connections", remote, add); code != 403 {
		t.Fatalf("a remote client added a connection: %d", code)
	}
	if code, body := do("POST", "/connections", local, map[string]any{"provider": "desk", "token": "wrong"}); code != 400 || !strings.Contains(body, "nothing was saved") {
		t.Fatalf("a wrong token: %d %s", code, body)
	}
	if code, body := do("POST", "/connections", local, map[string]any{"provider": "desk", "token": token, "vars": map[string]string{"region": "a/b"}}); code != 400 {
		t.Fatalf("a bad setting: %d %s", code, body)
	}
	if code, body := do("POST", "/connections", local, add); code != 200 || !strings.Contains(body, `"tools":3`) {
		t.Fatalf("add: %d %s", code, body)
	}
	code, body = do("GET", "/connections", remote, nil)
	if code != 200 || !strings.Contains(body, `"connections":[{"name":"desk","provider":"desk","title":"Desk","tools":3,"auth":"token"`) {
		t.Fatalf("list after add: %d %s", code, body[:min(len(body), 300)])
	}
	if strings.Contains(body, token) {
		t.Fatal("the list shows the token")
	}
	if code, _ := do("POST", "/connections/desk/test", remote, nil); code != 403 {
		t.Fatalf("remote test: %d", code)
	}
	if code, body := do("POST", "/connections/desk/test", local, nil); code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("test: %d %s", code, body)
	}
	if code, _ := do("DELETE", "/connections/desk", remote, nil); code != 403 {
		t.Fatalf("remote delete: %d", code)
	}
	if code, _ := do("DELETE", "/connections/desk", local, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := do("DELETE", "/connections/desk", local, nil); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}

	// browser sign-in
	code, body = do("POST", "/connections", local, map[string]any{"provider": "desk", "name": "work", "client_id": "cid", "client_secret": "client-secret-xyz"})
	if code != 202 {
		t.Fatalf("start sign-in: %d %s", code, body)
	}
	var started struct {
		SignIn   string `json:"sign_in"`
		Redirect string `json:"redirect"`
	}
	_ = json.Unmarshal([]byte(body), &started)
	u, _ := url.Parse(started.SignIn)
	state := u.Query().Get("state")
	if started.Redirect != "http://127.0.0.1:7878/oauth/callback" || u.Query().Get("redirect_uri") != started.Redirect || state == "" || strings.Contains(body, "client-secret-xyz") {
		t.Fatalf("sign-in: %s", body)
	}
	if code, _ := do("GET", "/oauth/callback?code=c0de&state=guess", local, nil); code != 400 {
		t.Fatalf("a guessed state: %d", code)
	}
	if code, _ := do("GET", "/oauth/callback?code=c0de&state="+url.QueryEscape(state), remote, nil); code != 403 {
		t.Fatalf("a remote callback: %d", code)
	}
	if code, page := do("GET", "/oauth/callback?code=c0de&state="+url.QueryEscape(state), local, nil); code != 200 || !strings.Contains(page, "Connected work") || strings.Contains(page, "oauth-token") {
		t.Fatalf("callback: %d %s", code, page)
	}
	if code, _ := do("GET", "/oauth/callback?code=c0de&state="+url.QueryEscape(state), local, nil); code != 400 {
		t.Fatalf("the same state twice: %d", code)
	}
	conn, err := connect.NewStore(v).Get("work")
	if err != nil || conn.Token != "oauth-token-123456" || conn.Refresh == "" {
		t.Fatalf("stored: %+v %v", conn, err)
	}
	_, body = do("GET", "/connections", remote, nil)
	if !strings.Contains(body, `"auth":"oauth"`) || !strings.Contains(body, `"renews":true`) || strings.Contains(body, "oauth-token") || strings.Contains(body, "refresh-token") || strings.Contains(body, "client-secret") {
		t.Fatalf("list after sign-in leaks or lacks state: %s", body[:min(len(body), 400)])
	}

	// a locked vault shows nothing and accepts nothing
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	v.Forget()
	t.Setenv("KITE_PASSPHRASE", "")
	if code, body := do("GET", "/connections", local, nil); code != 200 || !strings.Contains(body, `"locked":true`) || strings.Contains(body, `"name":"work"`) {
		t.Fatalf("locked list: %d %s", code, body[:min(len(body), 200)])
	}
	if code, _ := do("POST", "/connections", local, add); code != 423 {
		t.Fatalf("add while locked: %d", code)
	}
}
