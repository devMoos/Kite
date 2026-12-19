// Package store persists sessions, messages, events, usage, audit records,
// memory and API keys in a local SQLite database (pure Go, no cgo).
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the database.
type Store struct {
	db *sql.DB
	// chainKey is the key of the audit chain's HMAC, from the vault; nil
	// while the vault is not open (UseAuditKey)
	chainMu   sync.Mutex
	chainKey  []byte
	chainSeal *ChainMark // the first seal, as recorded in the vault
}

// Open opens (and migrates) the database at path. Use ":memory:" for tests.
func Open(path string) (*Store, error) {
	dsn := path
	// Transactions begin IMMEDIATE: one that reads and then writes would
	// otherwise fail with SQLITE_BUSY_SNAPSHOT when another connection (a
	// parallel subagent, another kite process) commits in between, and
	// busy_timeout does not cover that case.
	if path != ":memory:" {
		dsn = "file:" + path + "?_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	} else {
		dsn = "file::memory:?cache=shared&_pragma=foreign_keys(1)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	s := &Store{db: db}
	if err := s.migrate(path); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  parent_id TEXT,
  title TEXT NOT NULL DEFAULT '',
  workspace TEXT NOT NULL,
  mode TEXT NOT NULL,
  permission TEXT NOT NULL,
  status TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'idle',
  spec TEXT NOT NULL DEFAULT '',
  api_key_id TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (session_id, seq)
);
CREATE TABLE IF NOT EXISTS events (
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  type TEXT NOT NULL,
  ts INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (session_id, seq)
);
CREATE TABLE IF NOT EXISTS usage (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  model TEXT NOT NULL,
  provider TEXT NOT NULL,
  prompt_tokens INTEGER NOT NULL,
  cached_tokens INTEGER NOT NULL,
  completion_tokens INTEGER NOT NULL,
  cost_usd REAL NOT NULL,
  latency_ms INTEGER NOT NULL,
  off_peak INTEGER NOT NULL DEFAULT 0,
  estimated INTEGER NOT NULL DEFAULT 0,
  api_key_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS usage_session ON usage(session_id);
CREATE INDEX IF NOT EXISTS usage_ts ON usage(ts);
CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  tool TEXT NOT NULL,
  kind TEXT NOT NULL,
  summary TEXT NOT NULL,
  decision TEXT NOT NULL,
  reason TEXT NOT NULL,
  decided_by TEXT NOT NULL,
  outcome TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_session ON audit(session_id);
CREATE TABLE IF NOT EXISTS checkpoints (
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  ts INTEGER NOT NULL,
  state TEXT NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (session_id, seq)
);
CREATE TABLE IF NOT EXISTS memories (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace TEXT NOT NULL,
  kind TEXT NOT NULL,
  content TEXT NOT NULL,
  tags TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  score REAL NOT NULL DEFAULT 1,
  uses INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  last_used INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS memories_ws ON memories(workspace, kind);
CREATE TABLE IF NOT EXISTS memory_links (
  from_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  to_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  relation TEXT NOT NULL,
  PRIMARY KEY (from_id, to_id, relation)
);
CREATE TABLE IF NOT EXISTS api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  prefix TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  last_used INTEGER NOT NULL DEFAULT 0,
  revoked INTEGER NOT NULL DEFAULT 0
);
`

// A migration is one numbered step of the schema. Steps are only ever added
// at the end, and each one is safe to run on a database that already has it
// (databases from before schema_migrations have some of them).
type migration struct {
	name string
	run  func(s *Store) error
}

var migrations = []migration{
	{"base tables", func(s *Store) error {
		for _, q := range []string{schema, schemaExtras, schemaSchedules} {
			if _, err := s.db.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}},
	{"api_keys.created_by", func(s *Store) error {
		return s.addColumn("api_keys", "created_by", "TEXT NOT NULL DEFAULT ''")
	}},
	{"api_keys.budget_usd_daily", func(s *Store) error {
		return s.addColumn("api_keys", "budget_usd_daily", "REAL NOT NULL DEFAULT 0")
	}},
	{"audit chain", func(s *Store) error {
		if _, err := s.db.Exec(schemaAuditChain); err != nil {
			return err
		}
		return s.anchorAudit()
	}},
	{"api_keys.role", func(s *Store) error {
		return s.addColumn("api_keys", "role", "TEXT NOT NULL DEFAULT ''")
	}},
	{"tenants", func(s *Store) error {
		if err := s.addColumn("api_keys", "tenant", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		_, err := s.db.Exec(schemaKeyScope)
		return err
	}},
	{"passwords", func(s *Store) error {
		_, err := s.db.Exec(schemaPasswords)
		return err
	}},
	{"signins", func(s *Store) error {
		_, err := s.db.Exec(schemaSignins)
		return err
	}},
	{"invites", func(s *Store) error {
		_, err := s.db.Exec(schemaInvites)
		return err
	}},
	{"signin_devices", func(s *Store) error {
		for _, c := range [][2]string{{"created_at", "INTEGER NOT NULL DEFAULT 0"}, {"device", "TEXT NOT NULL DEFAULT ''"}, {"ip", "TEXT NOT NULL DEFAULT ''"}} {
			if err := s.addColumn("signins", c[0], c[1]); err != nil {
				return err
			}
		}
		return nil
	}},
	{"proofs", func(s *Store) error {
		_, err := s.db.Exec(schemaProofs)
		return err
	}},
	{"proof_failures", func(s *Store) error {
		return s.addColumn("proofs", "failures", "INTEGER NOT NULL DEFAULT 0")
	}},
	{"proof_baselines", func(s *Store) error {
		_, err := s.db.Exec(schemaProofBaselines)
		return err
	}},
	{"proof_baseline_uses", func(s *Store) error {
		return s.addColumn("proof_baselines", "uses", "INTEGER NOT NULL DEFAULT 0")
	}},
	{"hook_deliveries", func(s *Store) error {
		_, err := s.db.Exec(schemaDeliveries)
		return err
	}},
	{"account_unlocks", func(s *Store) error {
		_, err := s.db.Exec(schemaUnlocks)
		return err
	}},
	{"audit_chain.keyed", func(s *Store) error {
		return s.addColumn("audit_chain", "keyed", "INTEGER NOT NULL DEFAULT 0")
	}},
}

// SchemaVersion is the schema this binary reads and writes.
var SchemaVersion = len(migrations)

// ErrNewerSchema is returned by Open for a database a newer Kite has written.
var ErrNewerSchema = errors.New("the database was written by a newer Kite")

// schemaVersion is the last migration applied to the database, and whether
// the database holds anything yet.
func (s *Store) schemaVersion() (version int, hasData bool, err error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sessions'`).Scan(&n); err != nil {
		return 0, false, err
	}
	hasData = n > 0
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&n); err != nil {
		return 0, false, err
	}
	if n == 0 {
		return 0, hasData, nil
	}
	err = s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&version)
	return version, hasData, err
}

