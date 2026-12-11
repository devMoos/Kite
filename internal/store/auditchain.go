package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// The audit table can be edited by anyone who can write kite.db. The audit
// chain makes that visible: every decision and every outcome is also written
// as a chain entry that carries the hash of the entry before it. Changing,
// adding or deleting an audit row, or a chain entry, breaks the chain or the
// match between the two, and VerifyAudit names the first record that is off.
//
// The chain cannot show that its newest entries were cut off together with
// their audit rows. For that, keep an exported head (AuditHead) somewhere
// else and check it later with VerifyAuditHead.
const schemaAuditChain = `
CREATE TABLE IF NOT EXISTS audit_chain (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  audit_id INTEGER NOT NULL,
  kind TEXT NOT NULL,
  payload TEXT NOT NULL,
  prev TEXT NOT NULL,
  hash TEXT NOT NULL
);
`

// Kinds of chain entries.
const (
	ChainAnchor   = "anchor"   // where the chain starts: a digest of the audit rows that were there before it
	ChainDecision = "decision" // an audit row as it was written
	ChainOutcome  = "outcome"  // what happened after an allowed action ran
)

// ChainEntry is one entry of the audit chain.
type ChainEntry struct {
	Seq     int64  `json:"seq"`
	AuditID int64  `json:"audit_id"`
	Kind    string `json:"kind"`
	Payload string `json:"payload"`
	Prev    string `json:"prev"`
	Hash    string `json:"hash"`
}

func chainHash(prev, kind, payload string) string {
	sum := sha256.Sum256([]byte(prev + "\n" + kind + "\n" + payload))
	return hex.EncodeToString(sum[:])
}

// auditPayload is an audit row in the fixed form that is hashed.
type auditPayload struct {
	ID        int64  `json:"id"`
	SessionID string `json:"session_id"`
	TS        int64  `json:"ts"`
	Tool      string `json:"tool"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	DecidedBy string `json:"decided_by"`
	Outcome   string `json:"outcome"`
}

type anchorPayload struct {
	LastAuditID int64  `json:"last_audit_id"`
	Rows        int    `json:"rows"`
	Digest      string `json:"digest"`
}

type outcomePayload struct {
	AuditID int64  `json:"audit_id"`
	Outcome string `json:"outcome"`
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func chainAppend(ctx context.Context, q querier, auditID int64, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var prev string
	err = q.QueryRowContext(ctx, `SELECT hash FROM audit_chain ORDER BY seq DESC LIMIT 1`).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO audit_chain(audit_id,kind,payload,prev,hash) VALUES(?,?,?,?,?)`,
		auditID, kind, string(raw), prev, chainHash(prev, kind, string(raw)))
	return err
}

// auditRows reads audit rows in id order, in the hashed form.
func auditRows(ctx context.Context, q querier, where string, args ...any) ([]auditPayload, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,session_id,ts,tool,kind,summary,decision,reason,decided_by,outcome FROM audit`+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auditPayload
	for rows.Next() {
		var p auditPayload
		if err := rows.Scan(&p.ID, &p.SessionID, &p.TS, &p.Tool, &p.Kind, &p.Summary, &p.Decision, &p.Reason, &p.DecidedBy, &p.Outcome); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func digestRows(rows []auditPayload) string {
	h := sha256.New()
	for _, r := range rows {
		raw, _ := json.Marshal(r)
		h.Write(raw)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// anchorAudit starts the chain in a database that has none: the audit rows
// already there are covered by one digest, so later edits to them show too.
func (s *Store) anchorAudit() error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_chain`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	rows, err := auditRows(ctx, tx, "")
	if err != nil {
		return err
	}
	a := anchorPayload{Rows: len(rows), Digest: digestRows(rows)}
	if len(rows) > 0 {
		a.LastAuditID = rows[len(rows)-1].ID
	}
	if err := chainAppend(ctx, tx, 0, ChainAnchor, a); err != nil {
		return err
	}
	return tx.Commit()
}

// AuditVerdict is the result of a successful verification.
type AuditVerdict struct {
	Records  int    `json:"records"`  // audit rows checked
	Entries  int    `json:"entries"`  // chain entries checked
	Anchored int    `json:"anchored"` // rows from before the chain, covered by one digest
	HeadSeq  int64  `json:"head_seq"`
	Head     string `json:"head"`
}

