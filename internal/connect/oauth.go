package connect

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Login is one authorization-code sign-in in progress.
type Login struct {
	p        *Provider
	conn     *Connection
	state    string
	verifier string
	Redirect string
	// URL is the address the user opens in a browser.
	URL string
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// expandVars fills {name} holes from the connection's vars or the provider's
// defaults. A var without a value is an error: a half-built address must not
// be requested.
func expandVars(p *Provider, conn *Connection, s string) (string, error) {
	var missing string
	out := holeRE.ReplaceAllStringFunc(s, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := conn.Vars[name]; ok && v != "" {
			return v
		}
		for _, v := range p.Vars {
			if v.Name == name && v.Default != "" {
				return v.Default
			}
		}
		for _, v := range p.Vars {
			if v.Name == name {
				missing = name
				return m
			}
		}
		return m // not a var: a path parameter, left for the caller
	})
	if missing != "" {
		return "", fmt.Errorf("connection %s has no value for %q (set it with --set %s=...)", conn.Name, missing, missing)
	}
	return out, nil
}

// CheckVars validates the per-account values of a connection. They become
// part of an address, so only plain host and name characters are accepted.
func CheckVars(p *Provider, vars map[string]string) error {
	known := map[string]bool{}
	for _, v := range p.Vars {
		known[v.Name] = true
		val := vars[v.Name]
		if val == "" && v.Default == "" {
			desc := v.Description
			if desc != "" {
				desc = " (" + desc + ")"
			}
			return fmt.Errorf("%s needs --set %s=...%s", p.Name, v.Name, desc)
		}
		if val != "" && !varRE.MatchString(val) {
			return fmt.Errorf("%s=%q: only letters, digits, dot, dash and underscore", v.Name, val)
		}
	}
	for k := range vars {
		if !known[k] {
			return fmt.Errorf("%s has no setting called %q", p.Name, k)
		}
	}
	return nil
}

// StartLogin prepares the browser sign-in for a connection that already has
// its client ID (and secret, when the provider wants one).
func StartLogin(p *Provider, conn *Connection, redirect string) (*Login, error) {
	o := p.OAuth
	if o == nil || (o.Grant != "" && o.Grant != "authorization_code") {
		return nil, fmt.Errorf("%s has no browser sign-in", p.Name)
	}
	if conn.ClientID == "" {
		return nil, errors.New("a client ID is needed for the browser sign-in")
	}
	state, err := randomString(24)
	if err != nil {
		return nil, err
	}
	l := &Login{p: p, conn: conn, state: state, Redirect: redirect}
	base, err := expandVars(p, conn, o.AuthorizeURL)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", conn.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	scopes := conn.Scopes
	if len(scopes) == 0 {
		scopes = o.Scopes
	}
	if len(scopes) > 0 {
		sep := o.ScopeSeparator
		if sep == "" {
			sep = " "
		}
		q.Set("scope", strings.Join(scopes, sep))
	}
	if o.PKCE == nil || *o.PKCE {
		l.verifier, err = randomString(48)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(l.verifier))
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	for k, v := range o.Params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	l.URL = u.String()
	return l, nil
}

// State is the value the service must send back; it identifies this sign-in.
func (l *Login) State() string { return l.state }

// Connection is the connection being signed in.
func (l *Login) Connection() *Connection { return l.conn }

// Finish takes the address the browser was sent back to (or just its query)
// and trades the code in it for tokens, which it writes into the connection.
func (l *Login) Finish(ctx context.Context, hc *http.Client, returned string) error {
	returned = strings.TrimSpace(returned)
	var q url.Values
	if u, err := url.Parse(returned); err == nil && u.RawQuery != "" {
		q = u.Query()
	} else {
		q, _ = url.ParseQuery(strings.TrimPrefix(returned, "?"))
	}
	if e := q.Get("error"); e != "" {
		return fmt.Errorf("the service refused: %s %s", e, q.Get("error_description"))
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(l.state)) != 1 {
		return errors.New("the answer does not belong to this sign-in (state differs); start again")
	}
	code := q.Get("code")
	if code == "" {
		return errors.New("the answer has no code")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {l.Redirect}}
	if l.verifier != "" {
		form.Set("code_verifier", l.verifier)
	}
	return tokenRequest(ctx, hc, l.p, l.conn, form)
}