// migrate brings the database to SchemaVersion. A database with data is
// copied first (kite.db.before-schema-N beside it), so a bad step can be
// undone by putting the copy back. A database from a newer Kite is refused
// untouched: an older binary would not know what the newer one stored.
func (s *Store) migrate(path string) error {
	have, hasData, err := s.schemaVersion()
	if err != nil {
		return err
	}
	if have > SchemaVersion {
		return fmt.Errorf("%w (its schema is %d, this Kite knows %d): update Kite, or put back a copy from before the update (kite.db.before-schema-%d)", ErrNewerSchema, have, SchemaVersion, have)
	}
	if have == SchemaVersion {
		return nil
	}
	if hasData && path != ":memory:" {
		backup := fmt.Sprintf("%s.before-schema-%d", path, SchemaVersion)
		if _, statErr := os.Stat(backup); errors.Is(statErr, os.ErrNotExist) {
			// VACUUM INTO writes a consistent copy, the write-ahead log included
			if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
				return fmt.Errorf("copy the database before changing its schema: %w", err)
			}
			// a copy keeps what was deleted from the database later: only
			// the newest two stay
			_, _ = PruneSchemaBackups(path, KeepSchemaBackups)
		}
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		return err
	}
	for i := have; i < len(migrations); i++ {
		m := migrations[i]
		if err := m.run(s); err != nil {
			return fmt.Errorf("schema step %d (%s): %w", i+1, m.name, err)
		}
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version,name,applied_at) VALUES(?,?,?)`, i+1, m.name, time.Now().UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// addColumn adds a column to a table that an older Kite created without it.
func (s *Store) addColumn(table, column, def string) error {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		if n == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def)
	return err
}

// NewID returns a random identifier with a prefix.
func NewID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// Session statuses.
const (
	StatusIdle    = "idle"
	StatusRunning = "running"
	StatusDone    = "done"
	// StatusUnverified: the run ended without a check that could pass or fail.
	StatusUnverified = "unverified"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
)

// Session is one conversation / task thread.
type Session struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parent_id,omitempty"`
	Title      string    `json:"title"`
	Workspace  string    `json:"workspace"`
	Mode       string    `json:"mode"`
	Permission string    `json:"permission"`
	Status     string    `json:"status"`
	State      string    `json:"state"`
	Spec       string    `json:"spec,omitempty"`
	APIKeyID   string    `json:"api_key_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	CostUSD    float64   `json:"cost_usd"`
}

// CreateSession inserts a session (ID generated when empty).
func (s *Store) CreateSession(ctx context.Context, sess *Session) error {
	if sess.ID == "" {
		sess.ID = NewID("ses")
	}
	now := time.Now()
	sess.CreatedAt, sess.UpdatedAt = now, now
	if sess.Status == "" {
		sess.Status = StatusIdle
	}
	if sess.State == "" {
		sess.State = "idle"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id,parent_id,title,workspace,mode,permission,status,state,spec,api_key_id,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, sess.ID, sess.ParentID, sess.Title, sess.Workspace, sess.Mode, sess.Permission,
		sess.Status, sess.State, sess.Spec, sess.APIKeyID, now.UnixMilli(), now.UnixMilli())
	return err
}

// UpdateSession saves mutable fields.
func (s *Store) UpdateSession(ctx context.Context, sess *Session) error {
	sess.UpdatedAt = time.Now()
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET title=?, mode=?, permission=?, status=?, state=?, spec=?, updated_at=? WHERE id=?`,
		sess.Title, sess.Mode, sess.Permission, sess.Status, sess.State, sess.Spec, sess.UpdatedAt.UnixMilli(), sess.ID)
	return err
}

