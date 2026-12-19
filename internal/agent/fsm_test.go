package agent

import "testing"

func TestGraphIsValid(t *testing.T) {
	if err := ValidateGraph(); err != nil {
		t.Fatal(err)
	}
}

func TestGraphDetectsUnboundedCycle(t *testing.T) {
	saved := Transitions[StateVerify]
	defer func() { Transitions[StateVerify] = saved }()
	Transitions[StateVerify] = append(append([]State(nil), saved...), StatePlan) // verify→plan→execute→verify, unbounded
	if err := ValidateGraph(); err == nil {
		t.Fatal("expected unbounded cycle to be reported")
	}
}

func TestFSMBounds(t *testing.T) {
	f := NewFSM(Bounds{MaxSteps: 2, MaxRepairs: 1})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.To(StatePlan, ""))
	if err := f.To(StateRepair, ""); err == nil {
		t.Fatal("plan→repair must be illegal")
	}
	must(f.To(StateExecute, ""))
	must(f.To(StateVerify, ""))
	must(f.To(StateRepair, ""))
	must(f.To(StateExecute, ""))
	must(f.To(StateVerify, ""))
	if err := f.To(StateRepair, ""); err == nil {
		t.Fatal("repair bound not enforced")
	}
	//lint:ignore SA4000 each Step call counts one more step
	if !f.Step() || !f.Step() || f.Step() {
		t.Fatal("step bound not enforced")
	}
	must(f.To(StateFailed, ""))
	if err := f.To(StateExecute, ""); err == nil {
		t.Fatal("terminal state must not transition")
	}
}

func TestDecodeJSONObject(t *testing.T) {
	var v struct{ A string }
	if err := decodeJSONObject("sure!\n```json\n{\"A\": \"x}\"}\n```", &v); err != nil || v.A != "x}" {
		t.Fatalf("%v %+v", err, v)
	}
}
