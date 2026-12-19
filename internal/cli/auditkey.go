package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/devmoos/kite/internal/store"
)

// keyAuditChain keys the audit chain with a key from the vault, and keeps
// the chain's first seal in the vault, where someone with only the database
// cannot change it. While the vault is locked the chain goes on unkeyed and
// `kite audit verify` counts those entries as unsealed.
func keyAuditChain(ctx context.Context, app *App) error {
	if app.Vault == nil {
		return nil
	}
	key, err := app.Vault.DeriveKey("audit-chain")
	if err != nil {
		return nil // locked, or no place to keep a key: nothing to sign with
	}
	if err := app.Store.UseAuditKey(ctx, key); err != nil {
		return fmt.Errorf("key the audit chain: %w", err)
	}
	sys := app.Vault.Space("system")
	if raw, ok, err := sys.Get("audit_seal"); err == nil && ok {
		var m store.ChainMark
		if json.Unmarshal([]byte(raw), &m) == nil {
			app.Store.RequireSeal(m)
		}
		return nil
	}
	m, err := app.Store.FirstSeal(ctx)
	if err != nil {
		return nil
	}
	raw, _ := json.Marshal(m)
	return sys.Set("audit_seal", string(raw))
}
