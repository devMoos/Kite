package store

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"
)

const schemaExtras = `
CREATE TABLE IF NOT EXISTS notifications (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  read_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS notifications_ts ON notifications(created_at);
CREATE TABLE IF NOT EXISTS workspace_guards (
  workspace TEXT NOT NULL,
  invariant TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  PRIMARY KEY (workspace, invariant)
);
CREATE TABLE IF NOT EXISTS secret_uses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  tool TEXT NOT NULL DEFAULT '',
  target TEXT NOT NULL DEFAULT '',
  ts INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS secret_uses_name ON secret_uses(name, ts);
`

// Notification is something the user should know about: an approval that is
// waiting, a finished or failed run, a broken invariant, a new Kite version.
type Notification struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // approval, done, failed, violation, deferred, update
	SessionID string    `json:"session_id,omitempty"`
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	URL       string    `json:"url,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Read      bool      `json:"read"`
}

// AddNotification stores n. A notification with an ID that already exists is
// left alone; added reports whether a row was written.
func (s *Store) AddNotification(ctx context.Context, n *Notification) (added bool, err error) {
	if n.ID == "" {
		n.ID = NewID("ntf")
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notifications(id,kind,session_id,title,body,url,created_at) VALUES(?,?,?,?,?,?,?)`,
		n.ID, n.Kind, n.SessionID, n.Title, n.Body, n.URL, n.CreatedAt.UnixMilli())
	if err != nil {
		return false, err
	}
	c, _ := res.RowsAffected()
	return c > 0, nil
}

// ListNotifications returns the newest notifications and the unread count.
//
// apiKeyID limits the list to notifications about sessions that key may see
// (its own and those nobody owns); empty lists everything.
func (s *Store) ListNotifications(ctx context.Context, limit int, apiKeyID string) ([]Notification, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	scope, args := notifScope(apiKeyID)
	rows, err := s.db.QueryContext(ctx, `SELECT id,kind,session_id,title,body,url,created_at,read_at FROM notifications WHERE `+scope+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(append([]any{}, args...), limit)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		var n Notification
		var created, read int64
		if err := rows.Scan(&n.ID, &n.Kind, &n.SessionID, &n.Title, &n.Body, &n.URL, &created, &read); err != nil {
			return nil, 0, err
		}
		n.CreatedAt, n.Read = time.UnixMilli(created), read > 0
		out = append(out, n)
	}
	var unread int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE read_at=0 AND `+scope, args...).Scan(&unread)
	return out, unread, rows.Err()
}

func notifScope(apiKeyID string) (string, []any) {
	if apiKeyID == "" {
		return "1=1", nil
	}
	// a notice that belongs to no session is the installation's own
	return `((session_id='' AND '' IN (SELECT id FROM key_scope WHERE viewer = ?)) OR session_id IN (` + visibleSessions + `))`, []any{apiKeyID, apiKeyID}
}

// MarkNotificationsRead marks the given notifications read (all when ids is empty).
func (s *Store) MarkNotificationsRead(ctx context.Context, ids []string, apiKeyID string) error {
	now := time.Now().UnixMilli()
	scope, args := notifScope(apiKeyID)
	if len(ids) == 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE notifications SET read_at=? WHERE read_at=0 AND `+scope, append([]any{now}, args...)...)
		return err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE notifications SET read_at=? WHERE id=? AND read_at=0 AND `+scope, append([]any{now, id}, args...)...); err != nil {
			return err
		}
	}
	return nil
}

// Guard is an invariant remembered for a workspace: every later run there gets it.
type Guard struct {
	Invariant string    `json:"invariant"`
	Source    string    `json:"source,omitempty"` // where it came from, e.g. "denied: $ rm -rf build"
	CreatedAt time.Time `json:"created_at"`
}

// AddGuard remembers an invariant for a workspace.
func (s *Store) AddGuard(ctx context.Context, workspace, invariant, source string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO workspace_guards(workspace,invariant,source,created_at) VALUES(?,?,?,?)`,
		workspace, invariant, source, time.Now().UnixMilli())
	return err
}

// RemoveGuard forgets an invariant of a workspace.
func (s *Store) RemoveGuard(ctx context.Context, workspace, invariant string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workspace_guards WHERE workspace=? AND invariant=?`, workspace, invariant)
	return err
}

// ListGuards returns the invariants remembered for a workspace, oldest first.
func (s *Store) ListGuards(ctx context.Context, workspace string) ([]Guard, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT invariant,source,created_at FROM workspace_guards WHERE workspace=? ORDER BY created_at, invariant`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Guard{}
	for rows.Next() {
		var g Guard
		var ts int64
		if err := rows.Scan(&g.Invariant, &g.Source, &ts); err != nil {
			return nil, err
		}
		g.CreatedAt = time.UnixMilli(ts)
		out = append(out, g)
	}
	return out, rows.Err()
}

// DayStat is one day of activity.
type DayStat struct {
	Day     string  `json:"day"` // YYYY-MM-DD, local time
	Runs    int     `json:"runs"`
	Done    int     `json:"done"`
	Failed  int     `json:"failed"`
	CostUSD float64 `json:"cost_usd"`
	Tokens  int64   `json:"tokens"`
}

