package connect

import (
	"encoding/json"
	"fmt"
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
	return out
}

// Store keeps connections encrypted on disk. It is a space of the user's
// vault: the same master key and passphrase lock protect it, but it is apart
// from the secrets, so a {{secret:NAME}} placeholder can never reach a
// connection's tokens.
type Store struct{ v *vault.Vault }

// NewStore returns the connection store of a vault.
func NewStore(v *vault.Vault) *Store { return &Store{v: v.Space("connections")} }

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
