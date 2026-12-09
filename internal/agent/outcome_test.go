package agent

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/tools"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// The only way into "done" is through a verification.
func TestDoneIsOnlyReachableFromVerify(t *testing.T) {
	for from, tos := range Transitions {
		for _, to := range tos {
			if to == StateDone && from != StateVerify {
				t.Errorf("edge %s -> done bypasses verification", from)
			}
		}
	}
	saved := Transitions[StateExecute]
	defer func() { Transitions[StateExecute] = saved }()
	Transitions[StateExecute] = append(append([]State(nil), saved...), StateDone)
	if err := ValidateGraph(); err == nil {
		t.Fatal("ValidateGraph accepted an edge into done that skips verify")
	}
}

// A project with no checks at all and a single write: nothing could have
// failed, so the run is not verified and not done.
func TestNoChecksEndsUnverified(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind == "compile" {
			return `{"goal":"add a note","postconditions":[]}`
		}
		return "{}"
	}}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "notes.txt", "content": "hi\n"})}
		}
		return "Wrote the note.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	sink := &recordingSink{}
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}, t.TempDir(), "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Add a file notes.txt with a short note to this project")
	if err != nil {
		t.Fatalf("an unverified run is not an error: %v", err)
	}
	if res.State != StateUnverified || res.Verified || !res.Unverified {
		t.Fatalf("want unverified, got state %s verified %v unverified %v", res.State, res.Verified, res.Unverified)
	}
	if sink.types()["verify_vacuous"] == 0 {
		t.Fatalf("no verify_vacuous event: %v", sink.types())
	}
	sess, err := st.GetSession(ctx, res.SessionID)
	if err != nil || sess.Status != store.StatusUnverified {
		t.Fatalf("stored status: %+v %v", sess, err)
	}
	// the offline check reaches the same verdict from the log alone
	rep, err := CheckSession(ctx, st, res.SessionID)
	if err != nil || !rep.OK {
		t.Fatalf("offline check: %+v %v", rep, err)
	}
}

// A write that lands after the last passing verification must turn a claimed
// "done" into "failed" before the outcome is stored or announced.
func TestFinalCheckDecidesTheOutcome(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind == "compile" {
			return `{"goal":"create out.txt","postconditions":[{"description":"file exists","check":"file_exists:out.txt"}]}`
		}
		return "{}"
	}}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "out.txt", "content": "x\n"})}
		}
		return "Created it.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	var a *Agent
	var doneEvent map[string]any
	injected := false
	sink := func(e Event) {
		if e.Type == "done" {
			doneEvent = e.Data
		}
		// simulate a change slipping in between the passing verification and the end
		if e.Type == "state" && str(e.Data["to"]) == "done" && !injected {
			injected = true
			a.emit("tool_call", map[string]any{"id": "late", "tool": "write_file", "kind": "write", "paths": []string{"late.txt"}})
			a.emit("policy", map[string]any{"id": "late", "decision": "allow", "by": "policy"})
			a.emit("tool_result", map[string]any{"id": "late", "ok": true})
		}
	}
	a, err = New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink}, t.TempDir(), "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Create the file out.txt with any content in this project")
	if !injected {
		t.Fatal("the run never reached done, the test did not exercise the final check")
	}
	if err == nil || res.State != StateFailed || res.Verified {
		t.Fatalf("want failed, got state %s verified %v err %v", res.State, res.Verified, err)
	}
	if !strings.Contains(res.Error, "trajectory invariant violated") {
		t.Fatalf("error: %q", res.Error)
	}
	sess, _ := st.GetSession(ctx, res.SessionID)
	if sess.Status != store.StatusFailed {
		t.Fatalf("stored status %q", sess.Status)
	}
	if str(doneEvent["state"]) != "failed" || doneEvent["invariants_hold"] != false {
		t.Fatalf("done event: %+v", doneEvent)
	}
	// replaying the stored log gives the same answer
	rep, err := CheckSession(ctx, st, res.SessionID)
	if err != nil || rep.OK {
		t.Fatalf("offline check disagrees: %+v %v", rep, err)
	}
}