// Stats summarises what Kite did in a period.
type Stats struct {
	Days      int `json:"days"`
	Runs      int `json:"runs"`
	Done      int `json:"done"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
	// Unverified runs ended without any check that could pass or fail.
	Unverified    int       `json:"unverified"`
	Verified      int       `json:"verified"`
	VerifiedRate  float64   `json:"verified_rate"` // verified / finished runs
	Repairs       int       `json:"repairs"`
	FilesChanged  int       `json:"files_changed"`
	Actions       int       `json:"actions"`
	Blocked       int       `json:"blocked"` // actions the gate refused
	BlockedByRule int       `json:"blocked_by_invariant"`
	Approvals     int       `json:"approvals"` // decisions made by a person
	CostUSD       float64   `json:"cost_usd"`
	Tokens        int64     `json:"tokens"`
	CacheHitRate  float64   `json:"cache_hit_rate"`
	ModelCalls    int       `json:"model_calls"`
	MedianSeconds float64   `json:"median_seconds"`
	CostPerDone   float64   `json:"cost_per_done_usd"`
	ByDay         []DayStat `json:"by_day"`
}

// Stats computes the summary for the last days days (top-level runs only).
func (s *Store) Stats(ctx context.Context, days int) (*Stats, error) {
	return s.StatsVisible(ctx, days, "")
}

// StatsVisible is Stats over what an API key may see: its own sessions and
// those nobody owns. An empty key counts everything.
func (s *Store) StatsVisible(ctx context.Context, days int, apiKeyID string) (*Stats, error) {
	sessScope, auditScope, usageScope := "", "", ""
	var scopeArgs []any
	if apiKeyID != "" {
		sessScope = ` AND api_key_id IN (SELECT id FROM key_scope WHERE viewer = ?)`
		auditScope = ` AND session_id IN (` + visibleSessions + `)`
		usageScope = ` AND api_key_id IN (SELECT id FROM key_scope WHERE viewer = ?)`
		scopeArgs = []any{apiKeyID}
	}
	with := func(first any) []any { return append([]any{first}, scopeArgs...) }
	if days <= 0 || days > 365 {
		days = 30
	}
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(days - 1))
	since := start.UnixMilli()
	st := &Stats{Days: days}
	byDay := map[string]*DayStat{}
	for i := 0; i < days; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		ds := &DayStat{Day: d}
		byDay[d] = ds
	}
	day := func(ms int64) *DayStat { return byDay[time.UnixMilli(ms).In(now.Location()).Format("2006-01-02")] }

	rows, err := s.db.QueryContext(ctx, `SELECT status, created_at, updated_at FROM sessions WHERE COALESCE(parent_id,'')='' AND created_at>=?`+sessScope, with(since)...)
	if err != nil {
		return nil, err
	}
	var durs []float64
	for rows.Next() {
		var status string
		var created, updated int64
		if err := rows.Scan(&status, &created, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		st.Runs++
		d := day(created)
		if d != nil {
			d.Runs++
		}
		switch status {
		case StatusDone:
			st.Done++
			durs = append(durs, float64(updated-created)/1000)
			if d != nil {
				d.Done++
			}
		case StatusFailed:
			st.Failed++
			if d != nil {
				d.Failed++
			}
		case StatusCancelled:
			st.Cancelled++
		case StatusUnverified:
			st.Unverified++
		}
	}
	rows.Close()
	if len(durs) > 0 {
		sort.Float64s(durs)
		st.MedianSeconds = durs[len(durs)/2]
	}

	// what the runs reported when they finished (the last "done" of each top-level session)
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(json_extract(e.data,'$.verified')),0), COALESCE(SUM(json_extract(e.data,'$.repairs')),0), COALESCE(SUM(json_extract(e.data,'$.files_changed')),0)
		FROM events e JOIN sessions s ON s.id=e.session_id
		WHERE e.type='done' AND COALESCE(s.parent_id,'')='' AND s.created_at>=?`+strings.ReplaceAll(sessScope, "api_key_id", "s.api_key_id")+`
		AND e.seq=(SELECT MAX(seq) FROM events x WHERE x.session_id=e.session_id AND x.type='done')`, with(since)...).Scan(&st.Verified, &st.Repairs, &st.FilesChanged)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if fin := st.Done + st.Failed + st.Unverified; fin > 0 {
		st.VerifiedRate = float64(st.Verified) / float64(fin)
	}

	arows, err := s.db.QueryContext(ctx, `SELECT decision, decided_by, COUNT(*) FROM audit WHERE ts>=?`+auditScope+` GROUP BY decision, decided_by`, with(since)...)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		var decision, by string
		var n int
		if err := arows.Scan(&decision, &by, &n); err != nil {
			arows.Close()
			return nil, err
		}
		st.Actions += n
		if decision == "deny" {
			st.Blocked += n
			if by == "invariant" {
				st.BlockedByRule += n
			}
		}
		if strings.HasPrefix(by, "user") {
			st.Approvals += n
		}
	}
	arows.Close()

	urows, err := s.db.QueryContext(ctx, `SELECT ts, prompt_tokens, cached_tokens, completion_tokens, cost_usd FROM usage WHERE ts>=?`+usageScope, with(since)...)
	if err != nil {
		return nil, err
	}
	var prompt, cached int64
	for urows.Next() {
		var ts, p, c, o int64
		var usd float64
		if err := urows.Scan(&ts, &p, &c, &o, &usd); err != nil {
			urows.Close()
			return nil, err
		}
		st.ModelCalls++
		st.CostUSD += usd
		st.Tokens += p + o
		prompt += p
		cached += c
		if d := day(ts); d != nil {
			d.CostUSD += usd
			d.Tokens += p + o
		}
	}
	urows.Close()
	if prompt > 0 {
		st.CacheHitRate = float64(cached) / float64(prompt)
	}
	if st.Done > 0 {
		st.CostPerDone = st.CostUSD / float64(st.Done)
	}
	for i := 0; i < days; i++ {
		st.ByDay = append(st.ByDay, *byDay[start.AddDate(0, 0, i).Format("2006-01-02")])
	}
	return st, nil
}