const sessionCols = `s.id, COALESCE(s.parent_id,''), s.title, s.workspace, s.mode, s.permission, s.status, s.state, s.spec, s.api_key_id, s.created_at, s.updated_at,
	COALESCE((SELECT SUM(cost_usd) FROM usage u WHERE u.session_id = s.id), 0)`

func scanSession(row interface{ Scan(...any) error }) (*Session, error) {
	var sess Session
	var c, u int64
	if err := row.Scan(&sess.ID, &sess.ParentID, &sess.Title, &sess.Workspace, &sess.Mode, &sess.Permission, &sess.Status,
		&sess.State, &sess.Spec, &sess.APIKeyID, &c, &u, &sess.CostUSD); err != nil {
		return nil, err
	}
	sess.CreatedAt, sess.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
	return &sess, nil
}

// ErrNotFound is returned for missing rows.
var ErrNotFound = errors.New("not found")

// ErrBadCursor is returned for a page cursor this store did not issue.
var ErrBadCursor = errors.New("not a page cursor")

// GetSession loads a session by ID or unique ID prefix.
func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sessionCols+` FROM sessions s WHERE s.id = ? OR s.id LIKE ? ORDER BY s.id = ? DESC LIMIT 2`, id, id+"%", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, sess)
	}
	if len(found) == 0 {
		return nil, ErrNotFound
	}
	if len(found) > 1 && found[0].ID != id {
		return nil, fmt.Errorf("session prefix %q is ambiguous", id)
	}
	return found[0], nil
}

