package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Editing, deleting or adding an audit row behind Kite's back makes the
// verification fail and name the record; so does cutting the log back after
// a head was taken.
func TestAuditChainShowsTampering(t *testing.T) {
	ctx := context.Background()
	fresh := func() (*Store, []int64) {
		st, err := Open(filepath.Join(t.TempDir(), "kite.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		var ids []int64
		for _, sum := range []string{"read a.txt", "run tests", "write b.txt"} {
			id, err := st.Audit(ctx, AuditRecord{SessionID: "ses_1", Tool: "t", Kind: "k", Summary: sum, Decision: "allow", Reason: "r", DecidedBy: "policy"})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := st.SetAuditOutcome(ctx, ids[1], "exit 0"); err != nil {
			t.Fatal(err)
		}
		if err := st.SetAuditOutcome(ctx, ids[1], "exit 1"); err != nil {
			t.Fatal(err)
		}
		return st, ids
	}
	mustFail := func(st *Store, want string) {
		t.Helper()
		if _, err := st.VerifyAudit(ctx); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("verification said %v, want an error with %q", err, want)
		}
	}

	st, ids := fresh()
	v, err := st.VerifyAudit(ctx)
	if err != nil || v.Records != 3 || v.Entries != 6 || v.Head == "" {
		t.Fatalf("an untouched log: %+v %v", v, err)
	}

	// an edited row
	if _, err := st.db.Exec(`UPDATE audit SET decision='deny' WHERE id=?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	mustFail(st, "audit record #1 was changed")

	// an edited outcome
	st, ids = fresh()
	_, _ = st.db.Exec(`UPDATE audit SET outcome='exit 0' WHERE id=?`, ids[1])
	mustFail(st, "audit record #2 was changed")

	// a deleted row
	st, ids = fresh()
	_, _ = st.db.Exec(`DELETE FROM audit WHERE id=?`, ids[2])
	mustFail(st, "audit record #3 was deleted")

	// a row added outside Kite
	st, _ = fresh()
	_, _ = st.db.Exec(`INSERT INTO audit(session_id,ts,tool,kind,summary,decision,reason,decided_by) VALUES('ses_1',1,'t','k','forged','allow','r','user')`)
	mustFail(st, "audit record #4 is not in the chain")

	// a chain entry edited to match an edited row
	st, ids = fresh()
	_, _ = st.db.Exec(`UPDATE audit_chain SET payload=replace(payload,'read a.txt','read c.txt') WHERE audit_id=? AND kind='decision'`, ids[0])
	mustFail(st, "chain entry 2 (audit record #1) was changed")

	// a chain entry removed from the middle
	st, _ = fresh()
	_, _ = st.db.Exec(`DELETE FROM audit_chain WHERE seq=3`)
	mustFail(st, "chain entry 3 is missing")

	// the log cut back: the chain still holds, a head taken before does not
	st, ids = fresh()
	head, err := st.VerifyAudit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyAuditHead(ctx, head.HeadSeq, head.Head); err != nil {
		t.Fatalf("a current head: %v", err)
	}
	_, _ = st.db.Exec(`DELETE FROM audit_chain WHERE seq >= 4`)
	_, _ = st.db.Exec(`DELETE FROM audit WHERE id=?`, ids[2])
	_, _ = st.db.Exec(`UPDATE audit SET outcome='' WHERE id=?`, ids[1])
	if _, err := st.VerifyAudit(ctx); err != nil {
		t.Fatalf("a cut-back log should still be consistent in itself: %v", err)
	}
	if err := st.VerifyAuditHead(ctx, head.HeadSeq, head.Head); err == nil || !strings.Contains(err.Error(), "cut back") {
		t.Fatalf("the head did not show the cut: %v", err)
	}
}

// A database from before the chain gets an anchor over the rows it has, and
// edits to those rows show.
func TestAuditChainAnchorsOldRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "kite.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// make it look like an older database: rows without chain entries
	_, _ = st.db.Exec(`INSERT INTO audit(session_id,ts,tool,kind,summary,decision,reason,decided_by) VALUES('ses_0',1,'t','k','old one','allow','r','user')`)
	_, _ = st.db.Exec(`INSERT INTO audit(session_id,ts,tool,kind,summary,decision,reason,decided_by) VALUES('ses_0',2,'t','k','old two','deny','r','policy')`)
	_, _ = st.db.Exec(`DROP TABLE audit_chain`)
	_, _ = st.db.Exec(`DROP TABLE schema_migrations`)
	st.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Audit(ctx, AuditRecord{SessionID: "ses_1", Tool: "t", Kind: "k", Summary: "new", Decision: "allow", Reason: "r", DecidedBy: "policy"}); err != nil {
		t.Fatal(err)
	}
	v, err := st.VerifyAudit(ctx)
	if err != nil || v.Anchored != 2 || v.Records != 3 {
		t.Fatalf("an upgraded database: %+v %v", v, err)
	}
	_, _ = st.db.Exec(`UPDATE audit SET decision='allow' WHERE summary='old two'`)
	if _, err := st.VerifyAudit(ctx); err == nil || !strings.Contains(err.Error(), "from before the chain") {
		t.Fatalf("an edit to an old row: %v", err)
	}
}
