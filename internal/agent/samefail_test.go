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
