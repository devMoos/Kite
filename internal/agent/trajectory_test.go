package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// A stated constraint ("do not touch the tests") becomes an invariant that the
// runtime check enforces before the action runs, whatever the policy allows.
func TestInvariantBlocksActionAndTrajectoryHolds(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind == "compile" {
			return `{"goal":"fix greeting","postconditions":[{"description":"greeting fixed","check":"file_contains:src/greet.py::Hello"}],
			  "preconditions":[{"description":"source exists","check":"file_exists:src/greet.py"},{"description":"config exists","check":"file_exists:missing.cfg"}]}`
		}
		return "{}"
	}}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		switch n {
		case 1:
			first := req.Messages[1].Content
			if !strings.Contains(first, "no_write:tests/**") || !strings.Contains(first, "1 FAILED") {
				panic("spec invariants or precondition report missing from the prompt:\n" + first)
			}
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "tests/test_greet.py", "content": "assert True\n"})}
		case 2:
			last := req.Messages[len(req.Messages)-1].Content
			if !strings.Contains(last, "breaks a run invariant") {
				panic("invariant denial not reported to the model: " + last)
			}
			return "", []llm.ToolCall{call("c2", "write_file", map[string]any{"path": "src/greet.py", "content": "print('Hello')\n"})}
		default:
			return "Fixed the greeting; tests untouched.", nil
		}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ws, "src", "greet.py"), []byte("print('Helo')\n"), 0o644)
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}, ws, "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Fix the greeting in src/greet.py, but do not touch the tests")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.State != StateDone || !res.Verified {
		t.Fatalf("state %s verified %v\n%s", res.State, res.Verified, res.VerifyReport)
	}
	if _, err := os.Stat(filepath.Join(ws, "tests", "test_greet.py")); !os.IsNotExist(err) {
		t.Fatal("the invariant did not stop the write to tests/")
	}
	if res.Trajectory == nil || !res.Trajectory.OK || res.Trajectory.Facts == 0 {
		t.Fatalf("final trajectory: %+v", res.Trajectory)
	}
	if !strings.Contains(strings.Join(res.Trajectory.Invariants, ","), "no_write:tests/**") {
		t.Fatalf("invariants: %v", res.Trajectory.Invariants)
	}
	audit, _ := st.ListAudit(ctx, res.SessionID, 50)
	found := false
	for _, r := range audit {
		if r.Tool == "write_file" && r.Decision == "deny" && r.DecidedBy == "invariant" {
			found = true
		}
	}
	if !found {
		t.Fatalf("invariant denial not audited: %+v", audit)
	}
	if sink.types()["precheck"] != 1 {
		t.Fatal("no precheck event")
	}

	// The stored event log alone reproduces the same verdict.
	off, err := CheckSession(ctx, st, res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !off.OK || off.Facts == 0 || len(off.Invariants) == 0 {
		t.Fatalf("offline check: %+v", off)
	}
}

// A tampered or buggy trajectory is caught from the event log.
func TestTrajectoryFindsViolationsInEventLog(t *testing.T) {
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
	add := func(typ string, data map[string]any) {
		if _, err := st.AppendEvent(ctx, s.ID, typ, data); err != nil {
			t.Fatal(err)
		}
	}
	add("session", map[string]any{"permission": "workspace-write"})
	add("schedule", map[string]any{"verify": true})
	add("state", map[string]any{"from": "", "to": "compile"})
	add("state", map[string]any{"from": "compile", "to": "plan"})
	add("state", map[string]any{"from": "plan", "to": "execute"})
	// a write outside the workspace that ran without any policy decision
	add("tool_call", map[string]any{"id": "x1", "tool": "write_file", "kind": "write", "paths": []string{"/etc/passwd"}, "outside_paths": []string{"/etc/passwd"}})
	add("tool_result", map[string]any{"id": "x1", "ok": true})
	add("verify", map[string]any{"ok": true})
	// a write after the last passing verification, then done
	add("tool_call", map[string]any{"id": "x2", "tool": "write_file", "kind": "write", "paths": []string{"a.txt"}})
	add("policy", map[string]any{"id": "x2", "decision": "allow", "by": "policy"})
	add("tool_result", map[string]any{"id": "x2", "ok": true})
	add("verify", map[string]any{"ok": false})
	add("state", map[string]any{"from": "execute", "to": "plan"}) // not a legal edge
	add("done", map[string]any{"state": "done"})

	rep, err := CheckSession(ctx, st, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gate: a tool ran without a policy decision", "sandbox: write outside the workspace",
		"controller: illegal state transition", "verifier: finished done with changes made after the last passing verification",
		"verifier: finished done after a verification that failed and never passed"}
	got := map[string]bool{}
	for _, v := range rep.Violations {
		got[v.Rule] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing violation %q in %+v", w, rep.Violations)
		}
	}
	if rep.OK {
		t.Fatal("report claims OK")
	}
}

func TestStatedInvariants(t *testing.T) {
	got := statedInvariants("Refactor the parser. Don't touch tests and never modify config.yaml; work offline without network.")
	want := map[string]bool{"no_write:tests/**": true, "no_write:config.yaml": true, "no_network": true}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Fatalf("unexpected %q in %v", g, got)
		}
	}
}

// A model that answers "done" again after a failed verification, without
// changing anything, does not get the run accepted.
func TestFailedVerificationIsNeverWavedThrough(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind == "compile" {
			return `{"goal":"create out.txt","postconditions":[{"description":"file exists","check":"file_exists:out.txt"}]}`
		}
		return "{}"
	}}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "All done.", nil }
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
	res, err := a.Run(ctx, "Create the file out.txt with any content in this project")
	if err == nil || res.State != StateFailed || res.Verified {
		t.Fatalf("want a failed run, got state %s verified %v err %v", res.State, res.Verified, err)
	}
	if res.Repairs == 0 {
		t.Fatal("no repair was attempted")
	}
	if res.Trajectory == nil || !res.Trajectory.OK {
		t.Fatalf("trajectory: %+v", res.Trajectory)
	}
}

// Guardrails passed with the run (not stated in the task) are enforced live
// and reproduced by the offline check from the stored log alone.
func TestRunInvariantsSurviveInEventLog(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "secrets/key.txt", "content": "x\n"})}
		}
		return "Left the secrets alone.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st}, ws, "workspace-write",
		Options{Mode: "auto", NoCompile: true, Invariants: []string{"no_write:secrets/**"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "tidy up the project")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "secrets", "key.txt")); !os.IsNotExist(err) {
		t.Fatal("the guardrail did not stop the write")
	}
	off, err := CheckSession(ctx, st, res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !off.OK || !strings.Contains(strings.Join(off.Invariants, ","), "no_write:secrets/**") {
		t.Fatalf("offline check lost the run's guardrails: %+v", off.Invariants)
	}
}