// AuditChain returns the chain entries after a sequence number, oldest first.
func (s *Store) AuditChain(ctx context.Context, after int64) ([]ChainEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq,audit_id,kind,payload,prev,hash FROM audit_chain WHERE seq > ? ORDER BY seq`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChainEntry
	for rows.Next() {
		var e ChainEntry
		if err := rows.Scan(&e.Seq, &e.AuditID, &e.Kind, &e.Payload, &e.Prev, &e.Hash); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// VerifyAudit checks the audit table against its chain. The error names the
// first record that does not hold.
func (s *Store) VerifyAudit(ctx context.Context) (AuditVerdict, error) {
	var v AuditVerdict
	chain, err := s.AuditChain(ctx, 0)
	if err != nil {
		return v, err
	}
	if len(chain) == 0 || chain[0].Kind != ChainAnchor {
		return v, errors.New("the audit chain has no starting anchor: its first entry was removed")
	}
	var anchor anchorPayload
	decisions := map[int64]auditPayload{}
	outcomes := map[int64]string{}
	var order []int64
	prev := ""
	for i, e := range chain {
		if want := chain[0].Seq + int64(i); e.Seq != want {
			return v, fmt.Errorf("chain entry %d is missing", want)
		}
		if e.Prev != prev || e.Hash != chainHash(e.Prev, e.Kind, e.Payload) {
			return v, fmt.Errorf("chain entry %d (audit record #%d) was changed", e.Seq, e.AuditID)
		}
		prev = e.Hash
		switch e.Kind {
		case ChainAnchor:
			if i != 0 || json.Unmarshal([]byte(e.Payload), &anchor) != nil {
				return v, fmt.Errorf("chain entry %d is not a valid anchor", e.Seq)
			}
		case ChainDecision:
			var p auditPayload
			if json.Unmarshal([]byte(e.Payload), &p) != nil || p.ID != e.AuditID {
				return v, fmt.Errorf("chain entry %d does not describe audit record #%d", e.Seq, e.AuditID)
			}
			decisions[p.ID] = p
			order = append(order, p.ID)
		case ChainOutcome:
			var p outcomePayload
			if json.Unmarshal([]byte(e.Payload), &p) != nil || p.AuditID != e.AuditID {
				return v, fmt.Errorf("chain entry %d does not describe audit record #%d", e.Seq, e.AuditID)
			}
			outcomes[p.AuditID] = p.Outcome
		default:
			return v, fmt.Errorf("chain entry %d has an unknown kind %q", e.Seq, e.Kind)
		}
	}
	v.Entries, v.HeadSeq, v.Head = len(chain), chain[len(chain)-1].Seq, prev

	old, err := auditRows(ctx, s.db, ` WHERE id <= ?`, anchor.LastAuditID)
	if err != nil {
		return v, err
	}
	if len(old) != anchor.Rows || digestRows(old) != anchor.Digest {
		return v, fmt.Errorf("the %d audit records from before the chain (up to #%d) were changed", anchor.Rows, anchor.LastAuditID)
	}
	v.Anchored = len(old)

	rows, err := auditRows(ctx, s.db, ` WHERE id > ?`, anchor.LastAuditID)
	if err != nil {
		return v, err
	}
	seen := map[int64]bool{}
	for _, r := range rows {
		want, ok := decisions[r.ID]
		if !ok {
			return v, fmt.Errorf("audit record #%d is not in the chain: it was added outside Kite", r.ID)
		}
		if o, ok := outcomes[r.ID]; ok {
			want.Outcome = o
		}
		if r != want {
			return v, fmt.Errorf("audit record #%d was changed", r.ID)
		}
		seen[r.ID] = true
	}
	for _, id := range order {
		if !seen[id] {
			return v, fmt.Errorf("audit record #%d was deleted", id)
		}
	}
	v.Records = len(rows) + len(old)
	return v, nil
}

// VerifyAuditHead checks that a head taken earlier is still part of the
// chain: the entry with that sequence number still has that hash. It fails
// when the chain was cut back or rebuilt since.
func (s *Store) VerifyAuditHead(ctx context.Context, seq int64, hash string) error {
	var got string
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM audit_chain WHERE seq=?`, seq).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("chain entry %d is gone: the audit log was cut back after the head was taken", seq)
	}
	if err != nil {
		return err
	}
	if got != hash {
		return fmt.Errorf("chain entry %d has another hash than the head: the audit log was rewritten after the head was taken", seq)
	}
	return nil
}

// CountBy counts sessions by status ("sessions") or audit records by
// decision ("audit"), for the metrics endpoint.
func (s *Store) CountBy(ctx context.Context, what string) (map[string]int, error) {
	q := `SELECT status, COUNT(*) FROM sessions WHERE COALESCE(parent_id,'')='' GROUP BY status`
	if what == "audit" {
		q = `SELECT decision, COUNT(*) FROM audit GROUP BY decision`
	}
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}
