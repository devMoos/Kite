package vault

import (
	"os"
	"sort"
	"sync"

	"github.com/devmoos/kite/internal/config"
)

// held are provider keys taken out of the process environment.
var held = struct {
	sync.RWMutex
	m map[string]string
}{m: map[string]string{}}

// HoldProviderKeys moves the provider keys cfg names from the environment
// of this process into memory. A key left in the environment is passed on
// to every program Kite starts that does not scrub it, and on systems
// without a not-dumpable mark it can be read by other processes of the
// user; in memory it is only where Kite asks for it.
func HoldProviderKeys(cfg *config.Config) {
	held.Lock()
	defer held.Unlock()
	for _, p := range cfg.Providers {
		for _, env := range p.KeyEnv {
			if v, ok := os.LookupEnv(env); ok {
				if v != "" {
					held.m[env] = v
				}
				_ = os.Unsetenv(env)
			}
		}
	}
}

// HeldEnv returns the held keys as KEY=value, for starting Kite itself
// (kite app starts kite serve), which needs them again.
func HeldEnv() []string {
	held.RLock()
	defer held.RUnlock()
	out := make([]string, 0, len(held.m))
	for k, v := range held.m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// envKey is the value of a key variable: held, or still in the environment.
func envKey(name string) string {
	held.RLock()
	v, ok := held.m[name]
	held.RUnlock()
	if ok {
		return v
	}
	return os.Getenv(name)
}

// ProviderSecret is the vault name for a provider's API key.
func ProviderSecret(provider string) string { return "provider." + provider }

// Credentials resolves provider API keys from the environment and the vault.
type Credentials struct {
	cfg   *config.Config
	vault *Vault
}

// NewCredentials returns a resolver.
func NewCredentials(cfg *config.Config, v *Vault) *Credentials {
	return &Credentials{cfg: cfg, vault: v}
}

// Key returns the API key for a provider and where it came from ("env:NAME", "vault", "local").
// Local providers return an empty key with source "local".
func (c *Credentials) Key(provider string) (key, source string, ok bool) {
	p, exists := c.cfg.Providers[provider]
	if !exists {
		return "", "", false
	}
	for _, env := range p.KeyEnv {
		if v := envKey(env); v != "" {
			return v, "env:" + env, true
		}
	}
	if c.vault != nil {
		if v, found, err := c.vault.Get(ProviderSecret(provider)); err == nil && found {
			return v, "vault", true
		}
	}
	if p.Local {
		return "", "local", true
	}
	return "", "", false
}

// Has reports whether a provider is usable (has a key or is local).
func (c *Credentials) Has(provider string) bool {
	_, _, ok := c.Key(provider)
	return ok
}
