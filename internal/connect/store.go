package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/vault"
)

// Connection is one account at a provider: who it is and the credentials.
type Connection struct {
	Name     string            `json:"name"`
	Provider string            `json:"provider"`
	Vars     map[string]string `json:"vars,omitempty"`
	// Token is the access token, API key, or the password for basic auth.
	Token string `json:"token,omitempty"`
	User  string `json:"user,omitempty"`
	// Extra holds the further secret values a provider's auth.also names.
	Extra map[string]string `json:"extra,omitempty"`
	// OAuth state. Expiry is zero when the token does not expire.
	Refresh      string    `json:"refresh,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	Created      time.Time `json:"created,omitempty"`
}

// Secrets returns every value of the connection that must never be shown.
func (c *Connection) Secrets() []string {
	var out []string
	for _, s := range []string{c.Token, c.Refresh, c.ClientSecret} {
		if s != "" {
			out = append(out, s)
		}
	}
	for _, s := range c.Extra {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Store keeps connections encrypted on disk. It is a space of the user's
// vault: the same master key and passphrase lock protect it, but it is apart
// from the secrets, so a {{secret:NAME}} placeholder can never reach a
// connection's tokens.
type Store struct {
	v   *vault.Vault
	dir string
}

// NewStore returns the connection store of a vault.
func NewStore(v *vault.Vault) *Store { return &Store{v: v.Space("connections"), dir: v.Dir()} }

// lock takes the store's lock file, so that two Kite processes do not renew
// the same token at once: many services accept a refresh token only one
// time. A lock left behind by a process that died is taken over after half
// a minute. The returned function releases it.
func (s *Store) lock(ctx context.Context) func() {
	if s.dir == "" {
		return func() {}
	}
	path := filepath.Join(s.dir, "connections.lock")
	for i := 0; i < 100; i++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { _ = os.Remove(path) }
		}
		if info, serr := os.Stat(path); serr == nil && time.Since(info.ModTime()) > 30*time.Second {
			_ = os.Remove(path)
			continue
		}
		if !errors.Is(err, os.ErrExist) {
			break // a directory we cannot write: go on without the lock
		}
		select {
		case <-ctx.Done():
			return func() {}
		case <-time.After(100 * time.Millisecond):
		}
	}
	return func() {}
}

// ValidName reports whether name can be a connection name. The rules are the
// provider's: the name becomes part of tool names.
func ValidName(name string) bool {
	return nameRE.MatchString(name) && !strings.Contains(name, "__")
}

// Put saves a connection.
func (s *Store) Put(c *Connection) error {
	if !ValidName(c.Name) {
		return fmt.Errorf("connection name %q: use lower-case letters, digits, - and _", c.Name)
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.v.Set(c.Name, string(data))
}

// Get loads one connection.
func (s *Store) Get(name string) (*Connection, error) {
	raw, ok, err := s.v.Get(name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no connection named %q", name)
	}
	var c Connection
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil, fmt.Errorf("connection %s is damaged: %w", name, err)
	}
	return &c, nil
}

// Delete removes a connection; it reports whether there was one.
func (s *Store) Delete(name string) (bool, error) { return s.v.Delete(name) }

// List returns all connections in name order.
func (s *Store) List() ([]*Connection, error) {
	all, err := s.v.All()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]*Connection, 0, len(names))
	for _, n := range names {
		var c Connection
		if json.Unmarshal([]byte(all[n]), &c) == nil && c.Name != "" {
			out = append(out, &c)
		}
	}
	return out, nil
}

// Credentials is what a user supplies to connect a service with a token.
type Credentials struct {
	Name  string
	Vars  map[string]string
	User  string
	Token string
	// Extra holds the values of the provider's auth.also, by name.
	Extra map[string]string
}

// NewConnection checks what the user supplied against what the provider
// needs and returns the connection, not yet saved.
func NewConnection(p *Provider, in Credentials) (*Connection, error) {
	name := in.Name
	if name == "" {
		name = p.Name
	}
	if !ValidName(name) {
		return nil, fmt.Errorf("name %q: use lower-case letters, digits, - and _", name)
	}
	vars := map[string]string{}
	for k, v := range in.Vars {
		if v != "" {
			vars[k] = v
		}
	}
	if err := CheckVars(p, vars); err != nil {
		return nil, err
	}
	conn := &Connection{Name: name, Provider: p.Name, Vars: vars, User: in.User, Token: in.Token, Created: time.Now().UTC()}
	if p.Auth.Type == "basic" && conn.User == "" {
		return nil, errors.New("this service needs a user name")
	}
	if p.Auth.Type != "none" && conn.Token == "" {
		return nil, errors.New("a token or key is needed")
	}
	for _, e := range p.Auth.Also {
		v := in.Extra[e.Name]
		if v == "" {
			return nil, fmt.Errorf("this service also needs %s", e.Name)
		}
		if conn.Extra == nil {
			conn.Extra = map[string]string{}
		}
		conn.Extra[e.Name] = v
	}
	for k := range in.Extra {
		known := false
		for _, e := range p.Auth.Also {
			known = known || e.Name == k
		}
		if !known {
			return nil, fmt.Errorf("%s has no extra secret called %q", p.Name, k)
		}
	}
	return conn, nil
}

// Verify tries a connection's credentials with the provider's test request.
// A provider without one cannot be checked and passes.
func Verify(ctx context.Context, p *Provider, conn *Connection) error {
	if p.Test == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return NewClient(p, conn, nil).Test(ctx)
}
