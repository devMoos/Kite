package server

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// fakeIdP is an OpenID Connect provider good enough for the code flow.
type fakeIdP struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	client string
	// what the next token says; token overrides everything when set
	claims func(nonce string) map[string]any
	token  func(nonce string) string
	// by code: the challenge and nonce the authorization request carried
	codes map[string][2]string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *fakeIdP) sign(key *rsa.PrivateKey, kid string, claims map[string]any) string {
	head, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": kid})
	body, _ := json.Marshal(claims)
	msg := b64(head) + "." + b64(body)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		p.t.Fatal(err)
	}
	return msg + "." + b64(sig)
}

func newFakeIdP(t *testing.T) *fakeIdP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeIdP{t: t, key: key, client: "kite-dashboard", codes: map[string][2]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize",
			"token_endpoint": p.srv.URL + "/token", "jwks_uri": p.srv.URL + "/keys",
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "kid": "k1", "use": "sig", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		c, ok := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || b64(sum[:]) != c[0] || r.Form.Get("client_id") != p.client || r.Form.Get("grant_type") != "authorization_code" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		tok := ""
		if p.token != nil {
			tok = p.token(c[1])
		} else {
			tok = p.sign(p.key, "k1", p.claims(c[1]))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": tok, "access_token": "x", "token_type": "Bearer"})
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeIdP) good(email string) func(string) map[string]any {
	return func(nonce string) map[string]any {
		return map[string]any{"iss": p.srv.URL, "aud": p.client, "exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix(),
			"nonce": nonce, "email": email, "email_verified": true}
	}
}

// Sign-in with a provider: the whole code flow gives an account with the
// configured role, the sign-in token works as a key, a changed role and a
// block apply at once, and every token that should not be believed is refused.
func TestSignInWithOIDC(t *testing.T) {
	idp := newFakeIdP(t)
	cfg := config.Default()
	cfg.Server.RatePerMinute = 100000
	cfg.Server.OIDC = config.OIDC{Issuer: idp.srv.URL, ClientID: idp.client, RedirectURL: "https://kite.example/auth/oidc/callback",
		AllowedDomains: []string{"example.com"}, AllowedEmails: []string{"guest@other.org"}, Admins: []string{"boss@example.com"}}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()

	get := func(path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// signIn walks the flow as a browser would and returns the callback's answer
	signIn := func() *httptest.ResponseRecorder {
		rec := get("/auth/oidc/login", "")
		if rec.Code != 302 {
			t.Fatalf("login: %d %s", rec.Code, rec.Body)
		}
		to, _ := url.Parse(rec.Header().Get("Location"))
		q := to.Query()
		if !strings.HasPrefix(to.String(), idp.srv.URL+"/authorize?") || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != idp.client ||
			q.Get("redirect_uri") != cfg.Server.OIDC.RedirectURL || len(q.Get("state")) < 20 || len(q.Get("nonce")) < 20 || !strings.Contains(q.Get("scope"), "openid") {
			t.Fatalf("the authorization request is wrong: %s", to)
		}
		code := "code-" + q.Get("state")
		idp.codes[code] = [2]string{q.Get("code_challenge"), q.Get("nonce")}
		return get("/auth/oidc/callback?code="+code+"&state="+q.Get("state"), "")
	}
	token := func(rec *httptest.ResponseRecorder) string {
		loc := rec.Header().Get("Location")
		if rec.Code != 302 || !strings.HasPrefix(loc, "/#signin-code=kcode_") || strings.Contains(loc, "kses_") {
			t.Fatalf("sign-in: %d %q %s", rec.Code, loc, rec.Body)
		}
		return exchangeCode(t, h, strings.TrimPrefix(loc, "/#signin-code="))
	}
	account := func(email string) *store.APIKey {
		keys, _ := st.ListAPIKeys(ctx)
		var found *store.APIKey
		for _, k := range keys {
			if k.Name == "user:"+email {
				if found != nil {
					t.Fatalf("two accounts for %s", email)
				}
				k := k
				found = &k
			}
		}
		return found
	}

	var info struct {
		Enabled bool `json:"enabled"`
	}
	_ = json.Unmarshal(get("/auth/oidc", "").Body.Bytes(), &info)
	if !info.Enabled {
		t.Fatal("sign-in is configured and not offered")
	}

	// the flow, and what the account may do
	idp.claims = idp.good("Alice@Example.com")
	tok := token(signIn())
	acct := account("alice@example.com")
	if acct == nil || acct.Role != store.RoleOperator || !acct.Limited {
		t.Fatalf("alice's account: %+v", acct)
	}
	if rec := get("/sessions", tok); rec.Code != 200 {
		t.Errorf("a signed-in operator lists sessions: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/keys", tok); rec.Code == 200 && strings.Contains(rec.Body.String(), `"hash"`) {
		t.Error("key hashes shown")
	}
	req := httptest.NewRequest("POST", "/keys", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("a signed-in operator makes a key: %d", rec.Code)
	}
	// a second sign-in is the same account
	tok2 := token(signIn())
	if account("alice@example.com").ID != acct.ID || tok2 == tok {
		t.Error("a second sign-in made another account or the same token")
	}
	// a role set by the administrator holds at once
	if ok, err := st.SetAPIKeyRole(ctx, acct.ID, store.RoleViewer); err != nil || !ok {
		t.Fatal(err)
	}
	req = httptest.NewRequest("DELETE", "/sessions/nope", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("a viewer deletes: %d", rec.Code)
	}
	// signing out ends that token and no other
	req = httptest.NewRequest("POST", "/auth/oidc/signout", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if get("/sessions", tok).Code != 401 || get("/sessions", tok2).Code != 200 {
		t.Error("sign-out did not end exactly the one sign-in")
	}
	// a block ends every sign-in of the account and refuses new ones
	if ok, _ := st.RevokeAPIKey(ctx, acct.ID); !ok {
		t.Fatal("revoke")
	}
	if get("/sessions", tok2).Code != 401 {
		t.Error("a blocked account still works")
	}
	if rec := signIn(); rec.Code != 403 || !strings.Contains(rec.Body.String(), "blocked") {
		t.Errorf("a blocked account signs in: %d %s", rec.Code, rec.Body)
	}
	// each of those is in the audit log: two sign-ins, a sign-out, a refusal
	recs, err := st.ListAudit(ctx, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var trail []string
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if r.Tool != "sign_in" || r.Kind != "account" || r.SessionID != "" || !strings.HasPrefix(r.Summary, "alice@example.com from ") {
			t.Errorf("a sign-in record: %+v", r)
		}
		trail = append(trail, r.Decision+": "+r.Reason)
	}
	want := []string{"allow: signed in as operator", "allow: signed in as operator", "allow: signed out", "deny: the account of alice@example.com is blocked"}
	if strings.Join(trail, "|") != strings.Join(want, "|") {
		t.Errorf("the sign-in trail: got %q, want %q", trail, want)
	}
	if v, err := st.VerifyAudit(ctx); err != nil || v.Records != 4 {
		t.Errorf("the audit chain with sign-ins in it: %+v %v", v, err)
	}
	// an administrator of the whole server reads them; nobody else does
	_, adminTok, _ := st.CreateAPIKeyWith(ctx, "root", "", store.RoleAdmin)
	_, opTok, _ := st.CreateAPIKeyWith(ctx, "op", "", store.RoleOperator)
	if b := get("/audit", adminTok).Body.String(); strings.Count(b, `"sign_in"`) != 4 {
		t.Errorf("an administrator sees the sign-ins: %s", b)
	}
	if b := get("/audit", opTok).Body.String(); strings.Contains(b, "sign_in") {
		t.Errorf("an operator sees who signed in: %s", b)
	}
	// the account's own key is nobody's to use, and a made-up token is nothing
	if get("/sessions", "kses_"+strings.Repeat("0", 64)).Code != 401 {
		t.Error("a made-up sign-in token works")
	}

	idp.claims = idp.good("boss@example.com")
	token(signIn())
	if a := account("boss@example.com"); a == nil || (a.Role != store.RoleAdmin && a.Role != "") {
		t.Errorf("an address in admins: %+v", a)
	}
	idp.claims = idp.good("guest@other.org")
	token(signIn())

	// refusals: nobody gets in, and no account appears
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	with := func(change func(m map[string]any)) func(string) map[string]any {
		return func(nonce string) map[string]any {
			m := idp.good("mallory@example.com")(nonce)
			change(m)
			return m
		}
	}
	refused := map[string]func(){
		"an address outside the allowed ones": func() { idp.claims = idp.good("mallory@elsewhere.net") },
		"a look-alike domain":                 func() { idp.claims = idp.good("mallory@example.com.evil.net") },
		"an unverified address":               func() { idp.claims = with(func(m map[string]any) { m["email_verified"] = false }) },
		"no email_verified at all":            func() { idp.claims = with(func(m map[string]any) { delete(m, "email_verified") }) },
		"another audience":                    func() { idp.claims = with(func(m map[string]any) { m["aud"] = "some-other-app" }) },
		"more audiences, another party": func() {
			idp.claims = with(func(m map[string]any) { m["aud"] = []string{idp.client, "x"}; m["azp"] = "x" })
		},
		"another issuer":          func() { idp.claims = with(func(m map[string]any) { m["iss"] = "https://evil.example" }) },
		"an expired token":        func() { idp.claims = with(func(m map[string]any) { m["exp"] = time.Now().Add(-time.Hour).Unix() }) },
		"no expiry":               func() { idp.claims = with(func(m map[string]any) { delete(m, "exp") }) },
		"another sign-in's nonce": func() { idp.claims = with(func(m map[string]any) { m["nonce"] = "someone-elses" }) },
		"no email":                func() { idp.claims = with(func(m map[string]any) { delete(m, "email") }) },
		"a token signed by another key": func() {
			idp.token = func(nonce string) string { return idp.sign(other, "k1", idp.good("mallory@example.com")(nonce)) }
		},
		"a token with no signature (alg none)": func() {
			idp.token = func(nonce string) string {
				body, _ := json.Marshal(idp.good("mallory@example.com")(nonce))
				return b64([]byte(`{"alg":"none"}`)) + "." + b64(body) + "."
			}
		},
		"HS256 keyed with the public key": func() {
			idp.token = func(nonce string) string {
				body, _ := json.Marshal(idp.good("mallory@example.com")(nonce))
				msg := b64([]byte(`{"alg":"HS256","kid":"k1"}`)) + "." + b64(body)
				mac := hmac.New(sha256.New, idp.key.N.Bytes())
				mac.Write([]byte(msg))
				return msg + "." + b64(mac.Sum(nil))
			}
		},
		"a changed body under a good signature": func() {
			idp.token = func(nonce string) string {
				parts := strings.Split(idp.sign(idp.key, "k1", idp.good("nobody@example.com")(nonce)), ".")
				body, _ := json.Marshal(idp.good("mallory@example.com")(nonce))
				return parts[0] + "." + b64(body) + "." + parts[2]
			}
		},
	}
	for name, set := range refused {
		idp.claims, idp.token = nil, nil
		set()
		if rec := signIn(); rec.Code != 403 || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	idp.token = nil
	for _, e := range []string{"mallory@example.com", "mallory@elsewhere.net", "nobody@example.com", "mallory@example.com.evil.net"} {
		if account(e) != nil {
			t.Errorf("a refused sign-in left an account for %s", e)
		}
	}

	// a state is good once, and only if it was issued here
	idp.claims = idp.good("carol@example.com")
	rec = get("/auth/oidc/login", "")
	to, _ := url.Parse(rec.Header().Get("Location"))
	state := to.Query().Get("state")
	idp.codes["c1"] = [2]string{to.Query().Get("code_challenge"), to.Query().Get("nonce")}
	idp.codes["c2"] = idp.codes["c1"]
	token(get("/auth/oidc/callback?code=c1&state="+state, ""))
	if rec := get("/auth/oidc/callback?code=c2&state="+state, ""); rec.Code != 400 {
		t.Errorf("a state used twice: %d", rec.Code)
	}
	if rec := get("/auth/oidc/callback?code=c2&state=invented", ""); rec.Code != 400 {
		t.Errorf("a state nobody issued: %d", rec.Code)
	}

	// without configuration there is nothing here
	cfg.Server.OIDC.AllowedDomains, cfg.Server.OIDC.AllowedEmails = nil, nil
	if get("/auth/oidc/login", "").Code != 404 || get("/sessions", tok2).Code != 401 {
		t.Error("sign-in without an allow list is still on")
	}
}
