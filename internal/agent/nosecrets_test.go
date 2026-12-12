package agent

import (
	"testing"

	"github.com/devmoos/kite/internal/vault"
)

// A run started without secrets (a tenant's) gets none from the vault, and
// neither does any subagent below it, whatever options the subagent has.
func TestNoSecretsHoldsForSubagents(t *testing.T) {
	v := vault.Open(t.TempDir())
	if err := v.Set("demo_token", "value-12345678"); err != nil {
		t.Fatal(err)
	}
	open := &Agent{deps: Deps{Vault: v}}
	if all, err := open.vaultSecrets(); err != nil || all["demo_token"] != "value-12345678" {
		t.Fatalf("a run with secrets cannot read them: %v %v", all, err)
	}
	closed := &Agent{deps: Deps{Vault: v}, opts: Options{NoSecrets: true}}
	child := &Agent{deps: Deps{Vault: v}, parent: closed}
	grandchild := &Agent{deps: Deps{Vault: v}, parent: child}
	for name, a := range map[string]*Agent{"the run": closed, "its subagent": child, "a subagent of that": grandchild} {
		if all, err := a.vaultSecrets(); err == nil {
			t.Errorf("%s reads %d secrets from the vault", name, len(all))
		}
	}
}
