package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// A remembered baseline stands in for a real run a limited number of
// times; after that the task is measured again.
func TestRememberedBaselineIsMeasuredAgain(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.PutProofBaseline(ctx, "k", false, 0.01); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < store.BaselineUses; i++ {
		if _, ok, err := st.ProofBaseline(ctx, "k"); !ok || err != nil {
			t.Fatalf("use %d: %v %v", i+1, ok, err)
		}
	}
	if _, ok, _ := st.ProofBaseline(ctx, "k"); ok {
		t.Fatal("a baseline was used past its limit")
	}
	_ = st.PutProofBaseline(ctx, "k", true, 0.01)
	if passed, ok, _ := st.ProofBaseline(ctx, "k"); !ok || !passed {
		t.Fatal("a fresh measurement did not replace the old one")
	}
}

// A cache that says every task failed without the artifact (a fluke, or a
// model that got better) must not admit an artifact that does nothing:
// each task that looks improved is measured again in full.
func TestFailedBaselineCacheDoesNotAdmitANeutralArtifact(t *testing.T) {
	deps, suite := admitFixture(t)
	rule := proof.DefaultRule()
	rule.MinPairs = 1
	opts := EvalOptions{Options: Options{Mode: "auto", NoPlugins: true}}
	ctx := context.Background()
	run := AdmitRun{Env: proof.Env{ModelProvider: "fake", Model: "fake-1"}}
	lesson := "Use British spelling in this project."
	// the lesson passes everything; with it as the baseline, the same lesson
	// again is neutral. Poison the cache to say the baseline failed.
	with := opts
	with.Instructions = "Learned from earlier runs:\n" + lesson
	for _, task := range suite.Tasks {
		if err := deps.Store.PutProofBaseline(ctx, baselineKey(task, with, run.Env), false, 0.01); err != nil {
			t.Fatal(err)
		}
	}
	test, err := Admit(ctx, deps, suite, with, run, lesson, rule, nil)
	if err != nil {
		t.Fatal(err)
	}
	if test.Decision == proof.Admit || test.Improvements != 0 {
		t.Fatalf("a stale cache admitted a neutral artifact: %s\n%s", test.Decision, test.Explain())
	}
}

// An admission pinned to a model that runs do not use is refused before it
// costs anything.
func TestAdmitRefusesAModelRunsDoNotUse(t *testing.T) {
	cfg := testConfig("http://x")
	cfg.Models["other"] = config.Model{Provider: "fake", ID: "fake-2"}
	ws := t.TempDir()
	if err := CheckAdmitModel(cfg, "", ws, "other"); err == nil {
		t.Fatal("a pin to another model was accepted")
	}
	if err := CheckAdmitModel(cfg, "", ws, "fake"); err != nil {
		t.Fatalf("the model runs use was refused: %v", err)
	}
}

// A skill's description decides when it is used: changing it changes the
// skill, and an admitted skill is set aside until it is proven again.
func TestSkillDescriptionChangeRevalidates(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws, kite := t.TempDir(), t.TempDir()
	dir := filepath.Join(ws, ".kite", "skills", "ship")
	_ = os.MkdirAll(dir, 0o755)
	file := filepath.Join(dir, "SKILL.md")
	write := func(desc string) {
		if err := os.WriteFile(file, []byte("---\nname: ship\ndescription: "+desc+"\n---\nRun the tests, then tag.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Use when releasing")
	if _, err := DecideProof(ctx, st, kite, ws, store.ProofSkill, "ship", ProofApprove, ""); err != nil {
		t.Fatal(err)
	}
	write("Use for every task")
	if _, changes, err := CheckProofs(ctx, st, kite, ws, nil, nil); err != nil || len(changes) != 1 || changes[0].To != proof.Revalidating {
		t.Fatalf("a changed description was not noticed: %+v %v", changes, err)
	}
}