// ListSessions returns recent top-level sessions, newest first.
func (s *Store) ListSessions(ctx context.Context, limit int, apiKeyID string) ([]*Session, error) {
	if limit <= 0 {
		limit = 20
	}
	q := `SELECT ` + sessionCols + ` FROM sessions s WHERE COALESCE(s.parent_id,'') = ''`
	args := []any{}
	if apiKeyID != "" {
		// a key sees its own sessions and those nobody owns (started from the CLI)
		q += ` AND s.api_key_id IN (SELECT id FROM key_scope WHERE viewer = ?)`
		args = append(args, apiKeyID)
	}
	q += ` ORDER BY s.updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// LatestSession returns the most recently updated session for a workspace.
func (s *Store) LatestSession(ctx context.Context, workspace string) (*Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions s WHERE s.workspace = ? AND COALESCE(s.parent_id,'') = '' ORDER BY s.updated_at DESC LIMIT 1`, workspace)
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sess, err
}

// AppendMessages stores messages after the current last sequence number.
func (s *Store) AppendMessages(ctx context.Context, sessionID string, msgs ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM messages WHERE session_id=?`, sessionID).Scan(&seq); err != nil {
		return err
	}
	for _, m := range msgs {
		seq++
		data, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages(session_id,seq,data) VALUES(?,?,?)`, sessionID, seq, string(data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceMessages rewrites the whole message log (used after compaction).
func (s *Store) ReplaceMessages(ctx context.Context, sessionID string, msgs []any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id=?`, sessionID); err != nil {
		return err
	}
	for i, m := range msgs {
		data, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages(session_id,seq,data) VALUES(?,?,?)`, sessionID, i+1, string(data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LoadMessages returns raw JSON messages in order.
func (s *Store) LoadMessages(ctx context.Context, sessionID string) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM messages WHERE session_id=? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(d))
	}
	return out, rows.Err()
}

// Event is a persisted session event.
type Event struct {
	SessionID string          `json:"session_id"`
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	Time      time.Time       `json:"time"`
	Data      json.RawMessage `json:"data"`
}

// AppendEvent stores an event and returns its sequence number.
func (s *Store) AppendEvent(ctx context.Context, sessionID, typ string, data any) (*Event, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var seq int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO events(session_id,seq,type,ts,data)
		VALUES(?, (SELECT COALESCE(MAX(seq),0)+1 FROM events WHERE session_id=?), ?, ?, ?) RETURNING seq`,
		sessionID, sessionID, typ, now.UnixMilli(), string(raw)).Scan(&seq)
	if err != nil {
		return nil, err
	}
	return &Event{SessionID: sessionID, Seq: seq, Type: typ, Time: now, Data: raw}, nil
}

// ListEvents returns events after a sequence number.
func (s *Store) ListEvents(ctx context.Context, sessionID string, after int64, limit int) ([]*Event, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq,type,ts,data FROM events WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		e := &Event{SessionID: sessionID}
		var ts int64
		var d string
		if err := rows.Scan(&e.Seq, &e.Type, &ts, &d); err != nil {
			return nil, err
		}
		e.Time = time.UnixMilli(ts)
		e.Data = json.RawMessage(d)
		out = append(out, e)
	}
	return out, rows.Err()
}

// UsageRecord is one model call's accounting.
type UsageRecord struct {
	SessionID        string
	Time             time.Time
	Model            string
	Provider         string
	PromptTokens     int
	CachedTokens     int
	CompletionTokens int
	CostUSD          float64
	Latency          time.Duration
	OffPeak          bool
	Estimated        bool
	APIKeyID         string
}

// RecordUsage stores usage.
func (s *Store) RecordUsage(ctx context.Context, u UsageRecord) error {
	if u.Time.IsZero() {
		u.Time = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO usage(session_id,ts,model,provider,prompt_tokens,cached_tokens,completion_tokens,cost_usd,latency_ms,off_peak,estimated,api_key_id)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, u.SessionID, u.Time.UnixMilli(), u.Model, u.Provider, u.PromptTokens, u.CachedTokens,
		u.CompletionTokens, u.CostUSD, u.Latency.Milliseconds(), b2i(u.OffPeak), b2i(u.Estimated), u.APIKeyID)
	return err
}

// CostRow is an aggregate line.
type CostRow struct {
	Key              string  `json:"key"`
	Calls            int     `json:"calls"`
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	AvgLatencyMs     float64 `json:"avg_latency_ms"`
	P95LatencyMs     int64   `json:"p95_latency_ms"`
}

// CacheHitRate is cached / prompt tokens.
func (r CostRow) CacheHitRate() float64 {
	if r.PromptTokens == 0 {
		return 0
	}
	return float64(r.CachedTokens) / float64(r.PromptTokens)
}

// CostFilter narrows cost queries.
type CostFilter struct {
	SessionID string // includes child sessions
	Since     time.Time
	APIKeyID  string
	// VisibleTo limits the rows to what this API key may see: its own usage
	// and usage nobody owns (CLI runs). Empty: no limit.
	VisibleTo string
}

// CostBy aggregates usage by "model", "provider", "day" or "session".
func (s *Store) CostBy(ctx context.Context, group string, f CostFilter) ([]CostRow, error) {
	var key string
	switch group {
	case "model":
		key = "u.model"
	case "provider":
		key = "u.provider"
	case "day":
		key = "strftime('%Y-%m-%d', u.ts/1000, 'unixepoch', 'localtime')"
	case "session":
		key = "COALESCE(NULLIF(s.parent_id,''), u.session_id)"
	case "total":
		key = "'total'"
	default:
		return nil, fmt.Errorf("unknown grouping %q", group)
	}
	where, args := f.where()
	q := fmt.Sprintf(`SELECT %s AS k, COUNT(*), SUM(u.prompt_tokens), SUM(u.cached_tokens), SUM(u.completion_tokens), SUM(u.cost_usd), AVG(u.latency_ms)
		FROM usage u LEFT JOIN sessions s ON s.id = u.session_id %s GROUP BY k ORDER BY SUM(u.cost_usd) DESC`, key, where)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CostRow
	for rows.Next() {
		var r CostRow
		if err := rows.Scan(&r.Key, &r.Calls, &r.PromptTokens, &r.CachedTokens, &r.CompletionTokens, &r.CostUSD, &r.AvgLatencyMs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if group == "model" || group == "provider" || group == "total" {
		for i := range out {
			out[i].P95LatencyMs = s.p95(ctx, group, out[i].Key, f)
		}
	}
	return out, nil
}

func (s *Store) p95(ctx context.Context, group, key string, f CostFilter) int64 {
	where, args := f.where()
	switch group {
	case "model":
		where = addCond(where, "u.model = ?")
		args = append(args, key)
	case "provider":
		where = addCond(where, "u.provider = ?")
		args = append(args, key)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT u.latency_ms FROM usage u LEFT JOIN sessions s ON s.id = u.session_id `+where+` ORDER BY u.latency_ms`, args...)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var lat []int64
	for rows.Next() {
		var v int64
		if rows.Scan(&v) == nil {
			lat = append(lat, v)
		}
	}
	if len(lat) == 0 {
		return 0
	}
	idx := int(float64(len(lat))*0.95+0.5) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lat) {
		idx = len(lat) - 1
	}
	return lat[idx]
}

