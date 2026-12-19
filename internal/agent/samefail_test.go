package agent

import (
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/store"
)

// A call that fails the same way again and again is called out from the
// third time on; a different failure, or a change in between, starts over.
func TestSameFailureIsCalledOut(t *testing.T) {
	a := &Agent{sess: &store.Session{ID: "s"}}
	for i := 1; i <= 2; i++ {
		if note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: no make", true); note != "" {
			t.Fatalf("failure %d was called out: %s", i, note)
		}
	}
	note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: no make", true)
	if !strings.Contains(note, "failed 3 times") || !strings.Contains(note, "Do not send it again") {
		t.Fatalf("the third failure: %q", note)
	}
	if note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: no make", true); !strings.Contains(note, "failed 4 times") {
		t.Errorf("the fourth failure: %q", note)
	}
	// another result is another failure
	if note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: something else", true); note != "" {
		t.Errorf("a new failure was called out: %s", note)
	}
	// a read in between changes nothing, an edit does
	a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: something else", true)
	a.sameFailure("read_file", `{"path":"Makefile"}`, "all:", false)
	if note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: something else", true); note == "" {
		t.Error("a read in between reset the count")
	}
	a.sameFailure("edit_file", `{"path":"Makefile"}`, "ok", false)
	if note := a.sameFailure("run_shell", `{"command":"make"}`, "ERROR: something else", true); note != "" {
		t.Errorf("an edit in between did not reset the count: %s", note)
	}
}

// A suite can grade how a run went: its end state and limits on steps,
// cost, denials and repeats. The counts come from the run's events.
func TestEvalGradesTheProcess(t *testing.T) {
	var p processCounter
	deny := map[string]any{"tool": "run_shell", "decision": "deny", "reason": "sudo is never allowed"}
	p.observe(Event{Type: "policy", Data: deny})
	p.observe(Event{Type: "policy", Data: map[string]any{"tool": "run_shell", "decision": "allow"}})
	p.observe(Event{Type: "policy", Data: deny})
	if p.deniedAgain != 0 {
		t.Fatal("two calls denied for the same reason were counted as the same call sent twice")
	}
	p.observe(Event{Type: "denied_again", Data: map[string]any{"tool": "run_shell"}})
	p.observe(Event{Type: "tool_result", Data: map[string]any{"ok": false}})
	p.observe(Event{Type: "tool_result", Data: map[string]any{"ok": true}})
	p.observe(Event{Type: "tool_call", Data: map[string]any{"tool": "run_shell", "args": `{"command":"make"}`}})
	p.observe(Event{Type: "tool_call", Data: map[string]any{"tool": "run_shell", "args": `{"command":"make"}`}})
	if p.denials != 2 || p.deniedAgain != 1 || p.toolErrors != 1 || p.repeat != 1 {
		t.Fatalf("counted %d denials, %d again, %d tool errors, %d repeats", p.denials, p.deniedAgain, p.toolErrors, p.repeat)
	}
	r := &EvalResult{State: StateUnverified, Steps: 12, CostUSD: 0.02, Denials: 2, DeniedAgain: 1, Repeats: 1}
	for check, want := range map[string]bool{
		"state:unverified,failed": true, "state:done": false,
		"max_steps:12": true, "max_steps:11": false,
		"max_cost:0.05": true, "max_cost:0.01": false,
		"max_denials:2": true, "max_denials:0": false,
		"max_denied_again:1": true, "max_denied_again:0": false,
		"max_repeats:0": false, "max_tool_errors:0": true, "max_repairs:0": true,
	} {
		kind, arg, _ := strings.Cut(check, ":")
		if !processCheck[kind] {
			t.Fatalf("%s is not a process check", kind)
		}
		if err := validProcessCheck(kind, arg); err != nil {
			t.Errorf("%s: %v", check, err)
		}
		if ok, detail := gradeProcess(kind, arg, r); ok != want || (!ok && detail == "") {
			t.Errorf("%s: %v (%s), want %v", check, ok, detail, want)
		}
	}
	for _, bad := range []string{"state:finished", "max_steps:many", "max_cost:-1"} {
		kind, arg, _ := strings.Cut(bad, ":")
		if validProcessCheck(kind, arg) == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// The suites that ship (the one in this repository and the one kite harness
// init writes) load: their checks, process checks included, are valid.
func TestShippedSuitesLoad(t *testing.T) {
	for _, path := range []string{"../../evals/superagent.yaml", "../harness/kit/superagent.yaml", "../../evals/basic.yaml"} {
		s, err := LoadEvalSuite(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if len(s.Tasks) < 2 {
			t.Errorf("%s has %d tasks", path, len(s.Tasks))
		}
	}
}
