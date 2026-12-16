package proof

import "fmt"

// States of a learned artifact. Only an admitted one is ever used.
const (
	Candidate    = "candidate"
	Admitted     = "admitted"
	Rejected     = "rejected"
	Revalidating = "revalidating"
	Retired      = "retired"
	Superseded   = "superseded"
)

// next lists where each state may go.
var next = map[string][]string{
	Candidate:    {Admitted, Rejected, Retired},
	Admitted:     {Revalidating, Retired, Superseded},
	Revalidating: {Admitted, Retired},
	// A rejection is of one attempt: the artifact may be put forward again
	// (more tasks in the suite, another model).
	Rejected:   {Candidate, Retired},
	Retired:    {},
	Superseded: {},
}

// States lists every state, in the order an artifact usually passes them.
func States() []string {
	return []string{Candidate, Admitted, Revalidating, Rejected, Retired, Superseded}
}

// ValidState reports whether s names a state.
func ValidState(s string) bool {
	_, ok := next[s]
	return ok
}

// CanMove reports whether an artifact in state from may go to state to.
func CanMove(from, to string) bool {
	for _, s := range next[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Move checks a transition and says why it is refused.
func Move(from, to string) error {
	if !ValidState(from) || !ValidState(to) {
		return fmt.Errorf("unknown state in %q -> %q", from, to)
	}
	if !CanMove(from, to) {
		return fmt.Errorf("an artifact that is %s cannot become %s", from, to)
	}
	return nil
}

// Served reports whether an artifact in this state may be used by an agent.
func Served(state string) bool { return state == Admitted }