// Wait listens on the loopback redirect address for the browser to come back
// and finishes the sign-in. The listener must be the one the redirect names.
func (l *Login) Wait(ctx context.Context, hc *http.Client, ln net.Listener) error {
	got := make(chan string, 1)
	path := "/"
	if u, err := url.Parse(l.Redirect); err == nil && u.Path != "" {
		path = u.Path
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("code") == "" && r.URL.Query().Get("error") == "" {
			http.Error(w, "nothing to do here", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "Kite has the answer. You can close this window and go back to the terminal.")
		select {
		case got <- r.URL.RawQuery:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	select {
	case <-ctx.Done():
		return fmt.Errorf("sign-in was not finished: %w", ctx.Err())
	case q := <-got:
		return l.Finish(ctx, hc, q)
	}
}

// ClientCredentials signs in with the client's own ID and secret.
func ClientCredentials(ctx context.Context, hc *http.Client, p *Provider, conn *Connection) error {
	if p.OAuth == nil || p.OAuth.Grant != "client_credentials" {
		return fmt.Errorf("%s does not sign in with client credentials", p.Name)
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	scopes := conn.Scopes
	if len(scopes) == 0 {
		scopes = p.OAuth.Scopes
	}
	if len(scopes) > 0 {
		sep := p.OAuth.ScopeSeparator
		if sep == "" {
			sep = " "
		}
		form.Set("scope", strings.Join(scopes, sep))
	}
	return tokenRequest(ctx, hc, p, conn, form)
}

// refreshToken gets a new access token. It reports false when the connection
// has no way to renew itself.
func refreshToken(ctx context.Context, hc *http.Client, p *Provider, conn *Connection) (bool, error) {
	if p.OAuth == nil || conn.ClientID == "" {
		return false, nil
	}
	if p.OAuth.Grant == "client_credentials" {
		return true, ClientCredentials(ctx, hc, p, conn)
	}
	if conn.Refresh == "" {
		return false, nil
	}
	return true, tokenRequest(ctx, hc, p, conn, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {conn.Refresh}})
}

// tokenRequest posts to the token endpoint and stores the answer.
func tokenRequest(ctx context.Context, hc *http.Client, p *Provider, conn *Connection, form url.Values) error {
	o := p.OAuth
	endpoint, err := expandVars(p, conn, o.TokenURL)
	if err != nil {
		return err
	}
	basic := o.ClientAuth == "basic"
	if !basic {
		form.Set("client_id", conn.ClientID)
		if conn.ClientSecret != "" {
			form.Set("client_secret", conn.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(conn.ClientID), url.QueryEscape(conn.ClientSecret))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data map[string]any
	if json.Unmarshal(body, &data) != nil {
		// some servers answer in form encoding
		vals, perr := url.ParseQuery(strings.TrimSpace(string(body)))
		if perr != nil || len(vals) == 0 {
			return fmt.Errorf("token request: HTTP %d with an answer that is neither JSON nor a form", resp.StatusCode)
		}
		data = map[string]any{}
		for k := range vals {
			data[k] = vals.Get(k)
		}
	}
	if e, _ := data["error"].(string); e != "" {
		desc, _ := data["error_description"].(string)
		return fmt.Errorf("token request refused: %s %s", e, desc)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("token request: HTTP %d", resp.StatusCode)
	}
	path := o.TokenPath
	if path == "" {
		path = "access_token"
	}
	token, _ := lookup(data, path).(string)
	if token == "" {
		return errors.New("token request: the answer has no access token")
	}
	conn.Token = token
	if r, _ := data["refresh_token"].(string); r != "" {
		conn.Refresh = r
	}
	conn.Expiry = time.Time{}
	switch v := data["expires_in"].(type) {
	case float64:
		if v > 0 {
			conn.Expiry = time.Now().Add(time.Duration(v) * time.Second)
		}
	case string:
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			conn.Expiry = time.Now().Add(time.Duration(n) * time.Second)
		}
	}
	return nil
}
