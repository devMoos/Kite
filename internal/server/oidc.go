package server

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// Sign-in with an OpenID Connect provider, for the dashboard.
//
// The flow is the authorization code flow with PKCE. Whoever signs in gets
// an account: a row in api_keys named user:<email> (its own token is thrown
// away), so their sessions, usage and audit are theirs, their role is set
// with `kite keys role`, and revoking that key blocks them. The browser gets
// a sign-in token that lives in this process's memory for some hours.

const oidcOwner = "oidc" // created_by of an account made by sign-in

type oidcProvider struct {
	AuthURL  string `json:"authorization_endpoint"`
	TokenURL string `json:"token_endpoint"`
	JWKSURL  string `json:"jwks_uri"`
	Issuer   string `json:"issuer"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type oidcPending struct {
	nonce, verifier string
	expires         time.Time
}

type oidcSignin struct {
	keyID string
	// owner is the created_by of the account: oidcOwner ("" too) or
	// store.PasswordOwner
	owner   string
	expires time.Time
}

type oidcState struct {
	mu       sync.Mutex
	provider *oidcProvider
	keys     []oidcJWK
	fetched  time.Time
	pending  map[string]oidcPending
	signins  map[string]oidcSignin
	// codes are one-time codes the callback hands the browser; the token
	// they stand for is fetched with POST /auth/oidc/exchange
	codes map[string]oidcCode
}

// oidcCode stands for a sign-in token for a minute, once.
type oidcCode struct {
	token   string
	expires time.Time
}

// oidcCodeLife is how long the browser has to exchange the code.
const oidcCodeLife = 60 * time.Second

var oidcHTTP = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // no randomness: nothing safe can be issued
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// oidcURLOK accepts https, and http only to this machine (a test provider).
func oidcURLOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))
}

func oidcGetJSON(ctx context.Context, addr string, into any) error {
	if !oidcURLOK(addr) {
		return fmt.Errorf("%s is not an https address", addr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return err
	}
	resp, err := oidcHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered %d", addr, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into)
}

// oidcDiscover returns the provider's endpoints and signing keys, read at
// most once an hour (again at once when refresh is set: a key id nobody knows).
func (s *Server) oidcDiscover(ctx context.Context, refresh bool) (*oidcProvider, []oidcJWK, error) {
	cfg := s.deps.Config.Server.OIDC
	st := &s.oidc
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.provider != nil && !refresh && time.Since(st.fetched) < time.Hour {
		return st.provider, st.keys, nil
	}
	if refresh && time.Since(st.fetched) < 30*time.Second && st.provider != nil {
		return st.provider, st.keys, nil // not more often than that, whatever the token says
	}
	issuer := strings.TrimSuffix(cfg.Issuer, "/")
	var p oidcProvider
	if err := oidcGetJSON(ctx, issuer+"/.well-known/openid-configuration", &p); err != nil {
		return nil, nil, fmt.Errorf("the provider's configuration: %w", err)
	}
	if strings.TrimSuffix(p.Issuer, "/") != issuer {
		return nil, nil, fmt.Errorf("the provider says it is %q, the configuration says %q", p.Issuer, cfg.Issuer)
	}
	if !oidcURLOK(p.AuthURL) || !oidcURLOK(p.TokenURL) || !oidcURLOK(p.JWKSURL) {
		return nil, nil, errors.New("the provider names an endpoint that is not https")
	}
	var set struct {
		Keys []oidcJWK `json:"keys"`
	}
	if err := oidcGetJSON(ctx, p.JWKSURL, &set); err != nil {
		return nil, nil, fmt.Errorf("the provider's keys: %w", err)
	}
	st.provider, st.keys, st.fetched = &p, set.Keys, time.Now()
	return st.provider, st.keys, nil
}

// oidcInfo tells the sign-in page whether there is a provider to offer.
func (s *Server) oidcInfo(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config.Server.OIDC
	label := cfg.Label
	if label == "" {
		label = "Sign in with SSO"
	}
	writeJSON(w, 200, map[string]any{"enabled": cfg.Enabled(), "label": label})
}

// oidcLogin sends the browser to the provider.
func (s *Server) oidcLogin(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config.Server.OIDC
	if !cfg.Enabled() {
		writeErr(w, 404, "sign-in is not configured (server.oidc in config.yaml)")
		return
	}
	p, _, err := s.oidcDiscover(r.Context(), false)
	if err != nil {
		writeErr(w, 502, "sign-in: "+err.Error())
		return
	}
	state, nonce, verifier := randomToken(24), randomToken(24), randomToken(32)
	st := &s.oidc
	st.mu.Lock()
	now := time.Now()
	for k, v := range st.pending {
		if now.After(v.expires) {
			delete(st.pending, k)
		}
	}
	if len(st.pending) >= 1000 {
		st.mu.Unlock()
		writeErr(w, 429, "too many sign-ins in progress; try again in a few minutes")
		return
	}
	if st.pending == nil {
		st.pending = map[string]oidcPending{}
	}
	st.pending[state] = oidcPending{nonce: nonce, verifier: verifier, expires: now.Add(10 * time.Minute)}
	st.mu.Unlock()

	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {cfg.ClientID},
		"redirect_uri":          {cfg.RedirectURL},
		"scope":                 {"openid email"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	sep := "?"
	if strings.Contains(p.AuthURL, "?") {
		sep = "&"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, p.AuthURL+sep+q.Encode(), http.StatusFound)
}

// oidcCallback finishes a sign-in: it trades the code for an ID token, checks
// the token, finds or makes the account and hands the browser a sign-in token.
func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config.Server.OIDC
	if !cfg.Enabled() {
		writeErr(w, 404, "sign-in is not configured")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	st := &s.oidc
	st.mu.Lock()
	pend, ok := st.pending[q.Get("state")]
	delete(st.pending, q.Get("state")) // a state is good once
	st.mu.Unlock()
	if !ok || time.Now().After(pend.expires) {
		writeErr(w, 400, "this sign-in was not started here or took too long; start again")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		writeErr(w, 400, "the provider did not sign you in")
		return
	}
	email, err := s.oidcExchange(r.Context(), q.Get("code"), pend)
	if err != nil {
		s.failed.allow("ip:" + s.clientIP(r))
		writeErr(w, 403, "sign-in refused: "+err.Error())
		return
	}
	key, err := s.oidcAccount(r.Context(), email)
	if err != nil {
		// the provider vouched for the address, so the refusal is worth a record
		s.oidcAudit(r, email, "deny", err.Error())
		writeErr(w, 403, "sign-in refused: "+err.Error())
		return
	}
	if !s.oidcAudit(r, email, "allow", "signed in as "+key.Role) {
		writeErr(w, 500, "the sign-in could not be written to the audit log")
		return
	}
	hours := cfg.SessionHours
	if hours <= 0 {
		hours = 12
	}
	tok := "kses_" + hex.EncodeToString([]byte(randomToken(24)))
	st.mu.Lock()
	if st.signins == nil {
		st.signins = map[string]oidcSignin{}
	}
	now := time.Now()
	for k, v := range st.signins {
		if now.After(v.expires) {
			delete(st.signins, k)
		}
	}
	st.signins[tok] = oidcSignin{keyID: key.ID, expires: now.Add(time.Duration(hours) * time.Hour)}
	if st.codes == nil {
		st.codes = map[string]oidcCode{}
	}
	for k, v := range st.codes {
		if now.After(v.expires) {
			delete(st.codes, k)
		}
	}
	code := "kcode_" + hex.EncodeToString([]byte(randomToken(24)))
	st.codes[code] = oidcCode{token: tok, expires: now.Add(oidcCodeLife)}
	st.mu.Unlock()
	// The address carries a code good once for a minute, not the token: an
	// address ends up in the history, in extensions and in screenshots. The
	// page trades the code for the token with a POST.
	http.Redirect(w, r, "/#signin-code="+code, http.StatusFound)
}

// oidcTrade answers POST /auth/oidc/exchange {"code"}: the sign-in token the
// code stands for, once.
func (s *Server) oidcTrade(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || req.Code == "" {
		writeErr(w, 400, `send {"code": "..."}`)
		return
	}
	st := &s.oidc
	st.mu.Lock()
	c, ok := st.codes[req.Code]
	delete(st.codes, req.Code) // good once, even when late
	st.mu.Unlock()
	if !ok || time.Now().After(c.expires) {
		s.failed.allow("ip:" + s.clientIP(r))
		writeErr(w, 400, "this sign-in code is not valid any more; sign in again")
		return
	}
	writeJSON(w, 200, map[string]any{"token": c.token})
}

// oidcExchange trades the code for an ID token and returns the address in it.
func (s *Server) oidcExchange(ctx context.Context, code string, pend oidcPending) (string, error) {
	cfg := s.deps.Config.Server.OIDC
	p, keys, err := s.oidcDiscover(ctx, false)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {cfg.RedirectURL},
		"client_id":     {cfg.ClientID},
		"code_verifier": {pend.verifier},
	}
	if cfg.ClientSecret != "" {
		if s.deps.Vault == nil {
			return "", errors.New("the client secret is in the vault, and this server has none")
		}
		secret, ok, err := s.deps.Vault.Get(cfg.ClientSecret)
		if err != nil || !ok {
			return "", fmt.Errorf("vault secret %s (the client secret) is missing or locked", cfg.ClientSecret)
		}
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := oidcHTTP.Do(req)
	if err != nil {
		return "", errors.New("the provider could not be reached")
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.IDToken == "" {
		return "", fmt.Errorf("the provider did not accept the code (%d)", resp.StatusCode)
	}
	claims, err := oidcVerify(out.IDToken, keys)
	if errors.Is(err, errOIDCUnknownKey) {
		// the provider may have changed its keys since they were read
		if _, keys, err = s.oidcDiscover(ctx, true); err == nil {
			claims, err = oidcVerify(out.IDToken, keys)
		}
	}
	if err != nil {
		return "", err
	}
	return oidcCheckClaims(claims, cfg.Issuer, cfg.ClientID, pend.nonce, cfg.AllowUnverifiedEmail, time.Now())
}

var errOIDCUnknownKey = errors.New("the ID token is signed with a key the provider does not list")

type oidcClaims struct {
	Iss           string `json:"iss"`
	Aud           any    `json:"aud"`
	Azp           string `json:"azp"`
	Exp           int64  `json:"exp"`
	Iat           int64  `json:"iat"`
	Nonce         string `json:"nonce"`
	Email         string `json:"email"`
	EmailVerified any    `json:"email_verified"`
}

// oidcVerify checks the signature of an ID token (RS256 only) against the
// provider's keys and returns its claims. Nothing in the token is believed
// before the signature holds.
func oidcVerify(token string, keys []oidcJWK) (*oidcClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("the ID token is not a signed token")
	}
	var head struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &head) != nil {
		return nil, errors.New("the ID token's header cannot be read")
	}
	if head.Alg != "RS256" {
		return nil, fmt.Errorf("the ID token is signed with %s; only RS256 is accepted", head.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("the ID token's signature cannot be read")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	verified, candidates := false, 0
	for _, k := range keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") || (head.Kid != "" && k.Kid != head.Kid) {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(nb) < 256 || len(eb) == 0 || len(eb) > 4 {
			continue // unreadable, or shorter than 2048 bits
		}
		candidates++
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
			verified = true
			break
		}
	}
	if !verified {
		if candidates == 0 {
			return nil, errOIDCUnknownKey
		}
		return nil, errors.New("the ID token's signature is wrong")
	}
	var c oidcClaims
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(body, &c) != nil {
		return nil, errors.New("the ID token's claims cannot be read")
	}
	return &c, nil
}

// oidcCheckClaims checks who a verified token is from, for, and still good,
// and returns the address in it, in lower case.
func oidcCheckClaims(c *oidcClaims, issuer, clientID, nonce string, allowUnverified bool, now time.Time) (string, error) {
	if strings.TrimSuffix(c.Iss, "/") != strings.TrimSuffix(issuer, "/") {
		return "", errors.New("the ID token is from another issuer")
	}
	forUs, others := false, 0
	switch aud := c.Aud.(type) {
	case string:
		forUs = aud == clientID
	case []any:
		for _, a := range aud {
			if a == clientID {
				forUs = true
			} else {
				others++
			}
		}
	}
	if !forUs || (others > 0 && c.Azp != clientID) || (c.Azp != "" && c.Azp != clientID) {
		return "", errors.New("the ID token is for another application")
	}
	if c.Exp == 0 || now.After(time.Unix(c.Exp, 0).Add(time.Minute)) {
		return "", errors.New("the ID token has expired")
	}
	if c.Iat != 0 && time.Unix(c.Iat, 0).After(now.Add(5*time.Minute)) {
		return "", errors.New("the ID token is dated in the future")
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1 {
		return "", errors.New("the ID token does not belong to this sign-in")
	}
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if email == "" || strings.Count(email, "@") != 1 || strings.ContainsAny(email, " \t\r\n") {
		return "", errors.New("the provider gave no email address (it must release the email claim)")
	}
	if v, _ := c.EmailVerified.(bool); !v && c.EmailVerified != "true" && !allowUnverified {
		return "", errors.New("the provider does not say the email address is verified")
	}
	return email, nil
}

// oidcAllowed reports whether the address may sign in.
func (s *Server) oidcAllowed(email string) bool {
	cfg := s.deps.Config.Server.OIDC
	for _, e := range cfg.AllowedEmails {
		if strings.EqualFold(strings.TrimSpace(e), email) {
			return true
		}
	}
	_, domain, _ := strings.Cut(email, "@")
	for _, d := range cfg.AllowedDomains {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(d), "@"), domain) {
			return true
		}
	}
	return false
}

// oidcAccount finds the account of an address or makes it.
func (s *Server) oidcAccount(ctx context.Context, email string) (*store.APIKey, error) {
	cfg := s.deps.Config.Server.OIDC
	if !s.oidcAllowed(email) {
		return nil, fmt.Errorf("%s is not allowed to sign in here", email)
	}
	name := "user:" + email
	keys, err := s.deps.Store.ListAPIKeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if k.Name == name && k.CreatedBy == oidcOwner {
			if k.Revoked {
				return nil, fmt.Errorf("the account of %s is blocked", email)
			}
			k := k
			return &k, nil
		}
	}
	role := cfg.Role
	if role == "" {
		role = store.RoleOperator
	}
	for _, a := range cfg.Admins {
		if strings.EqualFold(strings.TrimSpace(a), email) {
			role = store.RoleAdmin
		}
	}
	if !store.ValidRole(role) {
		return nil, errors.New("server.oidc.role is not admin, operator or viewer")
	}
	if _, ok := s.deps.Config.Tenants[cfg.Tenant]; cfg.Tenant != "" && !ok {
		return nil, fmt.Errorf("server.oidc.tenant names %s, which config.yaml does not define", cfg.Tenant)
	}
	k, _, err := s.deps.Store.CreateAPIKeyIn(ctx, cfg.Tenant, name, oidcOwner, role)
	return k, err
}

// signedIn returns the account behind a sign-in token, read afresh, so a
// changed role or a block takes effect on the next request.
func (s *Server) signedIn(ctx context.Context, tok string) *store.APIKey {
	st := &s.oidc
	st.mu.Lock()
	v, ok := st.signins[tok]
	if ok && time.Now().After(v.expires) {
		delete(st.signins, tok)
		ok = false
	}
	st.mu.Unlock()
	if !ok {
		// a sign-in with a password is in the store, not in this map
		keyID, owner, found := s.deps.Store.Signin(ctx, tok)
		if !found {
			return nil
		}
		v = oidcSignin{keyID: keyID, owner: owner}
	}
	owner := v.owner
	if owner == "" {
		owner = oidcOwner
	}
	if owner == oidcOwner && !s.deps.Config.Server.OIDC.Enabled() {
		return nil
	}
	keys, err := s.deps.Store.ListAPIKeys(ctx)
	if err != nil {
		return nil
	}
	for _, k := range keys {
		if k.ID == v.keyID && !k.Revoked && k.CreatedBy == owner {
			k := k
			return &k
		}
	}
	return nil
}

// oidcAudit writes a sign-in, a refused one or a sign-out to the audit log.
// The record belongs to no session; administrators of the whole server see it.
func (s *Server) oidcAudit(r *http.Request, account, decision, reason string) bool {
	return s.signinAudit(r, account, decision, reason, oidcOwner)
}

// signinAudit is oidcAudit for any way of signing in.
func (s *Server) signinAudit(r *http.Request, account, decision, reason, by string) bool {
	_, err := s.deps.Store.Audit(r.Context(), store.AuditRecord{Tool: "sign_in", Kind: "account",
		Summary: account + " from " + s.clientIP(r), Decision: decision, Reason: reason, DecidedBy: by})
	return err == nil
}

// oidcSignout forgets a sign-in token.
func (s *Server) oidcSignout(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if k := s.signedIn(r.Context(), tok); k != nil {
		s.signinAudit(r, strings.TrimPrefix(k.Name, "user:"), "allow", "signed out", k.CreatedBy)
	}
	s.oidc.mu.Lock()
	delete(s.oidc.signins, tok)
	s.oidc.mu.Unlock()
	_ = s.deps.Store.DeleteSignin(r.Context(), tok)
	writeJSON(w, 200, map[string]any{"ok": true})
}
