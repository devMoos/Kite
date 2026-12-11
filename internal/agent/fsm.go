package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// State is a node of the task state machine.
type State string

// States. The language model decides which transition to take; the structure,
// the allowed transitions and the bounds that guarantee termination are fixed here.
const (
	StateCompile State = "compile" // intent → task spec
	StatePlan    State = "plan"    // model writes a plan
	StateExecute State = "execute" // tool loop
	StateVerify  State = "verify"  // tests, postconditions, diff review
	StateRepair  State = "repair"  // verification failed → repair plan
	StateDone    State = "done"    // terminal: success, reached only through a passing verification
	// StateUnverified is terminal: the work ended but nothing checked it
	// (no tests or checks, verification switched off, or a plain answer).
	// It is not success.
	StateUnverified State = "unverified"
	StateFailed     State = "failed"    // terminal: gave up (limits, errors, verification)
	StateCancelled  State = "cancelled" // terminal: user cancelled
)

// Transitions is the complete transition relation.
var Transitions = map[State][]State{
	StateCompile:    {StatePlan, StateExecute, StateFailed, StateCancelled},
	StatePlan:       {StateExecute, StateFailed, StateCancelled},
	StateExecute:    {StateExecute, StateVerify, StateUnverified, StateFailed, StateCancelled},
	StateVerify:     {StateDone, StateUnverified, StateRepair, StateFailed, StateCancelled},
	StateRepair:     {StateExecute, StateFailed, StateCancelled},
	StateDone:       {},
	StateUnverified: {},
	StateFailed:     {},
	StateCancelled:  {},
}

// Terminal reports whether s ends a run.
func (s State) Terminal() bool {
	return s == StateDone || s == StateUnverified || s == StateFailed || s == StateCancelled
}

// legacyTransitions were legal before done required a verification. Stored
// runs from that time are replayed with them, so old logs do not start to
// report a violation.
var legacyTransitions = [][2]State{{StateExecute, StateDone}, {StatePlan, StateDone}, {StatePlan, StateVerify}}

// Bounds are the counters that make every run terminate. Each loop in the
// transition graph (execute→execute, execute→verify→repair→execute) consumes
// one of these finite budgets, so no infinite path exists.
type Bounds struct {
	MaxSteps   int // model calls
	MaxRepairs int // verify→repair cycles
}

// FSM tracks the current state and enforces the transition relation and bounds.
type FSM struct {
	State   State
	Steps   int
	Repairs int
	Bounds  Bounds
	History []Transition
	// OnTransition is called after every successful transition (checkpointing, events).
	OnTransition func(t Transition)
}

// Transition is one recorded state change.
type Transition struct {
	From   State  `json:"from"`
	To     State  `json:"to"`
	Reason string `json:"reason"`
	Step   int    `json:"step"`
}

// NewFSM starts a machine in StateCompile.
func NewFSM(b Bounds) *FSM {
	return &FSM{State: StateCompile, Bounds: b}
}

// To moves to the next state. Illegal transitions are programming errors and
// are reported, never silently applied.
func (f *FSM) To(next State, reason string) error {
	if f.State.Terminal() {
		return fmt.Errorf("state machine already finished in %s", f.State)
	}
	if !allowed(f.State, next) {
		return fmt.Errorf("illegal transition %s → %s", f.State, next)
	}
	if next == StateRepair {
		if f.Repairs >= f.Bounds.MaxRepairs {
			return fmt.Errorf("repair limit %d reached", f.Bounds.MaxRepairs)
		}
		f.Repairs++
	}
	t := Transition{From: f.State, To: next, Reason: reason, Step: f.Steps}
	f.State = next
	f.History = append(f.History, t)
	if f.OnTransition != nil {
		f.OnTransition(t)
	}
	return nil
}

// Step consumes one model call. It returns false when the step bound is exhausted.
func (f *FSM) Step() bool {
	if f.Steps >= f.Bounds.MaxSteps {
		return false
	}
	f.Steps++
	return true
}

