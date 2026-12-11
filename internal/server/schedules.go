package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/schedule"
	"github.com/devmoos/kite/internal/store"
)

// ---------- scheduled tasks ----------
//
// A schedule starts a task on a cron expression while `kite serve` runs.
// Runs missed while the server was down are not made up. A schedule may use
// at most workspace-write (and never more than server.max_permission), its
// budget defaults to $1 a run, and a run is skipped while the previous one
// is still going. Listing needs an API key; changing schedules and starting
// one by hand is local only, like webhooks.

// defaultScheduleBudget is the budget of a run when the schedule names none.
const defaultScheduleBudget = 1.0

var scheduleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// ScheduleInput describes a new schedule.
type ScheduleInput struct {
	Name       string  `json:"name"`
	Cron       string  `json:"cron"`
	Workspace  string  `json:"workspace"`
	Task       string  `json:"task"`
	Permission string  `json:"permission"`
	Mode       string  `json:"mode"`
	BudgetUSD  float64 `json:"budget_usd"`
	Disabled   bool    `json:"disabled"`
}

// AddSchedule checks a schedule and stores it.
func (s *Server) AddSchedule(ctx context.Context, in ScheduleInput) (*store.Schedule, error) {
	sc, err := s.checkSchedule(in)
	if err != nil {
		return nil, err
	}
	if err := s.deps.Store.AddSchedule(ctx, sc); err != nil {
		if errors.Is(err, store.ErrExists) {
			return nil, fmt.Errorf("a schedule named %q exists; remove it first", sc.Name)
		}
		return nil, err
	}
	return sc, nil
}

func (s *Server) checkSchedule(in ScheduleInput) (*store.Schedule, error) {
	sc := &store.Schedule{Name: strings.TrimSpace(in.Name), Cron: strings.TrimSpace(in.Cron), Task: strings.TrimSpace(in.Task),
		Permission: in.Permission, Mode: in.Mode, BudgetUSD: in.BudgetUSD, Enabled: !in.Disabled}
	if !scheduleName.MatchString(sc.Name) {
		return nil, errors.New("name: 1 to 40 lowercase letters, digits, - or _")
	}
	if _, err := schedule.Parse(sc.Cron); err != nil {
		return nil, err
	}
	if sc.Task == "" {
		return nil, errors.New("task is required")
	}
	if len(sc.Task) > 8000 {
		return nil, errors.New("task is longer than 8000 characters")
	}
	ws, err := filepath.Abs(strings.TrimSpace(in.Workspace))
	if err != nil || strings.TrimSpace(in.Workspace) == "" {
		return nil, errors.New("workspace is required")
	}
	if err := s.dirInRoots(ws); err != nil {
		return nil, err
	}
	sc.Workspace = ws
	if sc.Permission == "" {
		sc.Permission = "read-only"
	}
	if err := s.schedulePermission(sc.Permission); err != nil {
		return nil, err
	}
	if sc.Mode != "" && !validMode(sc.Mode) {
		return nil, fmt.Errorf("mode must be one of %v", config.Modes)
	}
	if sc.BudgetUSD < 0 {
		return nil, errors.New("budget_usd cannot be negative")
	}
	return sc, nil
}

// dirInRoots checks that ws is a directory inside one of the workspace roots.
// The roots are checked first, and the directory is then looked at through
// os.Root opened on its root, so the look itself cannot leave that root.
func (s *Server) dirInRoots(ws string) error {
	if err := s.checkWorkspace(ws); err != nil {
		return err
	}
	real := filepath.Clean(ws)
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	for _, root := range s.workspaceRoots() {
		rel, err := filepath.Rel(root, real)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			continue
		}
		st, err := r.Stat(rel)
		r.Close()
		if err != nil || !st.IsDir() {
			return errors.New("workspace does not exist or is not a directory")
		}
		return nil
	}
	return errors.New("workspace does not exist or is not a directory")
}

// schedulePermission refuses what a run nobody watches may not have.
func (s *Server) schedulePermission(p string) error {
	r := config.PermissionRank(p)
	if r < 0 {
		return fmt.Errorf("permission must be one of %v", config.Permissions)
	}
	if r > config.PermissionRank("workspace-write") {
		return errors.New("a schedule runs with nobody watching: permission is at most workspace-write")
	}
	if r > config.PermissionRank(s.deps.Config.Server.MaxPermission) {
		return fmt.Errorf("permission %q exceeds server.max_permission %q", p, s.deps.Config.Server.MaxPermission)
	}
	return nil
}

// RunSchedule starts a schedule's task now, whatever its cron says. trigger
// says why ("cron" or "manual"); it goes into the session's log.
func (s *Server) RunSchedule(ctx context.Context, name, trigger string) (store.Session, error) {
	sc, err := s.deps.Store.GetSchedule(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Session{}, fmt.Errorf("no schedule named %q", name)
		}
		return store.Session{}, err
	}
	if trigger != "cron" {
		_, _ = s.deps.Store.ClaimScheduleRun(ctx, name, time.Now())
	}
	return s.runSchedule(ctx, sc, trigger)
}