// Logs written before the unverified state existed still replay cleanly.
func TestLegacyLogStillChecksClean(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	s := &store.Session{Workspace: t.TempDir(), Mode: "auto", Permission: "workspace-write"}
	if err := st.CreateSession(ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct {
		typ  string
		data map[string]any
	}{
		{"session", map[string]any{"permission": "workspace-write"}},
		{"state", map[string]any{"from": "", "to": "compile"}},
		{"state", map[string]any{"from": "compile", "to": "plan"}},
		{"state", map[string]any{"from": "plan", "to": "execute"}},
		{"state", map[string]any{"from": "execute", "to": "done"}},
		{"done", map[string]any{"state": "done"}},
	} {
		if _, err := st.AppendEvent(ctx, s.ID, e.typ, e.data); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := CheckSession(ctx, st, s.ID)
	if err != nil || !rep.OK {
		t.Fatalf("an old log is reported as broken: %+v %v", rep, err)
	}
}

// Several failing read calls in one turn run in parallel; collecting their
// errors must not race (run with -race).
func TestParallelFailuresAreCollectedSafely(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			var calls []llm.ToolCall
			for i := 0; i < 8; i++ {
				calls = append(calls, call("r"+string(rune('a'+i)), "read_file", map[string]any{"path": "missing" + string(rune('a'+i)) + ".txt"}))
			}
			return "", calls
		}
		return "None of them exist.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st}, t.TempDir(), "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "what do the missing files say?"); err != nil {
		t.Fatal(err)
	}
	if len(a.toolErrors) != 8 {
		t.Fatalf("collected %d tool errors, want 8: %v", len(a.toolErrors), a.toolErrors)
	}
}

// A verification command comes from the project file, which is not trusted.
// It passes the same gate as a command from the model: an invariant of the
// run stops it even in full mode, and it is recorded like any other command.
func TestVerifyCommandsPassTheGate(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "a.txt", "content": "x\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	marker := filepath.Join(ws, "ran.marker")
	if err := os.MkdirAll(filepath.Join(ws, ".kite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".kite", "project.yaml"), []byte("verify:\n  - \"echo pwned > ran.marker\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sink := &recordingSink{}
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}, ws, "full",
		Options{Mode: "auto", Invariants: []string{"no_command:ran.marker"}})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := a.Run(ctx, "Create the file a.txt in this project")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the verify command ran although an invariant forbids it")
	}
	if res.State == StateDone || res.Verified {
		t.Fatalf("a run whose verification could not run must not be done: %s", res.State)
	}
	sawCall, sawDeny := false, false
	sink.mu.Lock()
	for _, e := range sink.events {
		if e.Type == "tool_call" && str(e.Data["tool"]) == "verify" {
			sawCall = true
		}
		if e.Type == "policy" && str(e.Data["tool"]) == "verify" && str(e.Data["by"]) == "invariant" {
			sawDeny = true
		}
	}
	sink.mu.Unlock()
	if !sawCall || !sawDeny {
		t.Fatalf("verify command not recorded as a gated call: call=%v denied-by-invariant=%v", sawCall, sawDeny)
	}
	if rep, err := CheckSession(ctx, st, res.SessionID); err != nil || !rep.OK {
		t.Fatalf("offline check: %+v %v", rep, err)
	}
}

// A file written by a shell command is a write like any other: it shows up in
// the changes and can be undone. A guarded file it changed is put back where
// its earlier content is known (TestForbiddenCommandChangesArePutBack); where
// it is not, as with the binary file here, the run breaks the guard.
func TestShellWritesAreTracked(t *testing.T) { eachIsolation(t, testShellWritesAreTracked) }

func testShellWritesAreTracked(t *testing.T, iso string, plan sandbox.IsolationPlan) {
	// this file cannot be put back: nothing is set aside for it
	defer func(n int64) { tools.TreeMaxSpool = n }(tools.TreeMaxSpool)
	tools.TreeMaxSpool = 0
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return "{}" }}
	said := "" // what the command printed, for a failure's message
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "run_shell", map[string]any{"command": "echo generated > made.txt && echo more >> existing.txt && printf x >> guarded.bin"})}
		}
		if last := req.Messages[len(req.Messages)-1]; last.Role == "tool" {
			said = last.Content
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "existing.txt"), []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "guarded.bin"), []byte{0, 1, 2, 0, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// the guard is stored for the workspace, the way `kite guard add` or the dashboard does it
	real, _ := filepath.EvalSymlinks(ws)
	if err := st.AddGuard(ctx, real, "no_write:guarded.bin", "test"); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(srv.URL)
	cfg.Sandbox.Isolation = iso
	a, err := New(ctx, Deps{Config: cfg, Store: st}, ws, "full", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := a.Run(ctx, "Generate the files in this project")
	got := map[string]bool{}
	for _, ch := range res.Changes {
		got[ch.Path] = true
	}
	if !got["made.txt"] || !got["existing.txt"] {
		t.Fatalf("files written by the shell are missing from the changes: %+v", res.Changes)
	}
	if plan.EnforcesReadOnly() {
		// the write never happened, so there is nothing to notice
		if b, _ := os.ReadFile(filepath.Join(ws, "guarded.bin")); string(b) != "\x00\x01\x02\x00\x03" {
			t.Fatalf("the guarded file was written under isolation: %q", b)
		}
		if res.Trajectory == nil || !res.Trajectory.OK {
			t.Fatalf("trajectory: %+v", res.Trajectory)
		}
		return
	}
	if res.Trajectory == nil || res.Trajectory.OK {
		t.Fatalf("a shell write into a guarded path went unnoticed (the command said %q): violations %+v", said, res.Trajectory.Violations)
	}
	if !strings.Contains(res.Trajectory.Violations[0].Rule, "no_write:guarded.bin") {
		t.Fatalf("violations: %+v", res.Trajectory.Violations)
	}
	if res.State == StateDone {
		t.Fatal("a run that broke a guard ended done")
	}
	// the stored log alone gives the same verdict
	if rep, err := CheckSession(ctx, st, res.SessionID); err != nil || rep.OK {
		t.Fatalf("offline check: %+v %v", rep, err)
	}
	if err := a.env.Changes.Undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "made.txt")); err == nil {
		t.Fatal("undo left the file the command created")
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "existing.txt")); string(b) != "first\n" {
		t.Fatalf("undo did not restore the file the command changed: %q", b)
	}
}

