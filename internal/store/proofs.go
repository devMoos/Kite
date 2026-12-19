package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/devmoos/kite/internal/proof"
)

const schemaProofs = `
CREATE TABLE IF NOT EXISTS proofs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace TEXT NOT NULL,
  kind TEXT NOT NULL,
  ref TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  state TEXT NOT NULL,
  env_id TEXT NOT NULL DEFAULT '',
  env TEXT NOT NULL DEFAULT '',
  verdict TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(workspace, kind, ref)
);
`

const schemaProofBaselines = `
CREATE TABLE IF NOT EXISTS proof_baselines (
  key TEXT PRIMARY KEY,
  passed INTEGER NOT NULL,
  cost_usd REAL NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
`

// Kinds of artifact a proof is about.
const (
	ProofLesson = "lesson" // ref is the id of a memory
	ProofSkill  = "skill"  // ref is the name of a skill
)

// Proof is the standing of one learned artifact: what it is, the content
// that was judged, where it is in its life and the verdict that put it there.
type Proof struct {
	ID          int64     `json:"id"`
	Workspace   string    `json:"workspace"`
	Kind        string    `json:"kind"`
	Ref         string    `json:"ref"`
	ContentHash string    `json:"content_hash"`
	State       string    `json:"state"`
	EnvID       string    `json:"env_id,omitempty"`
	Env         string    `json:"env,omitempty"`     // JSON of the environment the verdict was reached in
	Verdict     string    `json:"verdict,omitempty"` // JSON of the admission test
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Failures is how many runs in a row failed that were given the
	// artifact while it was admitted.
	Failures int `json:"failures,omitempty"`
}

const proofCols = `id,workspace,kind,ref,content_hash,state,env_id,env,verdict,created_at,updated_at,failures`

func scanProof(row interface{ Scan(...any) error }) (*Proof, error) {
	var p Proof
	var c, u int64
	if err := row.Scan(&p.ID, &p.Workspace, &p.Kind, &p.Ref, &p.ContentHash, &p.State, &p.EnvID, &p.Env, &p.Verdict, &c, &u, &p.Failures); err != nil {
		return nil, err
	}
	p.CreatedAt, p.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
	return &p, nil
}

// ProposeProof puts an artifact forward as a candidate. One that is already
// known with the same content is left as it is. One whose content changed
// is a new artifact under the old name: whatever it was, it is a candidate
// again and its verdict is dropped.
func (s *Store) ProposeProof(ctx context.Context, workspace, kind, ref, contentHash string) (*Proof, error) {
	if err := proposeProof(ctx, s.db, workspace, kind, ref, contentHash); err != nil {
		return nil, err
	}
	return s.Proof(ctx, workspace, kind, ref)
}

func proposeProof(ctx context.Context, db execer, workspace, kind, ref, contentHash string) error {
	now := time.Now().UnixMilli()
	_, err := db.ExecContext(ctx, `INSERT INTO proofs(workspace,kind,ref,content_hash,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(workspace,kind,ref) DO UPDATE SET content_hash=excluded.content_hash, state=excluded.state, env_id='', env='', verdict='', failures=0, updated_at=excluded.updated_at
		WHERE proofs.content_hash<>excluded.content_hash`, workspace, kind, ref, contentHash, proof.Candidate, now, now)
	return err
}

// Proof returns the standing of an artifact, or nil when it was never put
// forward.
func (s *Store) Proof(ctx context.Context, workspace, kind, ref string) (*Proof, error) {
	p, err := scanProof(s.db.QueryRowContext(ctx, `SELECT `+proofCols+` FROM proofs WHERE workspace=? AND kind=? AND ref=?`, workspace, kind, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// ListProofs returns the artifacts of a workspace, newest change first.
func (s *Store) ListProofs(ctx context.Context, workspace string) ([]Proof, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+proofCols+` FROM proofs WHERE workspace=? ORDER BY updated_at DESC, id DESC`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proof
	for rows.Next() {
		p, err := scanProof(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// MoveProof takes an artifact from one state to another, if its life allows
// the step and it is still in the state the caller saw. envID, env and
// verdict replace the stored ones when verdict is not empty.
func (s *Store) MoveProof(ctx context.Context, id int64, from, to, envID, env, verdict string) error {
	if err := proof.Move(from, to); err != nil {
		return err
	}
	// a new state starts a new count of failed runs
	q := `UPDATE proofs SET state=?, updated_at=?, failures=0 WHERE id=? AND state=?`
	args := []any{to, time.Now().UnixMilli(), id, from}
	if verdict != "" {
		q = `UPDATE proofs SET state=?, updated_at=?, failures=0, env_id=?, env=?, verdict=? WHERE id=? AND state=?`
		args = []any{to, time.Now().UnixMilli(), envID, env, verdict, id, from}
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("the artifact is no longer %s", from)
	}
	return nil
}

// ProofRunOutcome counts a run that was given an admitted artifact: a
// failed run adds to its failures in a row, a run that succeeded ends the
// row. It returns the count after, and 0 for an artifact that is not
// admitted or was never put forward.
func (s *Store) ProofRunOutcome(ctx context.Context, workspace, kind, ref string, success bool) (int, error) {
	q := `UPDATE proofs SET failures=failures+1 WHERE workspace=? AND kind=? AND ref=? AND state=?`
	if success {
		q = `UPDATE proofs SET failures=0 WHERE workspace=? AND kind=? AND ref=? AND state=?`
	}
	if _, err := s.db.ExecContext(ctx, q, workspace, kind, ref, proof.Admitted); err != nil {
		return 0, err
	}
	p, err := s.Proof(ctx, workspace, kind, ref)
	if err != nil || p == nil || p.State != proof.Admitted {
		return 0, err
	}
	return p.Failures, nil
}

// BaselineUses is how many admissions may use a remembered baseline before
// it is measured again: a baseline that was a fluke would otherwise stand
// in for a real run in every later admission.
const BaselineUses = 3

// ProofBaseline returns the remembered result of a task run without any
// artifact, under a key that names the task, the model and the version.
// Each call is one use; after BaselineUses it is not ok until it is put
// again.
func (s *Store) ProofBaseline(ctx context.Context, key string) (passed bool, ok bool, err error) {
	var n, uses int
	err = s.db.QueryRowContext(ctx, `SELECT passed, uses FROM proof_baselines WHERE key=?`, key).Scan(&n, &uses)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && uses >= BaselineUses) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE proof_baselines SET uses=uses+1 WHERE key=?`, key); err != nil {
		return false, false, err
	}
	return n != 0, true, nil
}

// PutProofBaseline remembers the result of a task run without any artifact.
func (s *Store) PutProofBaseline(ctx context.Context, key string, passed bool, costUSD float64) error {
	n := 0
	if passed {
		n = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO proof_baselines(key,passed,cost_usd,created_at) VALUES(?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET passed=excluded.passed, cost_usd=excluded.cost_usd, created_at=excluded.created_at, uses=0`, key, n, costUSD, time.Now().UnixMilli())
	return err
}