func (s *Server) runSchedule(ctx context.Context, sc *store.Schedule, trigger string) (store.Session, error) {
	finish := func(sess, result string, err error) {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		_ = s.deps.Store.FinishScheduleRun(context.Background(), sc.Name, sess, result, msg)
	}
	if sc.LastSession != "" && s.Busy(sc.LastSession) {
		err := errors.New("the previous run is still going")
		finish("", "skipped", err)
		return store.Session{}, err
	}
	// checked again at run time: the config may have changed since
	if err := s.schedulePermission(sc.Permission); err != nil {
		finish("", "failed", err)
		return store.Session{}, err
	}
	budget := sc.BudgetUSD
	if budget == 0 {
		budget = defaultScheduleBudget
	}
	rn, sess, _, err := s.launch(ctx, createReq{Workspace: sc.Workspace, Permission: sc.Permission, Mode: sc.Mode, BudgetUSD: budget}, "")
	if err != nil {
		finish("", "failed", err)
		return store.Session{}, err
	}
	rn.agent.Note("schedule", map[string]any{"name": sc.Name, "cron": sc.Cron, "trigger": trigger})
	s.start(rn, sc.Task)
	finish(sess.ID, "started", nil)
	return sess, nil
}

// runScheduler starts every enabled schedule whose cron names the current
// minute, once a minute, until ctx ends.
func (s *Server) runScheduler(ctx context.Context) {
	for {
		now := time.Now()
		next := now.Truncate(time.Minute).Add(time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now) + 200*time.Millisecond):
		}
		s.scheduleTick(ctx, next)
	}
}

// scheduleTick starts the schedules due in the minute that begins at minute.
func (s *Server) scheduleTick(ctx context.Context, minute time.Time) {
	list, err := s.deps.Store.ListSchedules(ctx)
	if err != nil {
		log.Printf("schedules: %v", err)
		return
	}
	for _, sc := range list {
		if !sc.Enabled {
			continue
		}
		spec, err := schedule.Parse(sc.Cron)
		if err != nil || !spec.Matches(minute) {
			continue
		}
		if ok, err := s.deps.Store.ClaimScheduleRun(ctx, sc.Name, minute); err != nil || !ok {
			continue
		}
		if _, err := s.runSchedule(ctx, sc, "cron"); err != nil {
			log.Printf("schedule %s: %v", sc.Name, err)
		}
	}
}

// ---------- HTTP ----------

type scheduleRow struct {
	*store.Schedule
	// LastRun hides the stored one: a schedule that never ran has none
	LastRun *time.Time `json:"last_run,omitempty"`
	NextRun *time.Time `json:"next_run,omitempty"`
	Running bool       `json:"running"`
}

func (s *Server) scheduleRow(sc *store.Schedule) scheduleRow {
	row := scheduleRow{Schedule: sc, Running: sc.LastSession != "" && s.Busy(sc.LastSession)}
	if !sc.LastRun.IsZero() {
		last := sc.LastRun
		row.LastRun = &last
	}
	if spec, err := schedule.Parse(sc.Cron); err == nil && sc.Enabled {
		if n := spec.Next(time.Now()); !n.IsZero() {
			row.NextRun = &n
		}
	}
	return row
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.deps.Store.ListSchedules(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rows := make([]scheduleRow, 0, len(list))
	for _, sc := range list {
		rows = append(rows, s.scheduleRow(sc))
	}
	writeJSON(w, 200, map[string]any{"schedules": rows, "local": s.localRequest(r)})
}

func (s *Server) scheduleLocal(w http.ResponseWriter, r *http.Request) bool {
	if !s.localRequest(r) {
		writeErr(w, 403, "schedules can only be changed from the machine Kite runs on")
		return false
	}
	return true
}

func (s *Server) addScheduleHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.scheduleLocal(w, r) {
		return
	}
	var in ScheduleInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	sc, err := s.AddSchedule(r.Context(), in)
	if err != nil {
		code := 400
		if strings.Contains(err.Error(), "exists") {
			code = 409
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, 201, s.scheduleRow(sc))
}

func (s *Server) removeScheduleHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.scheduleLocal(w, r) {
		return
	}
	ok, err := s.deps.Store.DeleteSchedule(r.Context(), r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such schedule")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) toggleScheduleHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.scheduleLocal(w, r) {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Enabled == nil {
		writeErr(w, 400, `body must be {"enabled": true|false}`)
		return
	}
	ok, err := s.deps.Store.SetScheduleEnabled(r.Context(), r.PathValue("name"), *req.Enabled)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no such schedule")
		return
	}
	sc, err := s.deps.Store.GetSchedule(r.Context(), r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, s.scheduleRow(sc))
}

func (s *Server) runScheduleHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.scheduleLocal(w, r) {
		return
	}
	if _, err := s.deps.Store.GetSchedule(r.Context(), r.PathValue("name")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, 404, "no such schedule")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	sess, err := s.RunSchedule(r.Context(), r.PathValue("name"), "manual")
	if err != nil {
		code := 400
		if strings.Contains(err.Error(), "still going") {
			code = 409
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, 202, map[string]any{"session_id": sess.ID})
}