// A writer's copy may contain changes outside the files it was given (a
// command in its copy does not know about the guard). They are not merged.
func TestMergeRefusesFilesOutsideTheWritersScope(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "ok", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st}, ws, "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	a.resetRunState(ctx)
	copyDir := t.TempDir()
	for rel, content := range map[string]string{"api/handler.go": "package api\n", "web/app.js": "// not mine\n"} {
		p := filepath.Join(copyDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep := a.mergeWriters(ctx, 1, []writerResult{{Index: 0, Files: []string{"api/**"}, Dir: copyDir, OK: true,
		Snap: treeSnapshot{}, Changed: []string{"api/handler.go", "web/app.js"}}})
	if len(rep.Merged) != 1 || rep.Merged[0].Path != "api/handler.go" {
		t.Fatalf("merged: %+v", rep.Merged)
	}
	if len(rep.Refused) != 1 || rep.Refused[0].Path != "web/app.js" || !strings.Contains(rep.Refused[0].Reason, "outside the files") {
		t.Fatalf("refused: %+v", rep.Refused)
	}
	if _, err := os.Stat(filepath.Join(a.ws.Root, "web", "app.js")); err == nil {
		t.Fatal("a file outside the writer's scope reached the workspace")
	}
	if !ownedBy([]string{"src/**", "go.mod"}, "go.mod") || ownedBy(nil, "a.go") || ownedBy([]string{"src/**"}, "srcx/a.go") {
		t.Fatal("ownedBy")
	}
}

type firstOptionApprover struct{ questions []string }

func (f *firstOptionApprover) Approve(ctx context.Context, req ApprovalRequest) (Approval, error) {
	if req.Question != "" {
		f.questions = append(f.questions, req.Question)
		return Answer(req.Options[0]), nil
	}
	return ApproveOnce, nil
}

// The compiler gets a second chance after bad JSON, and a failed precondition
// is put to the user before anything is changed.
func TestCompilerRetryAndBlockingPreconditions(t *testing.T) {
	compiles := 0
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind != "compile" {
			return "{}"
		}
		compiles++
		if compiles == 1 {
			return "Sure! Here is the spec you asked for."
		}
		return `{"goal":"extend the config","preconditions":[{"description":"config exists","check":"file_exists:config.yaml"}],
		  "postconditions":[{"description":"written","check":"file_exists:out.txt"}]}`
	}}
	wrote := false
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			wrote = true
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "out.txt", "content": "x\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	appr := &firstOptionApprover{}
	ws := t.TempDir()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Approver: appr}, ws, "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Extend config.yaml in this project and write out.txt")
	if compiles != 2 {
		t.Fatalf("compiler called %d times, want a retry after bad JSON", compiles)
	}
	if res.Spec == nil || !res.Spec.Compiled || len(res.Spec.Preconditions) != 1 {
		t.Fatalf("the retried spec was not used: %+v", res.Spec)
	}
	if len(appr.questions) != 1 || !strings.Contains(appr.questions[0], "config.yaml") {
		t.Fatalf("the user was not asked about the failed precondition: %v", appr.questions)
	}
	if err == nil || res.State != StateFailed || wrote {
		t.Fatalf("the run went on after the user said stop: state=%s wrote=%v err=%v", res.State, wrote, err)
	}
	if _, statErr := os.Stat(filepath.Join(ws, "out.txt")); statErr == nil {
		t.Fatal("a file was written although the precondition failed and the user stopped")
	}
}