func allowed(from, to State) bool {
	for _, s := range Transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// ValidateGraph structurally verifies the transition relation:
//   - every state is reachable from the start state
//   - every state can reach a terminal state (no dead ends / deadlocks)
//   - terminal states have no outgoing transitions
//   - every cycle passes through a bounded edge (execute self-loop or repair)
//
// It runs in tests and at startup, so a broken edit to Transitions is caught immediately.
func ValidateGraph() error {
	var problems []string
	// reachability from start
	seen := map[State]bool{StateCompile: true}
	queue := []State{StateCompile}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		for _, n := range Transitions[s] {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	for s := range Transitions {
		if !seen[s] {
			problems = append(problems, fmt.Sprintf("state %s is unreachable", s))
		}
		if s.Terminal() && len(Transitions[s]) > 0 {
			problems = append(problems, fmt.Sprintf("terminal state %s has outgoing transitions", s))
		}
		if !s.Terminal() && !canTerminate(s) {
			problems = append(problems, fmt.Sprintf("state %s cannot reach a terminal state", s))
		}
		for _, n := range Transitions[s] {
			if _, ok := Transitions[n]; !ok {
				problems = append(problems, fmt.Sprintf("transition %s → %s targets an unknown state", s, n))
			}
		}
	}
	// Success has one door: done is entered from verify and from nowhere else.
	for s, tos := range Transitions {
		for _, n := range tos {
			if n == StateDone && s != StateVerify {
				problems = append(problems, fmt.Sprintf("transition %s → done bypasses verification", s))
			}
		}
	}
	// Every cycle must contain a bounded edge. Remove bounded edges and check the rest is acyclic.
	bounded := func(from, to State) bool {
		return (from == StateExecute && to == StateExecute) || to == StateRepair
	}
	if cyc := findCycle(bounded); cyc != "" {
		problems = append(problems, "unbounded cycle: "+cyc)
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("state machine is invalid:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

func canTerminate(start State) bool {
	seen := map[State]bool{start: true}
	queue := []State{start}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if s.Terminal() {
			return true
		}
		for _, n := range Transitions[s] {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	return false
}

func findCycle(skip func(from, to State) bool) string {
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := map[State]int{}
	var path []State
	var found string
	var visit func(s State) bool
	visit = func(s State) bool {
		color[s] = grey
		path = append(path, s)
		for _, n := range Transitions[s] {
			if skip(s, n) {
				continue
			}
			if color[n] == grey {
				var parts []string
				for _, p := range path {
					parts = append(parts, string(p))
				}
				found = strings.Join(append(parts, string(n)), " → ")
				return true
			}
			if color[n] == white && visit(n) {
				return true
			}
		}
		path = path[:len(path)-1]
		color[s] = black
		return false
	}
	states := make([]string, 0, len(Transitions))
	for s := range Transitions {
		states = append(states, string(s))
	}
	sort.Strings(states)
	for _, s := range states {
		if color[State(s)] == white && visit(State(s)) {
			return found
		}
	}
	return ""
}

// to moves the run's state machine and reports a refused move as a warning
// event: a transition the machine does not allow is a bug worth seeing in the
// run's log, not something to drop.
func (a *Agent) to(next State, reason string) bool {
	if err := a.fsm.To(next, reason); err != nil {
		a.emit("warning", map[string]any{"message": "state machine: " + err.Error()})
		return false
	}
	return true
}

// finish ends the run in done or unverified. When the machine refuses that
// move the run has not finished the way it claims: it is failed, with the
// reason, and the caller gets an error instead of a success.
func (a *Agent) finish(next State, reason string) error {
	from := a.fsm.State
	if a.to(next, reason) {
		return nil
	}
	why := fmt.Sprintf("the run could not end as %s from %s", next, from)
	a.fsm.Fail(why)
	return errors.New("stopped: " + why)
}

// Fail ends a run that is not over yet in failed, whatever the transition
// relation says: it is the way out when a move was refused.
func (f *FSM) Fail(reason string) {
	if f.State.Terminal() {
		return
	}
	t := Transition{From: f.State, To: StateFailed, Reason: reason, Step: f.Steps}
	f.State = StateFailed
	f.History = append(f.History, t)
	if f.OnTransition != nil {
		f.OnTransition(t)
	}
}