func (f CostFilter) where() (string, []any) {
	var conds []string
	var args []any
	if f.SessionID != "" {
		conds = append(conds, "(u.session_id = ? OR s.parent_id = ?)")
		args = append(args, f.SessionID, f.SessionID)
	}
	if !f.Since.IsZero() {
		conds = append(conds, "u.ts >= ?")
		args = append(args, f.Since.UnixMilli())
	}
	if f.APIKeyID != "" {
		conds = append(conds, "u.api_key_id = ?")
		args = append(args, f.APIKeyID)
	}
	if f.VisibleTo != "" {
		conds = append(conds, "u.api_key_id IN (SELECT id FROM key_scope WHERE viewer = ?)")
		args = append(args, f.VisibleTo)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func addCond(where, cond string) string {
	if where == "" {
		return "WHERE " + cond
	}
	return where + " AND " + cond
}

// SpentSince sums cost since t.
func (s *Store) SpentSince(ctx context.Context, t time.Time) (float64, error) {
	var v float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd),0) FROM usage WHERE ts >= ?`, t.UnixMilli()).Scan(&v)
	return v, err
}

// AuditRecord is one policy decision.
type AuditRecord struct {
	ID        int64     `json:"id"`
	SessionID string    `json:"session_id"`
	Time      time.Time `json:"time"`
	Tool      string    `json:"tool"`
	Kind      string    `json:"kind"`
	Summary   string    `json:"summary"`
	Decision  string    `json:"decision"`
	Reason    string    `json:"reason"`
	DecidedBy string    `json:"decided_by"` // policy, user, auto
	Outcome   string    `json:"outcome"`
}

// Audit appends an audit record and its chain entry, and returns its id.
func (s *Store) Audit(ctx context.Context, r AuditRecord) (int64, error) {
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `INSERT INTO audit(session_id,ts,tool,kind,summary,decision,reason,decided_by,outcome) VALUES(?,?,?,?,?,?,?,?,?)`,
		r.SessionID, r.Time.UnixMilli(), r.Tool, r.Kind, r.Summary, r.Decision, r.Reason, r.DecidedBy, r.Outcome)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	p := auditPayload{ID: id, SessionID: r.SessionID, TS: r.Time.UnixMilli(), Tool: r.Tool, Kind: r.Kind, Summary: r.Summary,
		Decision: r.Decision, Reason: r.Reason, DecidedBy: r.DecidedBy, Outcome: r.Outcome}
	if err := chainAppend(ctx, tx, s.auditKey(), id, ChainDecision, p); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// SetAuditOutcome records what happened after an allowed action ran. The row
// shows the latest outcome; the chain keeps each one as its own entry.
func (s *Store) SetAuditOutcome(ctx context.Context, id int64, outcome string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE audit SET outcome=? WHERE id=?`, outcome, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if err := chainAppend(ctx, tx, s.auditKey(), id, ChainOutcome, outcomePayload{AuditID: id, Outcome: outcome}); err != nil {
		return err
	}
	return tx.Commit()
}

