package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestSchedules(t *testing.T) {
	llmSrv := writingLLM()
	defer llmSrv.Close()
	// a gate in front of the model holds a run while the test needs it running
	var hold atomic.Bool
	release := make(chan struct{})
	target, _ := url.Parse(llmSrv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hold.Load() {
			<-release
		}
		proxy.ServeHTTP(w, r)
	}))
	defer gate.Close()
	releaseOnce := func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}
	defer releaseOnce()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: gate.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	off := false
	cfg.Updates.Check = &off
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	ctx := context.Background()
	ws := t.TempDir()
	// a path that does not exist cannot be resolved, so it is built on the
	// real one (macOS: /private/var, Windows: long names) to stay inside the roots
	realWS, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}

	// what a schedule may not be
	for _, c := range []struct {
		in   ScheduleInput
		want string
	}{
		{ScheduleInput{Name: "Bad Name", Cron: "@daily", Workspace: ws, Task: "x"}, "name"},
		{ScheduleInput{Name: "a", Cron: "every day", Workspace: ws, Task: "x"}, "five fields"},
		{ScheduleInput{Name: "a", Cron: "@daily", Workspace: ws}, "task"},
		{ScheduleInput{Name: "a", Cron: "@daily", Workspace: filepath.Join(realWS, "missing"), Task: "x"}, "does not exist"},
		{ScheduleInput{Name: "a", Cron: "@daily", Workspace: ws, Task: "x", Permission: "full"}, "at most workspace-write"},
		{ScheduleInput{Name: "a", Cron: "@daily", Workspace: ws, Task: "x", Permission: "root"}, "permission must be"},
		{ScheduleInput{Name: "a", Cron: "@daily", Workspace: ws, Task: "x", BudgetUSD: -1}, "negative"},
	} {
		if _, err := s.AddSchedule(ctx, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.in, err, c.want)
		}
	}
	cfg.Server.WorkspaceRoots = []string{filepath.Join(os.TempDir(), "kite-nothing-here")}
	if _, err := s.AddSchedule(ctx, ScheduleInput{Name: "a", Cron: "@daily", Workspace: ws, Task: "x"}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("workspace outside the roots: %v", err)
	}
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}

	sc, err := s.AddSchedule(ctx, ScheduleInput{Name: "nightly", Cron: "CRON_TZ=UTC 30 2 * * *", Workspace: ws, Task: "write the file", Permission: "workspace-write"})
	if err != nil {
		t.Fatal(err)
	}
	if sc.Permission != "workspace-write" || !sc.Enabled {
		t.Fatalf("stored: %+v", sc)
	}
	if _, err := s.AddSchedule(ctx, ScheduleInput{Name: "nightly", Cron: "@daily", Workspace: ws, Task: "x"}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("duplicate name: %v", err)
	}

	// a minute the cron does not name starts nothing
	s.scheduleTick(ctx, time.Date(2026, 12, 10, 2, 29, 0, 0, time.UTC))
	if got, _ := st.GetSchedule(ctx, "nightly"); !got.LastRun.IsZero() {
		t.Fatalf("ran at the wrong minute: %+v", got)
	}
	// the minute it names starts the task, once
	due := time.Date(2026, 12, 10, 2, 30, 0, 0, time.UTC)
	s.scheduleTick(ctx, due)
	s.scheduleTick(ctx, due)
	got, _ := st.GetSchedule(ctx, "nightly")
	if got.LastResult != "started" || got.LastSession == "" || !got.LastRun.Equal(due) {
		t.Fatalf("after the tick: %+v", got)
	}
	waitIdle(t, s, got.LastSession)
	if b, _ := os.ReadFile(filepath.Join(ws, "out.txt")); string(b) != "new\n" {
		t.Fatalf("the scheduled run did not write: %q", b)
	}
	sess, err := st.GetSession(ctx, got.LastSession)
	// the session holds the real path (macOS: /private/var, Windows: long names)
	if err != nil || sess.Permission != "workspace-write" || filepath.Base(sess.Workspace) != filepath.Base(ws) {
		t.Fatalf("session: %+v %v", sess, err)
	}
	if list, _ := st.ListSessions(ctx, 10, ""); len(list) != 1 {
		t.Fatalf("the second tick of the same minute started another run: %d sessions", len(list))
	}

	// disabled: the tick passes it by
	if ok, _ := st.SetScheduleEnabled(ctx, "nightly", false); !ok {
		t.Fatal("disable")
	}
	s.scheduleTick(ctx, due.Add(24*time.Hour))
	if list, _ := st.ListSessions(ctx, 10, ""); len(list) != 1 {
		t.Fatal("a disabled schedule ran")
	}

	// over HTTP: listing needs a key; changes are local only
	_, token, _ := st.CreateAPIKey(ctx, "test")
	do := func(method, path, remote string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.RemoteAddr = remote
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	const local, remote = "127.0.0.1:5555", "203.0.113.9:5555"
	var listed struct {
		Schedules []struct {
			Name    string     `json:"name"`
			Enabled bool       `json:"enabled"`
			NextRun *time.Time `json:"next_run"`
		} `json:"schedules"`
	}
	if rec := do("GET", "/schedules", remote, nil); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &listed) != nil || len(listed.Schedules) != 1 || listed.Schedules[0].NextRun != nil {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := do("PATCH", "/schedules/nightly", remote, map[string]any{"enabled": true}); rec.Code != 403 {
		t.Fatalf("remote change: %d", rec.Code)
	}
	if rec := do("POST", "/schedules", remote, map[string]any{"name": "x", "cron": "@daily", "workspace": ws, "task": "x"}); rec.Code != 403 {
		t.Fatalf("remote add: %d", rec.Code)
	}
	if rec := do("PATCH", "/schedules/nightly", local, map[string]any{"enabled": true}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"next_run"`) {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/schedules", local, map[string]any{"name": "weekly", "cron": "@weekly", "workspace": ws, "task": "check", "permission": "full"}); rec.Code != 400 {
		t.Fatalf("full over HTTP: %d", rec.Code)
	}
	if rec := do("POST", "/schedules", local, map[string]any{"name": "weekly", "cron": "@weekly", "workspace": ws, "task": "write the file"}); rec.Code != 201 || strings.Contains(rec.Body.String(), "last_run") || !strings.Contains(rec.Body.String(), "next_run") {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	var runs struct {
		Schedules []struct {
			Name    string     `json:"name"`
			LastRun *time.Time `json:"last_run"`
		} `json:"schedules"`
	}
	_ = json.Unmarshal(do("GET", "/schedules", local, nil).Body.Bytes(), &runs)
	for _, x := range runs.Schedules {
		if (x.Name == "nightly") != (x.LastRun != nil) || x.LastRun != nil && !x.LastRun.Equal(due) {
			t.Fatalf("last_run of %s: %v", x.Name, x.LastRun)
		}
	}
	hold.Store(true)
	rec := do("POST", "/schedules/weekly/run", local, nil)
	var started struct {
		SessionID string `json:"session_id"`
	}
	if rec.Code != 202 || json.Unmarshal(rec.Body.Bytes(), &started) != nil || started.SessionID == "" {
		t.Fatalf("run now: %d %s", rec.Code, rec.Body)
	}
	// while it is still going (held at the model), another start is skipped
	if !s.Busy(started.SessionID) {
		t.Fatal("the held run is not busy")
	}
	if rec := do("POST", "/schedules/weekly/run", local, nil); rec.Code != 409 {
		t.Errorf("second run while busy: %d %s", rec.Code, rec.Body)
	}
	if got, _ := st.GetSchedule(ctx, "weekly"); got.LastResult != "skipped" || got.LastSession != started.SessionID {
		t.Errorf("after the skipped start: %+v", got)
	}
	hold.Store(false)
	releaseOnce()
	waitIdle(t, s, started.SessionID)
	if sess, _ := st.GetSession(ctx, started.SessionID); sess.Permission != "read-only" {
		t.Fatalf("default permission: %s", sess.Permission)
	}
	if rec := do("POST", "/schedules/none/run", local, nil); rec.Code != 404 {
		t.Fatalf("run a missing schedule: %d", rec.Code)
	}
	if rec := do("DELETE", "/schedules/weekly", local, nil); rec.Code != 200 {
		t.Fatalf("remove: %d", rec.Code)
	}
	if rec := do("DELETE", "/schedules/weekly", local, nil); rec.Code != 404 {
		t.Fatalf("remove twice: %d", rec.Code)
	}
}

func waitIdle(t *testing.T, s *Server, id string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for s.Busy(id) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
