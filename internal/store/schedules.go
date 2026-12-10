package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const schemaSchedules = `
CREATE TABLE IF NOT EXISTS schedules (
  name TEXT PRIMARY KEY,
  cron TEXT NOT NULL,
  workspace TEXT NOT NULL,
  task TEXT NOT NULL,
  permission TEXT NOT NULL DEFAULT 'read-only',
  mode TEXT NOT NULL DEFAULT '',
  budget_usd REAL NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  last_run INTEGER NOT NULL DEFAULT 0,
  last_session TEXT NOT NULL DEFAULT '',
  last_result TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT ''
);
`

// Schedule is a task Kite starts on a cron schedule while `kite serve` runs.
type Schedule struct {
	Name       string    `json:"name"`
	Cron       string    `json:"cron"`
	Workspace  string    `json:"workspace"`
	Task       string    `json:"task"`
	Permission string    `json:"permission"`
	Mode       string    `json:"mode,omitempty"`
	BudgetUSD  float64   `json:"budget_usd"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
	// LastRun is when it last started or tried to; zero when never.
	LastRun     time.Time `json:"last_run,omitempty"`
	LastSession string    `json:"last_session,omitempty"`
	// LastResult is "started", "skipped" (the previous run was still going)
	// or "failed" (it could not start; LastError says why).
	LastResult string `json:"last_result,omitempty"`
	LastError  string `json:"last_error,omitempty"`
}

// ErrExists is returned when a name is already taken.
var ErrExists = errors.New("already exists")

const scheduleCols = `name,cron,workspace,task,permission,mode,budget_usd,enabled,created_at,last_run,last_session,last_result,last_error`

func scanSchedule(row interface{ Scan(...any) error }) (*Schedule, error) {
	var sc Schedule
	var enabled int
	var created, last int64
	if err := row.Scan(&sc.Name, &sc.Cron, &sc.Workspace, &sc.Task, &sc.Permission, &sc.Mode, &sc.BudgetUSD, &enabled, &created, &last,
		&sc.LastSession, &sc.LastResult, &sc.LastError); err != nil {
		return nil, err
	}
	sc.Enabled, sc.CreatedAt = enabled != 0, time.UnixMilli(created)
	if last > 0 {
		sc.LastRun = time.UnixMilli(last)
	}
	return &sc, nil
}

// AddSchedule stores a new schedule; ErrExists when the name is taken.
func (s *Store) AddSchedule(ctx context.Context, sc *Schedule) error {
	if sc.CreatedAt.IsZero() {
		sc.CreatedAt = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schedules(name,cron,workspace,task,permission,mode,budget_usd,enabled,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		sc.Name, sc.Cron, sc.Workspace, sc.Task, sc.Permission, sc.Mode, sc.BudgetUSD, boolInt(sc.Enabled), sc.CreatedAt.UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrExists
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetSchedule returns one schedule; ErrNotFound when there is none.
func (s *Store) GetSchedule(ctx context.Context, name string) (*Schedule, error) {
	sc, err := scanSchedule(s.db.QueryRowContext(ctx, `SELECT `+scheduleCols+` FROM schedules WHERE name=?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sc, err
}

// ListSchedules returns every schedule by name.
func (s *Store) ListSchedules(ctx context.Context) ([]*Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+scheduleCols+` FROM schedules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// DeleteSchedule removes a schedule; false when there was none.
func (s *Store) DeleteSchedule(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM schedules WHERE name=?`, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetScheduleEnabled turns a schedule on or off; false when there is none.
func (s *Store) SetScheduleEnabled(ctx context.Context, name string, enabled bool) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE schedules SET enabled=? WHERE name=?`, boolInt(enabled), name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClaimScheduleRun records that a schedule's run for minute at begins. It
// returns false when that minute was already claimed, so two processes (or a
// tick that comes twice) never start the same run twice.
func (s *Store) ClaimScheduleRun(ctx context.Context, name string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE schedules SET last_run=?, last_result='', last_error='' WHERE name=? AND last_run<?`,
		at.UnixMilli(), name, at.UnixMilli())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FinishScheduleRun records how a claimed run went.
func (s *Store) FinishScheduleRun(ctx context.Context, name, session, result, errText string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE schedules SET last_session=CASE WHEN ?='' THEN last_session ELSE ? END, last_result=?, last_error=? WHERE name=?`,
		session, session, result, errText, name)
	return err
}