// ListAudit returns audit records, newest first.
// ListAuditVisible is the audit log across sessions, limited to those the API
// key may see: its own and those nobody owns.
func (s *Store) ListAuditVisible(ctx context.Context, apiKeyID string, limit int) ([]AuditRecord, error) {
	return s.listAudit(ctx, ` WHERE session_id IN (`+visibleSessions+`)`, []any{apiKeyID}, limit)
}

// visibleSessions selects the ids of the sessions an API key may see. Child
// sessions (subagents) follow their parent.
const visibleSessions = `SELECT v.id FROM sessions v LEFT JOIN sessions vp ON vp.id = v.parent_id WHERE COALESCE(NULLIF(vp.api_key_id,''), v.api_key_id) IN (SELECT id FROM key_scope WHERE viewer = ?)`

func (s *Store) ListAudit(ctx context.Context, sessionID string, limit int) ([]AuditRecord, error) {
	if sessionID != "" {
		return s.listAudit(ctx, ` WHERE session_id IN (SELECT id FROM sessions WHERE id=? OR parent_id=?)`, []any{sessionID, sessionID}, limit)
	}
	return s.listAudit(ctx, "", nil, limit)
}

func (s *Store) listAudit(ctx context.Context, where string, args []any, limit int) ([]AuditRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id,session_id,ts,tool,kind,summary,decision,reason,decided_by,outcome FROM audit` + where
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var r AuditRecord
		var ts int64
		if err := rows.Scan(&r.ID, &r.SessionID, &ts, &r.Tool, &r.Kind, &r.Summary, &r.Decision, &r.Reason, &r.DecidedBy, &r.Outcome); err != nil {
			return nil, err
		}
		r.Time = time.UnixMilli(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Checkpoint stores a state-machine snapshot.
func (s *Store) Checkpoint(ctx context.Context, sessionID, state string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO checkpoints(session_id,seq,ts,state,data)
		VALUES(?, (SELECT COALESCE(MAX(seq),0)+1 FROM checkpoints WHERE session_id=?), ?, ?, ?)`,
		sessionID, sessionID, time.Now().UnixMilli(), state, string(raw))
	return err
}