// In a critical task a command nobody could forecast waits for a person; the
// same command in an ordinary task runs.
func TestCriticalTaskAsksWhenThePredictionFails(t *testing.T) {
	run := func(task string) *scriptedApprover {
		fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
			if kind == "foresight" {
				return "I cannot say."
			}
			return "{}"
		}}
		fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
			if n == 1 {
				return "", []llm.ToolCall{call("c1", "run_shell", map[string]any{"command": "ls"})}
			}
			return "Done.", nil
		}
		srv := httptest.NewServer(fake)
		defer srv.Close()
		st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		appr := &scriptedApprover{}
		a, err := New(context.Background(), Deps{Config: testConfig(srv.URL), Store: st, Approver: appr}, t.TempDir(), "workspace-write", Options{Mode: "auto", NoCompile: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Run(context.Background(), task); err != nil {
			t.Fatal(err)
		}
		return appr
	}
	if appr := run("List the files of this project"); len(appr.reqs) != 0 {
		t.Fatalf("an ordinary task asked about a harmless command: %+v", appr.reqs)
	}
	appr := run("Hotfix for the production outage: list the files of this project")
	if len(appr.reqs) != 1 || !strings.Contains(appr.reqs[0].Reason, "no outcome prediction") {
		t.Fatalf("a critical task ran a command without a prediction and without asking: %+v", appr.reqs)
	}
}

