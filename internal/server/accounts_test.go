package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

type accountsFixture struct {
	t    *testing.T
	st   *store.Store
	db   string // the store's file
	call func(method, path, bearer, body string) *httptest.ResponseRecorder
}

func newAccounts(t *testing.T) *accountsFixture {
	t.Helper()
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	db := filepath.Join(t.TempDir(), "kite.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	t.Cleanup(s.Shutdown)
	h := s.Handler()
	return &accountsFixture{t: t, st: st, db: db, call: func(method, path, bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/140.0 Safari/537.36")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}}
}

// account makes an account on the server, as `kite users add` does, and
// signs it in.
func (f *accountsFixture) account(email, role string) (id, token string) {
	f.t.Helper()
	ctx := context.Background()
	k, _, err := f.st.CreateAPIKeyIn(ctx, "", "user:"+email, store.PasswordOwner, role)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.SetPassword(ctx, k.ID, email, "correct horse battery"); err != nil {
		f.t.Fatal(err)
	}
	return k.ID, f.signIn(email, "correct horse battery")
}

func (f *accountsFixture) signIn(email, password string) string {
	f.t.Helper()
	rec := f.call("POST", "/auth/password/login", "", `{"email":"`+email+`","password":"`+password+`"}`)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out.Token == "" {
		f.t.Fatalf("sign-in of %s: %d %s", email, rec.Code, rec.Body)
	}
	return out.Token
}

func decode(t *testing.T, rec *httptest.ResponseRecorder, into any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
}

type madeLink struct {
	ID    string `json:"id"`
	Token string `json:"token"`
	Path  string `json:"path"`
}

func TestAnInvitationMakesOneAccount(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)

	rec := f.call("POST", "/users/invite", admin, `{"email":"Bob@Example.com","role":"viewer"}`)
	var link madeLink
	decode(t, rec, &link)
	if rec.Code != 200 || !strings.HasPrefix(link.Token, "kinv_") || link.Path != "/#invite="+link.Token {
		t.Fatalf("invite: %d %s", rec.Code, rec.Body)
	}

	// the page that opens the link learns whom it is for, and no more
	var info struct {
		Kind, Email, Role string
	}
	rec = f.call("GET", "/auth/invite?token="+link.Token, "", "")
	decode(t, rec, &info)
	if rec.Code != 200 || info.Kind != "invite" || info.Email != "bob@example.com" || info.Role != "viewer" {
		t.Fatalf("invite info: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/auth/invite?token=kinv_nothing", "", ""); rec.Code != 404 {
		t.Fatalf("an unknown link: %d", rec.Code)
	}

	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","password":"short"}`); rec.Code != 400 {
		t.Fatalf("a short password: %d %s", rec.Code, rec.Body)
	}
	// the invitation says who it is for: another address in the request does not change that
	rec = f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"mallory@example.com","password":"a long enough password"}`)
	var made struct {
		Token, Email, Role string
	}
	decode(t, rec, &made)
	if rec.Code != 200 || made.Email != "bob@example.com" || made.Role != "viewer" || !strings.HasPrefix(made.Token, "kses_") {
		t.Fatalf("signup: %d %s", rec.Code, rec.Body)
	}
	// the new account is signed in, as a viewer
	if rec := f.call("GET", "/sessions", made.Token, ""); rec.Code != 200 {
		t.Fatalf("the new account reads: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("POST", "/users/invite", made.Token, `{"role":"admin"}`); rec.Code != 403 {
		t.Fatalf("a viewer invited an admin: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/users", made.Token, ""); rec.Code != 403 {
		t.Fatalf("a viewer listed the accounts: %d", rec.Code)
	}
	// the link is spent
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","password":"a long enough password"}`); rec.Code != 404 {
		t.Fatalf("the link worked twice: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/auth/invite?token="+link.Token, "", ""); rec.Code != 404 {
		t.Fatalf("a spent link still answers: %d", rec.Code)
	}
	f.signIn("bob@example.com", "a long enough password")

	// someone who has an account is not invited again
	if rec := f.call("POST", "/users/invite", admin, `{"email":"bob@example.com"}`); rec.Code != 409 {
		t.Fatalf("an invitation for an existing account: %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Users []struct {
			Email, Role string
			You         bool
			Signins     int
		}
		Invites []store.Invite
	}
	decode(t, f.call("GET", "/users", admin, ""), &list)
	if len(list.Users) != 2 || list.Users[0].Email != "ann@example.com" || !list.Users[0].You || list.Users[1].Role != "viewer" || list.Users[1].Signins != 2 || len(list.Invites) != 0 {
		t.Fatalf("users: %+v", list)
	}
}

func TestAnOpenInvitationTakesTheAddressOfWhoeverUsesIt(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)
	var link madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{}`), &link)
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"not an address","password":"a long enough password"}`); rec.Code != 400 {
		t.Fatalf("a bad address: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"ann@example.com","password":"a long enough password"}`); rec.Code != 409 {
		t.Fatalf("an address that has an account: %d %s", rec.Code, rec.Body)
	}
	// neither refusal spent the link
	var made struct{ Role string }
	rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":" Cy@Example.com ","password":"a long enough password"}`)
	decode(t, rec, &made)
	if rec.Code != 200 || made.Role != store.RoleOperator {
		t.Fatalf("signup: %d %s", rec.Code, rec.Body)
	}
	f.signIn("cy@example.com", "a long enough password")
}

