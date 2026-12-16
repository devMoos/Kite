package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestSignInWithAPassword(t *testing.T) {
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()

	call := func(method, path, bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	enabled := func() bool {
		var info struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(call("GET", "/auth/password", "", "").Body.Bytes(), &info)
		return info.Enabled
	}
	if enabled() {
		t.Fatal("password sign-in is offered with no account")
	}

	k, _, err := st.CreateAPIKeyIn(ctx, "", "user:ann@example.com", store.PasswordOwner, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPassword(ctx, k.ID, "Ann@Example.com", "short"); err == nil {
		t.Fatal("a short password was accepted")
	}
	if err := st.SetPassword(ctx, k.ID, "Ann@Example.com", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if !enabled() {
		t.Fatal("password sign-in is not offered")
	}

	// wrong password, unknown account: the same answer
	for _, body := range []string{`{"email":"ann@example.com","password":"wrong wrong wrong"}`, `{"email":"nobody@example.com","password":"correct horse battery"}`} {
		rec := call("POST", "/auth/password/login", "", body)
		if rec.Code != 401 || !strings.Contains(rec.Body.String(), "wrong email or password") {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}

	rec := call("POST", "/auth/password/login", "", `{"email":" ANN@example.com ","password":"correct horse battery"}`)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || !strings.HasPrefix(out.Token, "kses_") {
		t.Fatalf("sign-in: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/sessions", out.Token, ""); rec.Code != 200 {
		t.Fatalf("the signed-in account cannot list its sessions: %d %s", rec.Code, rec.Body)
	}
	// an operator, as the account was made
	if rec := call("GET", "/keys", out.Token, ""); rec.Code == 200 && strings.Contains(rec.Body.String(), `"prefix"`) && !strings.Contains(rec.Body.String(), k.ID) {
		t.Fatalf("the account sees other keys: %s", rec.Body)
	}

	// both the refusals and the sign-in are in the audit log
	recs, err := st.ListAudit(ctx, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var allow, deny int
	for _, a := range recs {
		if a.Tool == "sign_in" && a.DecidedBy == store.PasswordOwner {
			if a.Decision == "allow" {
				allow++
			} else {
				deny++
			}
		}
	}
	if allow != 1 || deny != 2 {
		t.Fatalf("audit: %d allowed, %d refused", allow, deny)
	}

	// signing out ends the token
	if rec := call("POST", "/auth/oidc/signout", out.Token, ""); rec.Code != 200 {
		t.Fatalf("sign-out: %d", rec.Code)
	}
	if rec := call("GET", "/sessions", out.Token, ""); rec.Code != 401 {
		t.Fatalf("a signed-out token still works: %d", rec.Code)
	}

	// a blocked account cannot sign in
	if _, err := st.RevokeAPIKey(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if rec := call("POST", "/auth/password/login", "", `{"email":"ann@example.com","password":"correct horse battery"}`); rec.Code != 401 {
		t.Fatalf("a blocked account signed in: %d", rec.Code)
	}
	if enabled() {
		t.Fatal("password sign-in is offered with only a blocked account")
	}
}