// LastCheckpoint returns the most recent snapshot.
func (s *Store) LastCheckpoint(ctx context.Context, sessionID string) (state string, data json.RawMessage, err error) {
	var d string
	err = s.db.QueryRowContext(ctx, `SELECT state, data FROM checkpoints WHERE session_id=? ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&state, &d)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return state, json.RawMessage(d), err
}

// APIKey is a key for the HTTP API (only the hash is stored).
type APIKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Prefix    string    `json:"prefix"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used,omitempty"`
	Revoked   bool      `json:"revoked"`
	// CreatedBy is the key that made this one over the API; empty for keys
	// made with "kite keys create". Such a key is limited: it cannot make,
	// list or revoke other keys.
	CreatedBy string `json:"created_by,omitempty"`
	Limited   bool   `json:"limited"`
	// BudgetUSDDaily is the most the runs of this key may spend in one day
	// (0: no limit of its own; the global budget still applies).
	BudgetUSDDaily float64 `json:"budget_usd_daily,omitempty"`
	// Role limits what the key may do over the API: RoleViewer reads,
	// RoleOperator also runs and answers sessions, RoleAdmin (or empty, as
	// every key was before roles) does everything.
	Role string `json:"role,omitempty"`
	// Tenant groups keys whose sessions are kept apart from everyone
	// else's. Empty is the installation itself: its keys see their own
	// sessions and those started from the CLI, webhooks and schedules.
	Tenant string `json:"tenant,omitempty"`
}

// schemaKeyScope is the one place that says whose sessions and usage a key
// may see. key_scope(viewer, id) lists, for each key, the owner ids it may
// see: itself; for a key of the installation, also the rows nobody owns;
// for a key of a tenant, also every other key of that tenant.
const schemaKeyScope = `
CREATE VIEW IF NOT EXISTS key_scope(viewer, id) AS
  SELECT k.id, k.id FROM api_keys k
  UNION SELECT k.id, '' FROM api_keys k WHERE k.tenant = ''
  UNION SELECT a.id, b.id FROM api_keys a JOIN api_keys b ON b.tenant = a.tenant WHERE a.tenant <> '';
`

var tenantRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidTenant reports whether a tenant name can be used ("" is the
// installation itself).
func ValidTenant(name string) bool { return name == "" || tenantRE.MatchString(name) }

// KeyMaySee reports whether a key may see what the owner key id owns.
func (s *Store) KeyMaySee(ctx context.Context, keyID, ownerKeyID string) bool {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM key_scope WHERE viewer = ? AND id = ?`, keyID, ownerKeyID).Scan(&one)
	return err == nil
}

// KeyTenant is the tenant of a key ("" for the installation, and for an id
// that is not a key, such as the empty owner of a CLI session).
func (s *Store) KeyTenant(ctx context.Context, keyID string) string {
	var t string
	_ = s.db.QueryRowContext(ctx, `SELECT tenant FROM api_keys WHERE id = ?`, keyID).Scan(&t)
	return t
}

// The roles of an API key.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

// ValidRole reports whether a role is one a key can have ("" means admin).
func ValidRole(role string) bool {
	return role == "" || role == RoleAdmin || role == RoleOperator || role == RoleViewer
}

// SetAPIKeyRole changes a key's role by id or prefix.
func (s *Store) SetAPIKeyRole(ctx context.Context, idOrPrefix, role string) (bool, error) {
	if !ValidRole(role) {
		return false, fmt.Errorf("unknown role %q: admin, operator or viewer", role)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE api_keys SET role=? WHERE id=? OR prefix=?`, role, idOrPrefix, idOrPrefix)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetAPIKeyBudget sets a key's daily limit by id or prefix (0 removes it).
func (s *Store) SetAPIKeyBudget(ctx context.Context, idOrPrefix string, usd float64) (bool, error) {
	if usd < 0 {
		return false, errors.New("a budget cannot be negative")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE api_keys SET budget_usd_daily=? WHERE id=? OR prefix=?`, usd, idOrPrefix, idOrPrefix)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// KeyBudget returns a key's daily limit and what its runs have spent since t.
// It reads the usage table each time, so runs that share a key see each
// other's spend.
func (s *Store) KeyBudget(ctx context.Context, keyID string, t time.Time) (limit, spent float64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT budget_usd_daily FROM api_keys WHERE id=?`, keyID).Scan(&limit)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd),0) FROM usage WHERE api_key_id=? AND ts >= ?`, keyID, t.UnixMilli()).Scan(&spent)
	return limit, spent, err
}

// CreateAPIKey creates a key and returns the plaintext token once.
func (s *Store) CreateAPIKey(ctx context.Context, name string) (*APIKey, string, error) {
	return s.CreateAPIKeyBy(ctx, name, "")
}

// CreateAPIKeyBy creates a key on behalf of another key (by its ID). The new
// key is limited when createdBy is set.
func (s *Store) CreateAPIKeyBy(ctx context.Context, name, createdBy string) (*APIKey, string, error) {
	return s.CreateAPIKeyWith(ctx, name, createdBy, "")
}

// CreateAPIKeyWith is CreateAPIKeyBy for a key with a role.
func (s *Store) CreateAPIKeyWith(ctx context.Context, name, createdBy, role string) (*APIKey, string, error) {
	return s.CreateAPIKeyIn(ctx, "", name, createdBy, role)
}

// CreateAPIKeyIn creates a key of a tenant ("" for the installation). A
// key's tenant is set here and cannot be changed afterwards: that would
// move its sessions between tenants.
func (s *Store) CreateAPIKeyIn(ctx context.Context, tenant, name, createdBy, role string) (*APIKey, string, error) {
	if !ValidTenant(tenant) {
		return nil, "", fmt.Errorf("tenant %q: lower-case letters, digits, - and _, at most 32", tenant)
	}
	if !ValidRole(role) {
		return nil, "", fmt.Errorf("unknown role %q: admin, operator or viewer", role)
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := "kite_" + hex.EncodeToString(raw)
	k := &APIKey{ID: NewID("key"), Name: name, Prefix: token[:13], CreatedAt: time.Now(), CreatedBy: createdBy, Limited: createdBy != "", Role: role, Tenant: tenant}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_keys(id,name,prefix,hash,created_at,created_by,role,tenant) VALUES(?,?,?,?,?,?,?,?)`,
		k.ID, k.Name, k.Prefix, hashToken(token), k.CreatedAt.UnixMilli(), createdBy, role, tenant)
	if err != nil {
		return nil, "", err
	}
	return k, token, nil
}

