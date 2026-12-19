package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Memory is one persistent memory item.
type Memory struct {
	ID        int64     `json:"id"`
	Workspace string    `json:"workspace"`
	Kind      string    `json:"kind"` // episode, fact, decision, bug, preference, skill, lesson
	Content   string    `json:"content"`
	Tags      []string  `json:"tags,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Score     float64   `json:"score"`
	Uses      int       `json:"uses"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used,omitempty"`
}

// AddMemory stores a memory. An identical memory in the same workspace is
// reinforced instead of duplicated. Returns the memory id.
func (s *Store) AddMemory(ctx context.Context, m *Memory) (int64, error) {
	return addMemory(ctx, s.db, m)
}

// execer is what a statement needs: the database or a transaction.
type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// AddMemoryForProof stores a memory and puts it forward for proof as
// proofKind (ref is its id), both or neither: a memory stored without its
// proof row would look like one a person wrote.
func (s *Store) AddMemoryForProof(ctx context.Context, m *Memory, proofKind, contentHash string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := addMemory(ctx, tx, m)
	if err != nil {
		return 0, err
	}
	if err := proposeProof(ctx, tx, m.Workspace, proofKind, strconv.FormatInt(id, 10), contentHash); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func addMemory(ctx context.Context, db execer, m *Memory) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, `SELECT id FROM memories WHERE workspace=? AND kind=? AND content=?`, m.Workspace, m.Kind, m.Content).Scan(&id)
	if err == nil {
		_, err = db.ExecContext(ctx, `UPDATE memories SET score = score + 0.5, created_at=? WHERE id=?`, time.Now().UnixMilli(), id)
		return id, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if m.Score == 0 {
		m.Score = 1
	}
	res, err := db.ExecContext(ctx, `INSERT INTO memories(workspace,kind,content,tags,session_id,score,created_at) VALUES(?,?,?,?,?,?,?)`,
		m.Workspace, m.Kind, m.Content, strings.Join(m.Tags, ","), m.SessionID, m.Score, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListMemories returns memories of a workspace (all kinds when kinds is empty), newest first.
func (s *Store) ListMemories(ctx context.Context, workspace string, kinds []string, limit int) ([]Memory, error) {
	if limit <= 0 {
		limit = 500
	}
	q := `SELECT id,workspace,kind,content,tags,session_id,score,uses,created_at,last_used FROM memories WHERE workspace=?`
	args := []any{workspace}
	if len(kinds) > 0 {
		q += ` AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	q += ` AND score > 0 ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var tags string
		var c, l int64
		if err := rows.Scan(&m.ID, &m.Workspace, &m.Kind, &m.Content, &tags, &m.SessionID, &m.Score, &m.Uses, &c, &l); err != nil {
			return nil, err
		}
		if tags != "" {
			m.Tags = strings.Split(tags, ",")
		}
		m.CreatedAt = time.UnixMilli(c)
		if l > 0 {
			m.LastUsed = time.UnixMilli(l)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LinkMemories records a relation between two memories (graph edge).
func (s *Store) LinkMemories(ctx context.Context, from, to int64, relation string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO memory_links(from_id,to_id,relation) VALUES(?,?,?)`, from, to, relation)
	return err
}

// LinkedMemories returns ids linked to id in either direction.
func (s *Store) LinkedMemories(ctx context.Context, id int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT to_id FROM memory_links WHERE from_id=? UNION SELECT from_id FROM memory_links WHERE to_id=?`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// TouchMemories marks memories as used now.
func (s *Store) TouchMemories(ctx context.Context, ids []int64) error {
	now := time.Now().UnixMilli()
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE memories SET uses=uses+1, last_used=? WHERE id=?`, now, id); err != nil {
			return err
		}
	}
	return nil
}

// AdjustMemoryScore adds delta to a memory's score (reinforcement). Memories at or below 0 are hidden.
func (s *Store) AdjustMemoryScore(ctx context.Context, id int64, delta float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE memories SET score = MIN(score + ?, 10) WHERE id=?`, delta, id)
	return err
}

// DeleteMemory removes a memory.
func (s *Store) DeleteMemory(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM memories WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
