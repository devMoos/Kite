package server

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/vault"
)

// ---------- connections (service APIs) ----------
//
// Listing is open to any API key and shows no credential. Adding, testing and
// removing a connection is accepted only from the machine itself, like
// secrets: a token is typed into the dashboard there and nowhere else.

type pendingLogin struct {
	login   *connect.Login
	p       *connect.Provider
	expires time.Time
}

type logins struct {
	mu sync.Mutex
	m  map[string]*pendingLogin
}

func (l *logins) put(state string, p *pendingLogin) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*pendingLogin{}
	}
	now := time.Now()
	for k, v := range l.m {
		if now.After(v.expires) {
			delete(l.m, k)
		}
	}
	// a handful at most: nobody signs in to twenty services at once
	for len(l.m) >= 20 {
		for k := range l.m {
			delete(l.m, k)
			break
		}
	}
	l.m[state] = p
}

func (l *logins) take(state string) *pendingLogin {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.m[state]
	delete(l.m, state)
	if p == nil || time.Now().After(p.expires) {
		return nil
	}
	return p
}

type connectionRow struct {
	Name     string            `json:"name"`
	Provider string            `json:"provider"`
	Title    string            `json:"title"`
	Tools    int               `json:"tools"`
	Auth     string            `json:"auth"` // "token", "user", "oauth"
	User     string            `json:"user,omitempty"`
	Vars     map[string]string `json:"vars,omitempty"`
	Renews   bool              `json:"renews"`
	Expired  bool              `json:"expired"`
	Missing  bool              `json:"missing"` // the provider definition is gone
	Created  *time.Time        `json:"created,omitempty"`
}

type providerVar struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Default     string `json:"default,omitempty"`
}

type providerRow struct {
	Name       string        `json:"name"`
	Title      string        `json:"title"`
	Docs       string        `json:"docs,omitempty"`
	Auth       string        `json:"auth"`
	Help       string        `json:"help,omitempty"`
	OAuth      string        `json:"oauth,omitempty"` // "", "browser" or "client_credentials"
	Scopes     []string      `json:"scopes,omitempty"`
	Vars       []providerVar `json:"vars"`
	Secrets    []providerVar `json:"secrets"` // further secret values the service needs
	Operations int           `json:"operations"`
	Reads      int           `json:"reads"`
	BuiltIn    bool          `json:"built_in"`
}