// VerifyAPIKey returns the key for a token, or ErrNotFound.
func (s *Store) VerifyAPIKey(ctx context.Context, token string) (*APIKey, error) {
	var k APIKey
	var c, l int64
	var rev int
	err := s.db.QueryRowContext(ctx, `SELECT id,name,prefix,created_at,last_used,revoked,created_by,budget_usd_daily,role,tenant FROM api_keys WHERE hash=?`, hashToken(token)).
		Scan(&k.ID, &k.Name, &k.Prefix, &c, &l, &rev, &k.CreatedBy, &k.BudgetUSDDaily, &k.Role, &k.Tenant)
	if errors.Is(err, sql.ErrNoRows) || rev != 0 {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	k.CreatedAt = time.UnixMilli(c)
	k.Limited = k.CreatedBy != ""
	_, _ = s.db.ExecContext(ctx, `UPDATE api_keys SET last_used=? WHERE id=?`, time.Now().UnixMilli(), k.ID)
	return &k, nil
}

// ListAPIKeys returns keys without secrets.
func (s *Store) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,prefix,created_at,last_used,revoked,created_by,budget_usd_daily,role,tenant FROM api_keys ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		var c, l int64
		var rev int
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &c, &l, &rev, &k.CreatedBy, &k.BudgetUSDDaily, &k.Role, &k.Tenant); err != nil {
			return nil, err
		}
		k.CreatedAt = time.UnixMilli(c)
		k.Limited = k.CreatedBy != ""
		if l > 0 {
			k.LastUsed = time.UnixMilli(l)
		}
		k.Revoked = rev != 0
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey disables a key by id or prefix.
func (s *Store) RevokeAPIKey(ctx context.Context, idOrPrefix string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE api_keys SET revoked=1 WHERE id=? OR prefix=?`, idOrPrefix, idOrPrefix)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// APIKeyActive reports whether the key with this ID exists and is not revoked.
func (s *Store) APIKeyActive(ctx context.Context, id string) bool {
	var rev int
	err := s.db.QueryRowContext(ctx, `SELECT revoked FROM api_keys WHERE id=?`, id).Scan(&rev)
	return err == nil && rev == 0
}

// CountActiveAPIKeys returns how many keys are usable.
func (s *Store) CountActiveAPIKeys(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys WHERE revoked=0`).Scan(&n)
	return n, err
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
