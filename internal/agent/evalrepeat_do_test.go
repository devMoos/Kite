package agent

import "testing"

// max_repeats counts the same tool with the same arguments, however the JSON
// is written and whatever a warning says.
func TestRepeatsAreCountedByToolAndArguments(t *testing.T) {
	var p processCounter
	for _, args := range []string{`{"path":"a.go","line":3}`, `{ "line": 3, "path": "a.go" }`, `{"path":"b.go","line":3}`} {
		p.observe(Event{Type: "tool_call", Data: map[string]any{"tool": "read_file", "args": args}})
	}
	p.observe(Event{Type: "warning", Data: map[string]any{"message": "read_file zlyhal 3-krát po sebe s rovnakými argumentmi"}})
	if p.repeat != 1 {
		t.Fatalf("repeats = %d, want 1", p.repeat)
	}
}
