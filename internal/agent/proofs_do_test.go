package agent

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/store"
)

// A store that cannot admit the artifact must make approve fail: a person
// told it was admitted would otherwise trust a lesson that is still a
// candidate.
func TestApproveReportsAFailedMove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kite.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws, kite := t.TempDir(), t.TempDir()
	m := memory.New(st, ws, "s1")
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", false, []string{"A lesson"}, nil); err != nil {
		t.Fatal(err)
	}
	ls, err := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
	if err != nil || len(ls) != 1 {
		t.Fatalf("lessons: %v %v", ls, err)
	}
	// a second connection refuses every move to admitted
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_admit BEFORE UPDATE OF state ON proofs WHEN NEW.state='admitted' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := DecideProof(ctx, st, kite, ws, store.ProofLesson, strconv.FormatInt(ls[0].ID, 10), ProofApprove, ""); err == nil {
		t.Fatal("approve reported success though the move failed")
	}
}