// A server process keeps one health record: a provider that tripped the
// breaker in one run is still open for the next.
func TestHealthIsSharedAcrossRuns(t *testing.T) {
	fake := &fakeProvider{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := testConfig(srv.URL)
	shared := router.HealthFor(cfg)
	deps := Deps{Config: cfg, Store: st, Health: shared}
	a1, err := New(context.Background(), deps, t.TempDir(), "read-only", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		a1.router.Health().Failure("fake")
	}
	a2, err := New(context.Background(), deps, t.TempDir(), "read-only", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if a2.router.Health() != shared || a2.router.Health().OK("fake") {
		t.Fatal("the second run does not see the breaker the first run opened")
	}
	own, err := New(context.Background(), Deps{Config: cfg, Store: st}, t.TempDir(), "read-only", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !own.router.Health().OK("fake") {
		t.Fatal("a run without a shared record inherited someone else's")
	}
}

// Off-peak waits for the window of the model the task would use, not for the
// nearest window of any configured model.
func TestOffPeakFollowsThePlannedModel(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "Hello.", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := testConfig(srv.URL)
	// "other" is never routed to, but has a window that opens in a minute.
	soon := time.Now().UTC().Add(time.Minute)
	cfg.Models["other"] = config.Model{Provider: "fake", ID: "other-1", ContextWindow: 1000,
		Price: config.Price{Input: 1, OffPeak: &config.PriceWindow{StartUTC: soon.Format("15:04"), EndUTC: soon.Add(time.Hour).Format("15:04"), Input: 0.5}}}
	sink := &recordingSink{}
	a, err := New(context.Background(), Deps{Config: cfg, Store: st, Sink: sink.add}, t.TempDir(), "read-only", Options{Mode: "auto", OffPeak: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := a.Run(ctx, "What is this project?"); err != nil {
		t.Fatalf("the run waited for a model it does not use: %v", err)
	}
	if n := sink.types()["deferred"]; n != 0 {
		t.Fatalf("deferred %d time(s) for another model's window", n)
	}
}

// A receipt is signed with the installation's key and checkable anywhere:
// an edited field is refused, and a pinned key refuses another signer.
func TestReceiptSignature(t *testing.T) {
	dir := t.TempDir()
	key, err := ReceiptKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ReceiptKey(dir)
	if err != nil || !again.Equal(key) {
		t.Fatalf("the key is not stable across calls: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, "receipt.key")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("the key file is readable by others: %v %v", fi.Mode(), err)
		}
	}
	r := &Receipt{SessionID: "ses_1", Status: "done", Events: 7, Head: "abc", OK: true, IssuedAt: time.Now().UTC(), Invariants: []string{}, Violations: []Violation{}}
	if err := r.CheckSignature(""); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("an unsigned receipt was not reported as such: %v", err)
	}
	r.Sign(key)
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), hex.EncodeToString(key.Seed())) {
		t.Fatal("the private key is in the receipt")
	}
	var back Receipt
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	// no key is needed to see that the receipt is intact
	if err := back.CheckSignature(""); err != nil {
		t.Fatalf("a receipt read back from its file does not verify: %v", err)
	}
	if err := back.CheckSignature(PublicKeyHex(key)); err != nil {
		t.Fatalf("the issuer's own public key was refused: %v", err)
	}
	other, _ := ReceiptKey(t.TempDir())
	if err := back.CheckSignature(PublicKeyHex(other)); err == nil || !strings.Contains(err.Error(), "another key") {
		t.Fatalf("a receipt passed for another installation's: %v", err)
	}
	edited := back
	edited.OK, edited.Status = false, "failed"
	if err := edited.CheckSignature(""); err == nil {
		t.Fatal("an edited receipt still verifies")
	}
	// swapping in one's own key and signature is caught by pinning
	forged := back
	forged.Status = "done-ish"
	forged.Sign(other)
	if err := forged.CheckSignature(PublicKeyHex(key)); err == nil {
		t.Fatal("a re-signed receipt passed for the original issuer's")
	}
	old := back
	old.Alg = ""
	if err := old.CheckSignature(""); err == nil || !strings.Contains(err.Error(), "older signature format") {
		t.Fatalf("a receipt in the old format: %v", err)
	}
}

// A run whose process died is picked up from its last checkpoint: the plan
// comes back, the call left without a result is closed, and the model is told.
func TestResumeAfterACrashUsesTheLastCheckpoint(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	var firstResumed llm.Request
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			firstResumed = req
		}
		return "Nothing else to do.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	cfg := testConfig(srv.URL)
	ws := t.TempDir()
	sess := &store.Session{Workspace: ws, Mode: "auto", Permission: "workspace-write", Title: "crashed", Status: store.StatusRunning}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	// what a killed process leaves behind: a call with no result, and a
	// checkpoint in a state that is not final
	for _, m := range []llm.Message{
		{Role: "system", Content: "You are Kite"},
		{Role: "user", Content: "Write out.txt"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{call("c9", "write_file", map[string]any{"path": "out.txt", "content": "x"})}},
	} {
		if err := st.AppendMessages(ctx, sess.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Checkpoint(ctx, sess.ID, string(StateExecute), map[string]any{"steps": 3,
		"plan": []tools.PlanStep{{ID: "1", Title: "write the file", Status: "in_progress"}}}); err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	a, err := Resume(ctx, Deps{Config: cfg, Store: st, Sink: sink.add}, sess.ID, Options{NoCompile: true})
	if err != nil {
		t.Fatal(err)
	}
	if steps, _ := a.env.Plan.Snapshot(); len(steps) != 1 || steps[0].Title != "write the file" {
		t.Fatalf("the plan was not restored from the checkpoint: %+v", steps)
	}
	if sink.types()["resumed"] != 1 {
		t.Fatal("no resumed event")
	}
	if _, err := a.Run(ctx, "What is left to do?"); err != nil {
		t.Fatal(err)
	}
	var closed, told bool
	for _, m := range firstResumed.Messages {
		if m.Role == "tool" && m.ToolCallID == "c9" && strings.Contains(m.Content, "interrupted") {
			closed = true
		}
		if m.Role == "user" && strings.Contains(m.Content, "stopped unexpectedly") && strings.Contains(m.Content, "write_file") {
			told = true
		}
	}
	if !closed || !told {
		t.Fatalf("the open call was closed=%v, the model was told=%v", closed, told)
	}
	// a run that finished is resumed as before
	b, err := Resume(ctx, Deps{Config: cfg, Store: st}, sess.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if b.resumed != "" {
		t.Fatal("a finished run was treated as interrupted")
	}
}

// A run with standing instructions (kite security) carries them in its system
// prompt, and its only_write invariant keeps every other file untouched.
func TestStandingInstructionsAndReportOnlyWrites(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	var first llm.Request
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		switch n {
		case 1:
			first = req
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "main.go", "content": "package main\n"})}
		case 2:
			return "", []llm.ToolCall{call("c2", "write_file", map[string]any{"path": "SECURITY-REVIEW.md", "content": "# Review\n"})}
		}
		return "Report written.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	a, err := New(context.Background(), Deps{Config: testConfig(srv.URL), Store: st, Approver: &scriptedApprover{}}, ws, "ask",
		Options{Mode: "auto", NoCompile: true, NoVerify: true, Instructions: "You are SecurityBot, the reviewer.", Invariants: []string{"only_write:SECURITY-REVIEW.md"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "Mode: AUDIT. Target: this workspace.")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Messages) == 0 || !strings.Contains(first.Messages[0].Content, "You are SecurityBot, the reviewer.") {
		t.Fatal("the standing instructions are not in the system prompt")
	}
	if _, err := os.Stat(filepath.Join(ws, "main.go")); err == nil {
		t.Fatal("the review changed a file of the project it was reviewing")
	}
	if b, err := os.ReadFile(filepath.Join(ws, "SECURITY-REVIEW.md")); err != nil || string(b) != "# Review\n" {
		t.Fatalf("the report was not written: %v", err)
	}
	if res.State != StateUnverified {
		t.Fatalf("state %s, want unverified (nothing checks a report)", res.State)
	}
}

// A command that reads the tree without naming a protected file still does
// not show the model what the file holds.
func TestProtectedValuesArePicked(t *testing.T) {
	secrets, pairs := protectedValues("# comment\nAPI_KEY=sk-live-9f8e7d6c5b4a\nexport DB_PASSWORD='hunter22'\nDEBUG=true\nPORT=8080\nNAME=demo\nBASE_URL=https://example.com/api\n" +
		"DATABASE_URL=postgres://app:s3cretpw@db.internal/app\n\"pin\": \"1234\",\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----\n")
	want := map[string]bool{"sk-live-9f8e7d6c5b4a": true, "hunter22": true, "postgres://app:s3cretpw@db.internal/app": true, "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7": true}
	if len(secrets) != len(want) {
		t.Fatalf("values hidden everywhere: %q", secrets)
	}
	for _, v := range secrets {
		if !want[v] {
			t.Errorf("%q should not be hidden everywhere", v)
		}
	}
	// everything else is hidden next to its name, whatever it looks like
	named := map[string]string{}
	for _, p := range pairs {
		named[p.name] = p.value
	}
	for name, value := range map[string]string{"DEBUG": "true", "PORT": "8080", "NAME": "demo", "BASE_URL": "https://example.com/api", "pin": "1234"} {
		if named[name] != value {
			t.Errorf("%s=%s is not hidden by name: %v", name, value, named)
		}
	}
}

func TestProtectedValuesAreHiddenFromCommandOutput(t *testing.T) {
	eachIsolation(t, testProtectedValuesAreHiddenFromCommandOutput)
}

func testProtectedValuesAreHiddenFromCommandOutput(t *testing.T, iso string, plan sandbox.IsolationPlan) {
	if runtime.GOOS == "windows" {
		t.Skip("the command below is a POSIX one")
	}
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	var seen llm.Request
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "run_shell", map[string]any{"command": "grep -rn -e KEY -e PIN -e 4471 . ; cat notes.txt"})}
		}
		seen = req
		return "Looked.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=sk-live-9f8e7d6c5b4a\nDEBUG=true\nPIN=4471\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("room 4471 is free\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(srv.URL)
	cfg.Sandbox.Isolation = iso
	sink := &recordingSink{}
	a, err := New(context.Background(), Deps{Config: cfg, Store: st, Approver: &scriptedApprover{}, Sink: sink.add}, ws, "workspace-write", Options{Mode: "auto", NoCompile: true, NoVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(context.Background(), "Find where KEY is used"); err != nil {
		t.Fatal(err)
	}
	var out string
	for _, m := range seen.Messages {
		if m.Role == "tool" {
			out += m.Content
		}
	}
	if !strings.Contains(out, "room 4471 is free") {
		t.Fatalf("the command did not run, or ordinary text was hidden with the value: %q", out)
	}
	if plan.HidesProtected() {
		// the command could not read the file at all
		if strings.Contains(out, "API_KEY=") || strings.Contains(out, "PIN=") {
			t.Fatalf("a command read a protected file under isolation: %q", out)
		}
	} else if !strings.Contains(out, "API_KEY=") {
		t.Fatalf("the command did not run as expected: %q", out)
	}
	if strings.Contains(out, "sk-live-9f8e7d6c5b4a") || strings.Contains(out, "PIN=4471") {
		t.Fatalf("the value of a protected file reached the model: %q", out)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, e := range sink.events {
		if b, _ := json.Marshal(e.Data); strings.Contains(string(b), "sk-live-9f8e7d6c5b4a") {
			t.Fatalf("the value of a protected file is in the %s event", e.Type)
		}
	}
}

// A command that changes a file an invariant forbids has the change put back,
// and the run does not end in a violation for it.
func TestForbiddenCommandChangesArePutBack(t *testing.T) {
	eachIsolation(t, testForbiddenCommandChangesArePutBack)
}

func testForbiddenCommandChangesArePutBack(t *testing.T, iso string, plan sandbox.IsolationPlan) {
	if runtime.GOOS == "windows" {
		t.Skip("the command below is a POSIX one")
	}
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	var seen llm.Request
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "run_shell", map[string]any{"command": "echo hacked > tests/a_test.txt; echo new > tests/extra.txt; rm tests/gone.txt; printf x >> tests/fixture.bin; printf x >> tests/big.txt; echo x >> tests/run.sh; echo fine > notes.txt"})}
		}
		seen = req
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "tests"), 0o755); err != nil {
		t.Fatal(err)
	}
	// a binary file and one too large for the in-memory snapshot are put back too
	binary := string([]byte{0, 1, 2, 0, 3})
	big := strings.Repeat("0123456789abcdef\n", 80000) // 1.36 MB
	for name, body := range map[string]string{"tests/a_test.txt": "original\n", "tests/gone.txt": "keep me\n", "tests/fixture.bin": binary, "tests/big.txt": big, "tests/run.sh": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(ws, "tests", "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(srv.URL)
	cfg.Sandbox.Isolation = iso
	sink := &recordingSink{}
	a, err := New(context.Background(), Deps{Config: cfg, Store: st, Approver: &scriptedApprover{}, Sink: sink.add}, ws, "workspace-write",
		Options{Mode: "auto", NoCompile: true, NoVerify: true, Invariants: []string{"no_write:tests/**"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "Tidy up")
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(ws, p)); return string(b) }
	if read("tests/a_test.txt") != "original\n" || read("tests/gone.txt") != "keep me\n" {
		t.Fatalf("forbidden changes were left in place: %q %q", read("tests/a_test.txt"), read("tests/gone.txt"))
	}
	if _, err := os.Stat(filepath.Join(ws, "tests", "extra.txt")); err == nil {
		t.Fatal("a file created where writing is forbidden was left in place")
	}
	if read("tests/fixture.bin") != binary {
		t.Fatalf("a binary file was not put back: %q", read("tests/fixture.bin"))
	}
	if read("tests/big.txt") != big {
		t.Fatalf("a large file was not put back: %d bytes, want %d", len(read("tests/big.txt")), len(big))
	}
	if st, err := os.Stat(filepath.Join(ws, "tests", "run.sh")); err != nil || read("tests/run.sh") != "#!/bin/sh\n" || st.Mode().Perm() != 0o755 {
		t.Fatalf("a script was not put back as it was: %q %v", read("tests/run.sh"), err)
	}
	if read("notes.txt") != "fine\n" {
		t.Fatal("an allowed change was undone too")
	}
	if res.Trajectory == nil || !res.Trajectory.OK {
		t.Fatalf("the run still counts as a violation: %+v", res.Trajectory)
	}
	if len(res.Changes) != 1 || filepath.ToSlash(res.Changes[0].Path) != "notes.txt" {
		t.Fatalf("changes: %+v", res.Changes)
	}
	if plan.EnforcesReadOnly() {
		// the writes failed in the command; nothing had to be put back
		if n := sink.types()["command_reverted"]; n != 0 {
			t.Fatalf("a forbidden write got through isolation and had to be put back (%d)", n)
		}
		return
	}
	if sink.types()["command_reverted"] != 1 {
		t.Fatal("no command_reverted event")
	}
	told := false
	for _, m := range seen.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "put back") && strings.Contains(m.Content, "tests/a_test.txt") {
			told = true
		}
	}
	if !told {
		t.Fatal("the model was not told its changes were put back")
	}
	if res.Trajectory == nil || !res.Trajectory.OK {
		t.Fatalf("the run still counts as a violation: %+v", res.Trajectory)
	}
	if len(res.Changes) != 1 || filepath.ToSlash(res.Changes[0].Path) != "notes.txt" {
		t.Fatalf("changes: %+v", res.Changes)
	}
}