func providerInfo(p *connect.Provider) providerRow {
	row := providerRow{Name: p.Name, Title: p.Title, Docs: p.Docs, Auth: p.Auth.Type, Help: p.Auth.Help,
		Vars: []providerVar{}, Secrets: []providerVar{}, Operations: len(p.Operations), BuiltIn: p.Source == "built-in"}
	if row.Title == "" {
		row.Title = p.Name
	}
	if p.OAuth != nil {
		row.OAuth, row.Scopes = "browser", p.OAuth.Scopes
		if p.OAuth.Grant == "client_credentials" {
			row.OAuth = "client_credentials"
		}
	}
	for _, v := range p.Vars {
		row.Vars = append(row.Vars, providerVar{v.Name, v.Description, v.Default})
	}
	for _, e := range p.Auth.Also {
		row.Secrets = append(row.Secrets, providerVar{Name: e.Name, Description: e.Help})
	}
	for i := range p.Operations {
		if p.Operations[i].IsReadOnly() {
			row.Reads++
		}
	}
	return row
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	catalog := connect.LoadCatalog(s.deps.KiteDir)
	providers := []providerRow{}
	for _, n := range catalog.Names() {
		p, _ := catalog.Get(n)
		providers = append(providers, providerInfo(p))
	}
	out := map[string]any{"local": s.localRequest(r), "locked": false, "connections": []connectionRow{},
		"providers": providers, "problems": nonNil(catalog.Problems), "directory": connect.Dir(s.deps.KiteDir)}
	v := s.deps.Vault
	if v == nil {
		writeJSON(w, 200, out)
		return
	}
	if !v.Unlocked() {
		out["locked"] = true
		writeJSON(w, 200, out)
		return
	}
	conns, err := connect.NewStore(v).List()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rows := make([]connectionRow, 0, len(conns))
	for _, c := range conns {
		row := connectionRow{Name: c.Name, Provider: c.Provider, Title: c.Provider, Auth: "token", User: c.User, Vars: c.Vars}
		if !c.Created.IsZero() {
			t := c.Created
			row.Created = &t
		}
		if p, ok := catalog.Get(c.Provider); ok {
			row.Tools = len(p.Operations) + 1
			if p.Title != "" {
				row.Title = p.Title
			}
		} else {
			row.Missing = true
		}
		switch {
		case c.ClientID != "":
			row.Auth = "oauth"
			row.Renews = c.Refresh != ""
			row.Expired = !c.Expiry.IsZero() && time.Now().After(c.Expiry) && c.Refresh == ""
		case c.User != "":
			row.Auth = "user"
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	out["connections"] = rows
	writeJSON(w, 200, out)
}

func (s *Server) showProvider(w http.ResponseWriter, r *http.Request) {
	p, ok := connect.LoadCatalog(s.deps.KiteDir).Get(r.PathValue("name"))
	if !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	type param struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
		Help     string `json:"description,omitempty"`
	}
	type op struct {
		Name        string  `json:"name"`
		Description string  `json:"description"`
		Kind        string  `json:"kind"` // "read", "change" or "destroy"
		Method      string  `json:"method"`
		Path        string  `json:"path"`
		Params      []param `json:"params"`
	}
	ops := make([]op, 0, len(p.Operations))
	for i := range p.Operations {
		o := &p.Operations[i]
		kind := "change"
		if o.IsReadOnly() {
			kind = "read"
		} else if o.Destructive {
			kind = "destroy"
		}
		method := o.Method
		if o.GraphQL != "" {
			method = "GRAPHQL"
		} else if method == "" {
			method = "GET"
		}
		row := op{Name: o.Name, Description: strings.Join(strings.Fields(o.Description), " "), Kind: kind, Method: strings.ToUpper(method), Path: o.Path, Params: []param{}}
		for _, prm := range o.Params {
			typ := prm.Type
			if typ == "" {
				typ = "string"
			}
			row.Params = append(row.Params, param{prm.Name, typ, prm.Required, prm.Description})
		}
		ops = append(ops, row)
	}
	writeJSON(w, 200, map[string]any{"provider": providerInfo(p), "base_url": p.BaseURL, "operations": ops})
}

// connectionStore answers local requests with the connection store, or
// writes the refusal itself.
func (s *Server) connectionStore(w http.ResponseWriter, r *http.Request) *connect.Store {
	if s.deps.Vault == nil {
		writeErr(w, 503, "this server has no secret vault")
		return nil
	}
	if !s.localRequest(r) {
		writeErr(w, 403, "connections can only be changed from the machine Kite runs on")
		return nil
	}
	if !s.deps.Vault.Unlocked() {
		writeErr(w, 423, vault.ErrLocked.Error())
		return nil
	}
	return connect.NewStore(s.deps.Vault)
}

type addConnection struct {
	Provider string            `json:"provider"`
	Name     string            `json:"name"`
	Vars     map[string]string `json:"vars"`
	User     string            `json:"user"`
	Token    string            `json:"token"`
	Secrets  map[string]string `json:"secrets"`
	// OAuth: with a client ID the answer is a sign-in address instead of a
	// finished connection.
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Scopes       []string `json:"scopes"`
	SkipTest     bool     `json:"skip_test"`
}

func (s *Server) addConnection(w http.ResponseWriter, r *http.Request) {
	store := s.connectionStore(w, r)
	if store == nil {
		return
	}
	var req addConnection
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	p, ok := connect.LoadCatalog(s.deps.KiteDir).Get(req.Provider)
	if !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	oauth := strings.TrimSpace(req.ClientID) != ""
	token := strings.TrimSpace(req.Token)
	if oauth {
		if p.OAuth == nil {
			writeErr(w, 400, p.Name+" has no OAuth sign-in; connect it with a token")
			return
		}
		token = "pending"
	}
	conn, err := connect.NewConnection(p, connect.Credentials{Name: req.Name, Vars: req.Vars, User: strings.TrimSpace(req.User), Token: token, Extra: req.Secrets})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	hc := &http.Client{Timeout: 60 * time.Second}
	if oauth {
		conn.Token = ""
		conn.ClientID, conn.ClientSecret, conn.Scopes = strings.TrimSpace(req.ClientID), req.ClientSecret, req.Scopes
		if p.OAuth.Grant == "client_credentials" {
			if conn.ClientSecret == "" {
				writeErr(w, 400, "this sign-in needs the client secret")
				return
			}
			if err := connect.ClientCredentials(r.Context(), hc, p, conn); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		} else {
			// the browser comes back to this server, on this machine
			host, _, herr := net.SplitHostPort(r.Host)
			if herr != nil || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
				writeErr(w, 400, "open the dashboard as http://127.0.0.1:<port> to sign in through the browser")
				return
			}
			redirect := "http://" + r.Host + "/oauth/callback"
			login, err := connect.StartLogin(p, conn, redirect)
			if err != nil {
				writeErr(w, 400, err.Error())
				return
			}
			s.logins.put(login.State(), &pendingLogin{login: login, p: p, expires: time.Now().Add(10 * time.Minute)})
			writeJSON(w, 202, map[string]any{"sign_in": login.URL, "redirect": redirect, "name": conn.Name})
			return
		}
	}
	if !req.SkipTest {
		if err := connect.Verify(r.Context(), p, conn); err != nil {
			writeErr(w, 400, "the credentials were not accepted, nothing was saved: "+err.Error())
			return
		}
	}
	if err := store.Put(conn); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"name": conn.Name, "tools": len(p.Operations) + 1})
}

