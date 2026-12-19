package agent

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/skills"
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

// A store that cannot record the proof row must not keep the lesson either:
// a lesson without its row looks like one a person wrote and is served.
func TestLessonAndItsProofAreStoredTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kite.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := sideDB(t, path)
	if _, err := db.Exec(`CREATE TRIGGER no_proof BEFORE INSERT ON proofs BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ws := t.TempDir()
	m := memory.New(st, ws, "s1")
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", true, []string{"Half a lesson"}, nil); err == nil {
		t.Fatal("no error though the proof was not recorded")
	}
	if ls, _ := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0); len(ls) != 0 {
		t.Fatalf("the lesson was kept without its proof: %+v", ls)
	}
}

// When the proofs cannot be read, only the built-in skills are offered;
// when the run's check of them fails, no admitted lesson is served.
func TestProofStoreErrorFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kite.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws, kite := t.TempDir(), t.TempDir()
	cfg := config.Default()
	cfg.Proof.Enabled = true
	m := memory.New(st, ws, "s1")
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", true, []string{"Good lesson", "Gone lesson"}, nil); err != nil {
		t.Fatal(err)
	}
	ls, _ := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
	for _, l := range ls {
		if _, err := DecideProof(ctx, st, kite, ws, store.ProofLesson, strconv.FormatInt(l.ID, 10), ProofApprove, ""); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(l.Content, "Gone") {
			_, _ = st.DeleteMemory(ctx, l.ID)
		}
	}
	// the check has to retire the gone lesson and cannot
	db := sideDB(t, path)
	if _, err := db.Exec(`CREATE TRIGGER no_retire BEFORE UPDATE OF state ON proofs WHEN NEW.state='retired' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	a := &Agent{deps: Deps{Config: cfg, Store: st, KiteDir: kite}, ws: &sandbox.Workspace{Root: ws}, sess: &store.Session{ID: "s2"}, mem: memory.New(st, ws, "s2")}
	a.mem.ProofOnly = true
	a.checkProofs(ctx)
	brief, _, _ := a.mem.Brief(ctx, "")
	if strings.Contains(brief, "Good lesson") {
		t.Fatalf("an admitted lesson was served after the check failed:\n%s", brief)
	}
	list := []skills.Skill{{Name: "mine", Source: "project"}, {Name: "kit", Source: skills.SourceBuiltin}}
	if got := a.provenSkills(list); len(got) != 1 || got[0].Name != "kit" {
		t.Fatalf("skills after a failed check: %+v", got)
	}
	// and with a store that cannot be read at all
	b := &Agent{deps: Deps{Config: cfg, Store: st}, ws: &sandbox.Workspace{Root: ws}}
	st.Close()
	if got := b.provenSkills(list); len(got) != 1 || got[0].Name != "kit" {
		t.Fatalf("skills when the proofs cannot be read: %+v", got)
	}
}

func sideDB(t *testing.T, path string) *sql.DB {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
