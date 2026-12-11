package agent

import (
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/store"
)

// A run whose move into done is refused does not report success: it ends
// failed, with a warning event and an error.
func TestRefusedMoveIntoDoneFailsTheRun(t *testing.T) {
	saved := Transitions[StateVerify]
	Transitions[StateVerify] = []State{StateUnverified, StateRepair, StateFailed, StateCancelled} // no verify → done
	defer func() { Transitions[StateVerify] = saved }()

	var events []Event
	a := &Agent{sess: &store.Session{ID: "ses_test"}, fsm: NewFSM(Bounds{MaxSteps: 5, MaxRepairs: 1})}
	a.deps.Sink = func(ev Event) { events = append(events, ev) }
	if !a.to(StateExecute, "start") || !a.to(StateVerify, "model reports completion") {
		t.Fatal("legal moves were refused")
	}
	err := a.finish(StateDone, "all checks passed")
	if err == nil || !strings.Contains(err.Error(), "could not end as done from verify") {
		t.Fatalf("a refused move into done returned %v", err)
	}
	if a.fsm.State != StateFailed {
		t.Fatalf("the run ended in %s, not failed", a.fsm.State)
	}
	warned := false
	for _, ev := range events {
		if msg, _ := ev.Data["message"].(string); ev.Type == "warning" && strings.Contains(msg, "illegal transition verify → done") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("no warning event for the refused move: %+v", events)
	}

	// an allowed move still ends the run normally
	Transitions[StateVerify] = saved
	b := &Agent{sess: &store.Session{ID: "ses_test2"}, fsm: NewFSM(Bounds{MaxSteps: 5, MaxRepairs: 1})}
	b.to(StateExecute, "start")
	b.to(StateVerify, "model reports completion")
	if err := b.finish(StateDone, "ok"); err != nil || b.fsm.State != StateDone {
		t.Fatalf("a legal finish: %v, state %s", err, b.fsm.State)
	}
}
