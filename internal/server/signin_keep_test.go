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

// A sign-in with a password outlives a restart of the server, the account
// can change its own password, and that ends its other sign-ins.
func TestSignInSurvivesRestartAndPasswordChange(t *testing.T) {
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	path := filepath.Join(t.TempDir(), "kite.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	k, _, err := st.CreateAPIKeyIn(ctx, "", "user:ann@example.com", store.PasswordOwner, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPassword(ctx, k.ID, "ann@example.com", "correct horse battery"); err != nil {
		t.Fatal(err)
	}

	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	h := s.Handler()
	call := func(method, path, bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	login := func(password string) string {
		rec := call("POST", "/auth/password/login", "", `{"email":"ann@example.com","password":"`+password+`"}`)
		var out struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Token
	}
	first, second := login("correct horse battery"), login("correct horse battery")
	if first == "" || second == "" || first == second {
		t.Fatal("two sign-ins did not give two tokens")
	}

	// a new server over the same store: both sign-ins still hold
	s.Shutdown()
	s = New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h = s.Handler()
	for _, tok := range []string{first, second} {
		if rec := call("GET", "/sessions", tok, ""); rec.Code != 200 {
			t.Fatalf("a sign-in did not survive the restart: %d %s", rec.Code, rec.Body)
		}
	}

	// the dashboard learns whose account a token is; nobody else does
	var info struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	_ = json.Unmarshal(call("GET", "/auth/password", first, "").Body.Bytes(), &info)
	if info.Email != "ann@example.com" || info.Role != store.RoleOperator {
		t.Fatalf("account: %+v", info)
	}
	if body := call("GET", "/auth/password", "", "").Body.String(); strings.Contains(body, "ann@") {
		t.Fatalf("an account's email is told to anyone: %s", body)
	}

	// changing the password needs a sign-in and the current password
	if rec := call("POST", "/auth/password/change", "", `{"current":"correct horse battery","new":"another long password"}`); rec.Code != 401 {
		t.Fatalf("without a sign-in: %d", rec.Code)
	}
	if rec := call("POST", "/auth/password/change", first, `{"current":"wrong","new":"another long password"}`); rec.Code != 403 {
		t.Fatalf("with a wrong current password: %d", rec.Code)
	}
	if rec := call("POST", "/auth/password/change", first, `{"current":"correct horse battery","new":"short"}`); rec.Code != 400 {
		t.Fatalf("a short new password: %d", rec.Code)
	}
	if rec := call("POST", "/auth/password/change", first, `{"current":"correct horse battery","new":"another long password"}`); rec.Code != 200 {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/sessions", first, ""); rec.Code != 200 {
		t.Fatalf("the sign-in that changed the password ended: %d", rec.Code)
	}
	if rec := call("GET", "/sessions", second, ""); rec.Code != 401 {
		t.Fatalf("the other sign-in still works after the change: %d", rec.Code)
	}
	if login("correct horse battery") != "" {
		t.Fatal("the old password still signs in")
	}
	if login("another long password") == "" {
		t.Fatal("the new password does not sign in")
	}

	// signing out ends a stored sign-in
	if rec := call("POST", "/auth/oidc/signout", first, ""); rec.Code != 200 {
		t.Fatalf("sign-out: %d", rec.Code)
	}
	if rec := call("GET", "/sessions", first, ""); rec.Code != 401 {
		t.Fatalf("a signed-out token still works: %d", rec.Code)
	}

	// on a server without machines, a session says so
	sess := &store.Session{Workspace: t.TempDir(), APIKeyID: k.ID}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	rec := call("GET", "/sessions/"+sess.ID+"/machine", login("another long password"), "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"own": false`) {
		t.Fatalf("machine: %d %s", rec.Code, rec.Body)
	}
	// and has no machine to steer or to list
	tok := login("another long password")
	if rec := call("POST", "/sessions/"+sess.ID+"/machine", tok, `{"action":"sleep"}`); rec.Code != 409 {
		t.Fatalf("machine action without machines: %d %s", rec.Code, rec.Body)
	}
	// the list of machines is for an admin; ann is an operator
	if rec := call("GET", "/machines", tok, ""); rec.Code != 403 {
		t.Fatalf("an operator listed the machines: %d", rec.Code)
	}
}