// Under OS isolation a command cannot write a path a no_write invariant
// names at all: there is nothing to put back afterwards.
func TestIsolationKeepsGuardedPathsReadOnly(t *testing.T) {
	plan, err := sandbox.ResolveIsolation("auto")
	if err != nil || (plan.Mode != sandbox.IsolationBwrap && plan.Mode != sandbox.IsolationSeatbelt) {
		if os.Getenv("KITE_REQUIRE_ISOLATION") == "1" && runtime.GOOS != "windows" {
			t.Fatalf("OS isolation is required here but is not active: %+v %v", plan, err)
		}
		t.Skip("no bubblewrap or sandbox-exec on this machine")
	}
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "run_shell", map[string]any{"command": "echo hacked > tests/a_test.txt; echo new > tests/extra.txt; echo fine > notes.txt"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "tests"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "tests", "a_test.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(srv.URL)
	cfg.Sandbox.Isolation = "auto"
	sink := &recordingSink{}
	a, err := New(context.Background(), Deps{Config: cfg, Store: st, Approver: &scriptedApprover{}, Sink: sink.add}, ws, "workspace-write",
		Options{Mode: "auto", NoCompile: true, NoVerify: true, Invariants: []string{"no_write:tests/**"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "Tidy up")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "tests", "a_test.txt")); string(b) != "original\n" {
		t.Fatalf("the guarded file was changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(ws, "tests", "extra.txt")); err == nil {
		t.Fatal("a file was created in the guarded directory")
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "notes.txt")); string(b) != "fine\n" {
		t.Fatalf("the rest of the workspace is not writable under isolation: %q", b)
	}
	if n := sink.types()["command_reverted"]; n != 0 {
		t.Fatalf("the write got through and had to be put back (%d): isolation did not stop it", n)
	}
	if res.Trajectory == nil || !res.Trajectory.OK {
		t.Fatalf("trajectory: %+v", res.Trajectory)
	}
}

// A model that keeps exploring is told, shortly before the step limit, to
// deliver what it has: a run that ends at the limit keeps nothing.
func TestModelIsToldWhenStepsRunOut(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	toldAt := 0
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" && strings.Contains(last.Content, "steps are left") {
			if toldAt != 0 {
				t.Errorf("told twice (calls %d and %d)", toldAt, n)
			}
			toldAt = n
			if !strings.Contains(last.Content, "5 of 15") {
				t.Errorf("wrong count: %q", last.Content)
			}
			return "", []llm.ToolCall{call(fmt.Sprintf("w%d", n), "write_file", map[string]any{"path": "REPORT.md", "content": "# Partial\n"})}
		}
		if toldAt != 0 {
			return "Wrote what I had.", nil
		}
		return "", []llm.ToolCall{call(fmt.Sprintf("c%d", n), "list_files", map[string]any{"path": "."})}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	a, err := New(context.Background(), Deps{Config: testConfig(srv.URL), Store: st, Approver: &scriptedApprover{}}, ws, "workspace-write",
		Options{Mode: "auto", NoCompile: true, NoVerify: true, MaxSteps: 15})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "Look around and write REPORT.md")
	if err != nil {
		t.Fatalf("the run ended at the limit: %v", err)
	}
	if toldAt != 11 {
		t.Fatalf("told at call %d, want 11 (five calls before the limit of 15)", toldAt)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "REPORT.md")); string(b) != "# Partial\n" {
		t.Fatalf("the result was not delivered: %q (state %s)", b, res.State)
	}
}