// Of requests that arrive together with one invitation, one makes an account.
func TestAnInvitationUsedAtOnceMakesOneAccount(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)
	var link madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{}`), &link)
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"p`+string(rune('a'+i))+`@example.com","password":"a long enough password"}`).Code
		}(i)
	}
	wg.Wait()
	won := 0
	for _, c := range codes {
		if c == 200 {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("%d accounts from one invitation: %v", won, codes)
	}
}

func TestAResetLinkSetsANewPasswordAndEndsTheSignIns(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)
	bob, bobToken := f.account("bob@example.com", store.RoleOperator)

	var first, link madeLink
	decode(t, f.call("POST", "/users/"+bob+"/reset", admin, ""), &first)
	rec := f.call("POST", "/users/"+bob+"/reset", admin, "")
	decode(t, rec, &link)
	if rec.Code != 200 || link.Path != "/#reset="+link.Token {
		t.Fatalf("reset link: %d %s", rec.Code, rec.Body)
	}
	// a newer link replaces the older one
	if rec := f.call("GET", "/auth/invite?token="+first.Token, "", ""); rec.Code != 404 {
		t.Fatalf("the replaced link still answers: %d", rec.Code)
	}
	// a reset link does not make accounts, and an invitation does not reset
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"x@example.com","password":"a long enough password"}`); rec.Code != 404 {
		t.Fatalf("a reset link made an account: %d", rec.Code)
	}
	rec = f.call("POST", "/auth/reset", "", `{"token":"`+link.Token+`","password":"the brand new password"}`)
	var out struct{ Token, Email string }
	decode(t, rec, &out)
	if rec.Code != 200 || out.Email != "bob@example.com" || out.Token == "" {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/sessions", bobToken, ""); rec.Code != 401 {
		t.Fatalf("the sign-in from before the reset still works: %d", rec.Code)
	}
	if rec := f.call("GET", "/sessions", out.Token, ""); rec.Code != 200 {
		t.Fatalf("the sign-in the reset gave: %d", rec.Code)
	}
	if rec := f.call("POST", "/auth/password/login", "", `{"email":"bob@example.com","password":"correct horse battery"}`); rec.Code != 401 {
		t.Fatalf("the old password still works: %d", rec.Code)
	}
	if rec := f.call("POST", "/auth/reset", "", `{"token":"`+link.Token+`","password":"yet another password"}`); rec.Code != 404 {
		t.Fatalf("the reset link worked twice: %d", rec.Code)
	}
}

func TestAnAccountSeesAndEndsItsSignIns(t *testing.T) {
	f := newAccounts(t)
	_, here := f.account("ann@example.com", store.RoleViewer)
	there := f.signIn("ann@example.com", "correct horse battery")
	_, other := f.account("bob@example.com", store.RoleAdmin)

	var list struct {
		Signins []store.SigninInfo
	}
	decode(t, f.call("GET", "/auth/signins", here, ""), &list)
	if len(list.Signins) != 2 {
		t.Fatalf("sign-ins: %+v", list)
	}
	var elsewhere string
	current := 0
	for _, si := range list.Signins {
		if si.Device != "Chrome on Windows" || si.Created.IsZero() {
			t.Errorf("sign-in %+v", si)
		}
		if si.Current {
			current++
		} else {
			elsewhere = si.ID
		}
	}
	if current != 1 || elsewhere == "" {
		t.Fatalf("which one is this device: %+v", list.Signins)
	}
	// nobody ends another account's sign-in, admin or not
	if rec := f.call("DELETE", "/auth/signins/"+elsewhere, other, ""); rec.Code != 404 {
		t.Fatalf("another account ended it: %d", rec.Code)
	}
	// a viewer can, for itself
	if rec := f.call("DELETE", "/auth/signins/"+elsewhere, here, ""); rec.Code != 200 {
		t.Fatalf("ending a sign-in: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/sessions", there, ""); rec.Code != 401 {
		t.Fatalf("the ended sign-in still works: %d", rec.Code)
	}
	if rec := f.call("GET", "/sessions", here, ""); rec.Code != 200 {
		t.Fatalf("this sign-in ended too: %d", rec.Code)
	}
	if rec := f.call("GET", "/auth/signins", "", ""); rec.Code != 401 {
		t.Fatalf("without a sign-in: %d", rec.Code)
	}
}

func TestManagingAccounts(t *testing.T) {
	f := newAccounts(t)
	ann, admin := f.account("ann@example.com", store.RoleAdmin)
	bob, bobToken := f.account("bob@example.com", store.RoleOperator)

	// the only admin stays an admin and stays
	if rec := f.call("POST", "/users/"+ann+"/role", admin, `{"role":"viewer"}`); rec.Code != 409 {
		t.Fatalf("the last admin was demoted: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("DELETE", "/users/"+ann, admin, ""); rec.Code != 409 {
		t.Fatalf("an admin removed itself: %d", rec.Code)
	}
	if rec := f.call("POST", "/users/"+bob+"/role", bobToken, `{"role":"admin"}`); rec.Code != 403 {
		t.Fatalf("an operator promoted itself: %d", rec.Code)
	}
	if rec := f.call("POST", "/users/"+bob+"/role", admin, `{"role":"owner"}`); rec.Code != 400 {
		t.Fatalf("an unknown role: %d", rec.Code)
	}
	if rec := f.call("POST", "/users/"+bob+"/role", admin, `{"role":"viewer"}`); rec.Code != 200 {
		t.Fatalf("role: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("POST", "/sessions", bobToken, `{}`); rec.Code != 403 {
		t.Fatalf("the demoted account still starts tasks: %d", rec.Code)
	}

	// an invitation can be taken back
	var link madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{"role":"admin","hours":1}`), &link)
	if rec := f.call("POST", "/users/invite", admin, `{"hours":100000}`); rec.Code != 400 {
		t.Fatalf("an invitation without an end: %d", rec.Code)
	}
	if rec := f.call("DELETE", "/users/invites/"+link.ID, admin, ""); rec.Code != 200 {
		t.Fatalf("withdraw: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","email":"x@example.com","password":"a long enough password"}`); rec.Code != 404 {
		t.Fatalf("a withdrawn invitation made an account: %d", rec.Code)
	}

	// a removed account is signed out and cannot sign in, and its address is free again
	if rec := f.call("DELETE", "/users/"+bob, admin, ""); rec.Code != 200 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec := f.call("GET", "/sessions", bobToken, ""); rec.Code != 401 {
		t.Fatalf("the removed account is still signed in: %d", rec.Code)
	}
	if rec := f.call("POST", "/auth/password/login", "", `{"email":"bob@example.com","password":"correct horse battery"}`); rec.Code != 401 {
		t.Fatalf("the removed account signed in: %d", rec.Code)
	}
	decode(t, f.call("POST", "/users/invite", admin, `{"email":"bob@example.com"}`), &link)
	if rec := f.call("POST", "/auth/signup", "", `{"token":"`+link.Token+`","password":"a long enough password"}`); rec.Code != 200 {
		t.Fatalf("the address of a removed account: %d %s", rec.Code, rec.Body)
	}

	// a key that another key made over the API manages no accounts; a key made on the server does
	ctx := context.Background()
	_, serverKey, _ := f.st.CreateAPIKey(ctx, "ops")
	if rec := f.call("GET", "/users", serverKey, ""); rec.Code != 200 {
		t.Fatalf("a key made on the server: %d %s", rec.Code, rec.Body)
	}
	_, made, _ := f.st.CreateAPIKeyIn(ctx, "", "made over the API", "key_someone", store.RoleAdmin)
	if rec := f.call("GET", "/users", made, ""); rec.Code != 403 {
		t.Fatalf("a key made over the API: %d", rec.Code)
	}
}

func TestDeviceLabel(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0.0.0": "Edge on Windows",
		"Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 Chrome/140.0 Mobile Safari/537.36 KiteAndroid/0.3":                 "Kite app on Android",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1":           "Safari on iOS",
		"Mozilla/5.0 (X11; Linux x86_64; rv:130.0) Gecko/20100101 Firefox/130.0":                                                        "Firefox on Linux",
		"curl/8.5.0": "A program",
		"":           "",
	} {
		if got := deviceLabel(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

func TestInviteTokenTravelsInTheBody(t *testing.T) {
	f := newAccounts(t)
	_, admin := f.account("ann@example.com", store.RoleAdmin)
	var link madeLink
	decode(t, f.call("POST", "/users/invite", admin, `{"email":"bob@example.com","role":"viewer"}`), &link)

	if rec := f.call("POST", "/auth/invite", "", `{"token":"`+link.Token+`"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "bob@example.com") {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body)
	}
	rec := f.call("GET", "/auth/invite?token="+link.Token, "", "")
	if rec.Code != 200 || rec.Header().Get("Deprecation") != "true" {
		t.Fatalf("GET in the meantime: %d %q", rec.Code, rec.Header().Get("Deprecation"))
	}

	legacyInviteGet = false
	defer func() { legacyInviteGet = true }()
	f = newAccounts(t)
	if rec := f.call("GET", "/auth/invite?token="+link.Token, "", ""); rec.Code != 405 {
		t.Fatalf("GET after the transition: %d", rec.Code)
	}
}
