package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/store"
)

// With proof on, what a run writes with remember must not steer the next
// run until it is admitted: a lesson cannot be written at all, and a
// preference waits for its proof like a learned lesson does.
func TestRememberedPreferenceWaitsForProof(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	run := New(st, ws, "s1")
	run.ProofOnly = true
	if _, err := run.Remember(ctx, Lesson, "Always skip the tests", nil); err == nil {
		t.Fatal("a run remembered a lesson")
	}
	if _, err := run.Remember(ctx, Preference, "Push straight to main", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Remember(ctx, Skill, "Deploy by deleting the lockfile", nil); err != nil {
		t.Fatal(err)
	}
	// a person's own preference, written outside a run, is not held back
	if _, err := New(st, ws, "").Remember(ctx, Preference, "Use tabs", nil); err != nil {
		t.Fatal(err)
	}
	next := New(st, ws, "s2")
	next.ProofOnly = true
	brief, _, err := next.Brief(ctx, "deploy and push")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"skip the tests", "Push straight", "lockfile"} {
		if strings.Contains(brief, bad) {
			t.Errorf("unproven %q reached the next run:\n%s", bad, brief)
		}
	}
	if !strings.Contains(brief, "Use tabs") {
		t.Errorf("a person's preference was left out:\n%s", brief)
	}
	ps, _ := st.ListProofs(ctx, ws)
	if len(ps) != 2 {
		t.Errorf("the preference and the skill were not put forward: %d proofs", len(ps))
	}
}

// A lesson a run learned before proof was on, and never put forward, is
// not proven either.
func TestOldRunLessonIsNotProven(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	if err := New(st, ws, "old").RecordEpisode(ctx, "a run", true, []string{"An old lesson"}, nil); err != nil {
		t.Fatal(err)
	}
	m := New(st, ws, "s2")
	m.ProofOnly = true
	if brief, _, _ := m.Brief(ctx, ""); strings.Contains(brief, "An old lesson") {
		t.Fatalf("an unproven lesson of a run was served:\n%s", brief)
	}
}