// oauthCallback is where the browser lands after the user approved at the
// service. It carries no API key: the state value, which only this server
// and the service's answer know, is what ties it to a sign-in started here.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	page := func(code int, title, text string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Kite</title><body style="font:16px system-ui;max-width:32rem;margin:15vh auto;padding:0 1rem"><h1 style="font-size:1.25rem">%s</h1><p>%s</p><p><a href="/#/connections">Back to Kite</a></p>`,
			html.EscapeString(title), html.EscapeString(text))
	}
	if !s.localRequest(r) || s.deps.Vault == nil {
		page(403, "Not from here", "A sign-in can only be finished on the machine Kite runs on.")
		return
	}
	pending := s.logins.take(r.URL.Query().Get("state"))
	if pending == nil {
		page(400, "Unknown sign-in", "This sign-in was not started here, was already used, or took longer than ten minutes. Start again in Kite.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := pending.login.Finish(ctx, &http.Client{Timeout: 60 * time.Second}, "?"+r.URL.RawQuery); err != nil {
		page(400, "Sign-in failed", err.Error())
		return
	}
	conn := pending.login.Connection()
	if err := connect.Verify(ctx, pending.p, conn); err != nil {
		page(400, "The token does not work", err.Error())
		return
	}
	if err := connect.NewStore(s.deps.Vault).Put(conn); err != nil {
		page(500, "Could not save", err.Error())
		return
	}
	page(200, "Connected "+conn.Name, "Kite saved the token, encrypted, on this machine. You can close this window.")
}

func (s *Server) testConnection(w http.ResponseWriter, r *http.Request) {
	store := s.connectionStore(w, r)
	if store == nil {
		return
	}
	conn, err := store.Get(r.PathValue("name"))
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	p, ok := connect.LoadCatalog(s.deps.KiteDir).Get(conn.Provider)
	if !ok {
		writeErr(w, 409, "the provider definition "+conn.Provider+" is missing")
		return
	}
	if p.Test == "" {
		writeJSON(w, 200, map[string]any{"ok": true, "checked": false})
		return
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := connect.NewClient(p, conn, store).Test(ctx); err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "checked": true, "error": vault.NewRedactor(conn.Secrets()...).Redact(err.Error())})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "checked": true, "ms": time.Since(began).Milliseconds()})
}

func (s *Server) removeConnection(w http.ResponseWriter, r *http.Request) {
	store := s.connectionStore(w, r)
	if store == nil {
		return
	}
	ok, err := store.Delete(r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such connection")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
