package vault

import (
	"os"

	"github.com/devmoos/kite/internal/config"
)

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
		if v := os.Getenv(env); v != "" {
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