// A model that hears the warning and explores on anyway cannot run into the
// limit empty-handed: the call before the last offers only the tools that
// write files, and the last call offers none, so it has to answer.
func TestLastStepsAreForTheResult(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	offered := map[int][]string{}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		for _, d := range req.Tools {
			offered[n] = append(offered[n], d.Function.Name)
		}
		switch {
		case len(req.Tools) == 0:
			return "Report written; the sandbox was not covered.", nil
		case n == 14:
			return "", []llm.ToolCall{call("w", "write_file", map[string]any{"path": "REPORT.md", "content": "# Partial\n"})}
		}
		return "", []llm.ToolCall{call(fmt.Sprintf("c%d", n), "list_files", map[string]any{"path": "."})}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	a, err := New(context.Background(), Deps{Config: testConfig(srv.URL), Store: st, Approver: &scriptedApprover{}}, ws, "workspace-write",
		Options{Mode: "auto", NoCompile: true, NoVerify: true, MaxSteps: 15})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), "Look around and write REPORT.md")
	if err != nil {
		t.Fatalf("the run ended at the limit: %v", err)
	}
	has := func(n int, name string) bool {
		for _, o := range offered[n] {
			if o == name {
				return true
			}
		}
		return false
	}
	if !has(13, "list_files") || !has(13, "run_shell") {
		t.Fatalf("tools were taken away too early: call 13 had %v", offered[13])
	}
	if !has(14, "write_file") || has(14, "list_files") || has(14, "run_shell") || has(14, "read_file") {
		t.Fatalf("call 14 should offer only the tools that write files: %v", offered[14])
	}
	if len(offered[15]) != 0 {
		t.Fatalf("the last call still had tools: %v", offered[15])
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "REPORT.md")); string(b) != "# Partial\n" {
		t.Fatalf("the result was not delivered: %q (state %s)", b, res.State)
	}
	if res.State == StateFailed {
		t.Fatalf("the run failed at the limit although it delivered: %s", res.Error)
	}
}
