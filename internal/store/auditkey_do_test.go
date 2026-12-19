package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// forgeChain edits an audit row and rebuilds the chain after it as someone
// with the database but not the vault's key would: plain hashes throughout.
func forgeChain(t *testing.T, st *Store, id int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.db.Exec(`UPDATE audit SET decision='deny' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	chain, err := st.AuditChain(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	prev := ""
	for _, e := range chain {
		payload := e.Payload
		if e.Kind == ChainDecision && e.AuditID == id {
			var p auditPayload
			_ = json.Unmarshal([]byte(payload), &p)
			p.Decision = "deny"
			b, _ := json.Marshal(p)
			payload = string(b)
		}
		if e.Kind == ChainSeal {
			b, _ := json.Marshal(sealPayload{Head: prev})
			payload = string(b)
		}
		hash := chainHash(prev, e.Kind, payload)
		if _, err := st.db.Exec(`UPDATE audit_chain SET payload=?, prev=?, hash=?, keyed=0 WHERE seq=?`, payload, prev, hash, e.Seq); err != nil {
			t.Fatal(err)
		}
		prev = hash
	}
}

// With the vault's key, an audit row edited and its chain rebuilt without
// the key is found; an existing chain is sealed when the key is first used.
func TestKeyedAuditChainShowsARebuiltChain(t *testing.T) {
	ctx := context.Background()
	open := func(key []byte) (*Store, int64) {
		st, err := Open(filepath.Join(t.TempDir(), "kite.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		id, err := st.Audit(ctx, AuditRecord{SessionID: "ses_1", Tool: "t", Kind: "k", Summary: "before the key", Decision: "allow", Reason: "r", DecidedBy: "policy"})
		if err != nil {
			t.Fatal(err)
		}
		if key != nil {
			if err := st.UseAuditKey(ctx, key); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Audit(ctx, AuditRecord{SessionID: "ses_1", Tool: "t", Kind: "k", Summary: "after", Decision: "allow", Reason: "r", DecidedBy: "policy"}); err != nil {
				t.Fatal(err)
			}
			if v, err := st.VerifyAudit(ctx); err != nil || v.Unsealed != 0 {
				t.Fatalf("a keyed chain: %+v %v", v, err)
			}
		}
		return st, id
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	st, id := open(key)
	forgeChain(t, st, id)
	if _, err := st.VerifyAudit(ctx); err == nil {
		t.Fatal("a chain rebuilt without the key passed")
	}
	// rebuilt from scratch without any keyed entry, and sealed again when
	// Kite opens it: the seal the vault recorded is not there
	st2, id2 := open(key)
	mark, err := st2.FirstSeal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.db.Exec(`DELETE FROM audit_chain WHERE keyed=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := st2.db.Exec(`DELETE FROM audit WHERE id > ?`, id2); err != nil {
		t.Fatal(err)
	}
	forgeChain(t, st2, id2)
	if _, err := st2.db.Exec(`UPDATE sqlite_sequence SET seq=(SELECT MAX(seq) FROM audit_chain) WHERE name='audit_chain'`); err != nil {
		t.Fatal(err)
	}
	if err := st2.UseAuditKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	st2.RequireSeal(mark)
	if _, err := st2.VerifyAudit(ctx); err == nil || !strings.Contains(err.Error(), "rebuilt") {
		t.Fatalf("a chain rebuilt from scratch passed: %v", err)
	}
	// the same forgery on a chain that was never keyed is not visible
	plain, pid := open(nil)
	forgeChain(t, plain, pid)
	if v, err := plain.VerifyAudit(ctx); err != nil || v.Unsealed != v.Entries {
		t.Fatalf("an unkeyed chain: %+v %v", v, err)
	}
	// a keyed chain cannot be checked without the key
	st.chainKey = nil
	if _, err := st.VerifyAudit(ctx); err == nil {
		t.Fatal("a keyed chain was checked without the key")
	}
}
