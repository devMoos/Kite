package store

import (
	"context"
	"crypto/hmac"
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
//
// A hash alone can be recomputed by whoever edits the database. With the
// vault open, entries are an HMAC under a key derived from the vault's
// master key (keyed = 1), which someone with only the database cannot make.
// The first keyed entry seals the chain as it was (ChainSeal, its payload
// the head before it), and so does the first one after a stretch written
// while the vault was locked: a later edit of anything before a keyed entry
// breaks that entry's HMAC. Only unkeyed entries after the last keyed one
// stay open to such an edit, and VerifyAudit counts them.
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
	ChainSeal     = "seal"     // the head of the chain before the vault's key was first used on it
)

// ChainEntry is one entry of the audit chain.
type ChainEntry struct {
	Seq     int64  `json:"seq"`
	AuditID int64  `json:"audit_id"`
	Kind    string `json:"kind"`
	Payload string `json:"payload"`
	Prev    string `json:"prev"`
	Hash    string `json:"hash"`
	Keyed   bool   `json:"keyed,omitempty"`
}

func chainHash(prev, kind, payload string) string {
	sum := sha256.Sum256([]byte(prev + "\n" + kind + "\n" + payload))
	return hex.EncodeToString(sum[:])
}

// entryHash is an entry's hash: an HMAC under key, or a plain hash without one.
func entryHash(key []byte, prev, kind, payload string) string {
	if key == nil {
		return chainHash(prev, kind, payload)
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(prev + "\n" + kind + "\n" + payload))
	return hex.EncodeToString(m.Sum(nil))
}

type sealPayload struct {
	Head string `json:"head"`
}

func (s *Store) auditKey() []byte {
	s.chainMu.Lock()
	defer s.chainMu.Unlock()
	return s.chainKey
}

// ChainMark names one entry of the chain: its sequence number and hash.
type ChainMark struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// FirstSeal is the chain's first seal, the entry where the vault's key was
// first used. Kept outside the database (in the vault), it shows a chain
// rebuilt from scratch without the key: the rebuilt one has no such entry.
func (s *Store) FirstSeal(ctx context.Context) (ChainMark, error) {
	var m ChainMark
	err := s.db.QueryRowContext(ctx, `SELECT seq, hash FROM audit_chain WHERE kind=? AND keyed=1 ORDER BY seq LIMIT 1`, ChainSeal).Scan(&m.Seq, &m.Hash)
	return m, err
}

// RequireSeal makes VerifyAudit check that the chain still holds the seal
// that was recorded outside the database.
func (s *Store) RequireSeal(m ChainMark) {
	s.chainMu.Lock()
	s.chainSeal = &m
	s.chainMu.Unlock()
}

// UseAuditKey keys the audit chain from now on, and seals what is in it
// unkeyed: an old chain when the key is first used, or the entries written
// while the vault was locked.
func (s *Store) UseAuditKey(ctx context.Context, key []byte) error {
	if len(key) < 16 {
		return errors.New("the audit chain key is too short")
	}
	s.chainMu.Lock()
	s.chainKey = append([]byte(nil), key...)
	s.chainMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var head string
	var keyed bool
	err = tx.QueryRowContext(ctx, `SELECT hash, keyed FROM audit_chain ORDER BY seq DESC LIMIT 1`).Scan(&head, &keyed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && keyed {
		return nil
	}
	if err != nil {
		return err
	}
	if err := chainAppend(ctx, tx, key, 0, ChainSeal, sealPayload{Head: head}); err != nil {
		return err
	}
	return tx.Commit()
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

func chainAppend(ctx context.Context, q querier, key []byte, auditID int64, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var prev string
	err = q.QueryRowContext(ctx, `SELECT hash FROM audit_chain ORDER BY seq DESC LIMIT 1`).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	hash := entryHash(key, prev, kind, string(raw))
	if key == nil {
		// also the form of the first entry, written before the keyed column exists
		_, err = q.ExecContext(ctx, `INSERT INTO audit_chain(audit_id,kind,payload,prev,hash) VALUES(?,?,?,?,?)`, auditID, kind, string(raw), prev, hash)
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO audit_chain(audit_id,kind,payload,prev,hash,keyed) VALUES(?,?,?,?,?,1)`, auditID, kind, string(raw), prev, hash)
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
	if err := chainAppend(ctx, tx, nil, 0, ChainAnchor, a); err != nil {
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
	// Unsealed are the newest entries that no keyed entry follows: someone
	// with the database alone could rewrite them. All of them while the
	// vault's key was never used on the chain.
	Unsealed int `json:"unsealed"`
}

// AuditChain returns the chain entries after a sequence number, oldest first.
func (s *Store) AuditChain(ctx context.Context, after int64) ([]ChainEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq,audit_id,kind,payload,prev,hash,keyed FROM audit_chain WHERE seq > ? ORDER BY seq`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChainEntry
	for rows.Next() {
		var e ChainEntry
		if err := rows.Scan(&e.Seq, &e.AuditID, &e.Kind, &e.Payload, &e.Prev, &e.Hash, &e.Keyed); err != nil {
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
	key := s.auditKey()
	for i, e := range chain {
		if want := chain[0].Seq + int64(i); e.Seq != want {
			return v, fmt.Errorf("chain entry %d is missing", want)
		}
		if e.Keyed && key == nil {
			return v, fmt.Errorf("chain entry %d is signed with the vault's key: open the vault (KITE_PASSPHRASE) to check the audit log", e.Seq)
		}
		var k []byte
		if e.Keyed {
			k = key
			v.Unsealed = 0
		} else {
			v.Unsealed++
		}
		if e.Prev != prev || e.Hash != entryHash(k, e.Prev, e.Kind, e.Payload) {
			return v, fmt.Errorf("chain entry %d (audit record #%d) was changed", e.Seq, e.AuditID)
		}
		prev = e.Hash
		switch e.Kind {
		case ChainSeal:
			var p sealPayload
			if json.Unmarshal([]byte(e.Payload), &p) != nil || p.Head != e.Prev || !e.Keyed {
				return v, fmt.Errorf("chain entry %d is not a valid seal", e.Seq)
			}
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
	s.chainMu.Lock()
	seal := s.chainSeal
	s.chainMu.Unlock()
	if seal != nil {
		found := false
		for _, e := range chain {
			found = found || e.Seq == seal.Seq && e.Hash == seal.Hash && e.Keyed && e.Kind == ChainSeal
		}
		if !found {
			return v, fmt.Errorf("the chain no longer holds its first seal (entry %d) that the vault recorded: the audit log was rebuilt", seal.Seq)
		}
	}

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