// Forecast is what similar earlier runs cost and how long they took.
type Forecast struct {
	Basis       string  `json:"basis"` // "workspace", "mode", "all" or "none"
	Samples     int     `json:"samples"`
	CostUSD     float64 `json:"cost_usd"`      // median
	CostHighUSD float64 `json:"cost_high_usd"` // 90th percentile
	Seconds     float64 `json:"seconds"`
	SecondsHigh float64 `json:"seconds_high"`
	DoneRate    float64 `json:"done_rate"` // share of those runs that ended done
}

// Forecast looks at up to 40 finished top-level runs, preferring the same
// workspace and mode, then the same mode, then any.
func (s *Store) Forecast(ctx context.Context, workspace, mode string) (*Forecast, error) {
	type q struct {
		basis, where string
		args         []any
	}
	for _, c := range []q{
		{"workspace", `s.workspace=? AND s.mode=?`, []any{workspace, mode}},
		{"mode", `s.mode=?`, []any{mode}},
		{"all", `1=1`, nil},
	} {
		rows, err := s.db.QueryContext(ctx, `SELECT s.status, s.updated_at-s.created_at, COALESCE((SELECT SUM(cost_usd) FROM usage u WHERE u.session_id=s.id),0)
			FROM sessions s WHERE COALESCE(s.parent_id,'')='' AND s.status IN ('done','failed','unverified') AND `+c.where+` ORDER BY s.created_at DESC LIMIT 40`, c.args...)
		if err != nil {
			return nil, err
		}
		var costs, secs []float64
		done := 0
		for rows.Next() {
			var status string
			var ms int64
			var usd float64
			if err := rows.Scan(&status, &ms, &usd); err != nil {
				rows.Close()
				return nil, err
			}
			costs, secs = append(costs, usd), append(secs, float64(ms)/1000)
			if status == StatusDone {
				done++
			}
		}
		rows.Close()
		if len(costs) < 3 && c.basis != "all" {
			continue
		}
		if len(costs) == 0 {
			break
		}
		sort.Float64s(costs)
		sort.Float64s(secs)
		p := func(v []float64, f float64) float64 { return v[int(float64(len(v)-1)*f)] }
		return &Forecast{Basis: c.basis, Samples: len(costs), CostUSD: p(costs, .5), CostHighUSD: p(costs, .9),
			Seconds: p(secs, .5), SecondsHigh: p(secs, .9), DoneRate: float64(done) / float64(len(costs))}, nil
	}
	return &Forecast{Basis: "none"}, nil
}

// SecretUse is one use of a vault secret by a run. Only the name is stored,
// never the value.
type SecretUse struct {
	Name      string    `json:"name"`
	SessionID string    `json:"session_id,omitempty"`
	Tool      string    `json:"tool"`
	Target    string    `json:"target"`
	At        time.Time `json:"at"`
}

// RecordSecretUse notes that a run used the secret name for target.
func (s *Store) RecordSecretUse(ctx context.Context, name, sessionID, tool, target string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO secret_uses(name,session_id,tool,target,ts) VALUES(?,?,?,?,?)`,
		name, sessionID, tool, target, time.Now().UnixMilli())
	return err
}

// SecretUsage is the summary of a secret's uses.
type SecretUsage struct {
	Uses int       `json:"uses"`
	Last SecretUse `json:"last"`
}

// SecretUsageByName returns, for every secret that was ever used, how often
// and the most recent use.
func (s *Store) SecretUsageByName(ctx context.Context) (map[string]SecretUsage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, session_id, tool, target, ts FROM secret_uses ORDER BY ts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SecretUsage{}
	for rows.Next() {
		var u SecretUse
		var ts int64
		if err := rows.Scan(&u.Name, &u.SessionID, &u.Tool, &u.Target, &ts); err != nil {
			return nil, err
		}
		u.At = time.UnixMilli(ts)
		x := out[u.Name]
		x.Uses++
		x.Last = u
		out[u.Name] = x
	}
	return out, rows.Err()
}
