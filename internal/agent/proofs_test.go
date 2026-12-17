package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// A person can settle what a test cannot: approve admits a candidate as it
// reads, reject turns it away, retire is final. What a person admitted does
// not fall with a change of model; what a test admitted does.
func TestDecideProofAndCheck(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws, kite := t.TempDir(), t.TempDir()
	m := memory.New(st, ws, "s1")
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", false, []string{"First lesson", "Second lesson", "Third lesson"}, nil); err != nil {
		t.Fatal(err)
	}
	ref := map[string]string{}
	lessons, err := st.ListMemories(ctx, ws, []string{memory.Lesson}, 0)
	if err != nil || len(lessons) != 3 {
		t.Fatalf("lessons: %v %v", lessons, err)
	}
	for _, l := range lessons {
		ref[strings.Fields(l.Content)[0]] = strconv.FormatInt(l.ID, 10)
	}
	decide := func(which, decision, note string) (*store.Proof, error) {
		return DecideProof(ctx, st, kite, ws, store.ProofLesson, ref[which], decision, note)
	}

	p, err := decide("First", ProofApprove, "plainly right")
	if err != nil || p.State != proof.Admitted {
		t.Fatalf("approve: %+v %v", p, err)
	}
	var v proof.Test
	if err := jsonInto(p.Verdict, &v); err != nil || v.Human != proof.HumanApproved || v.Note != "plainly right" {
		t.Fatalf("verdict: %s %v", p.Verdict, err)
	}
	if s := v.Explain(); !strings.Contains(s, "No test was run") || !strings.Contains(s, "A person admitted it. Note: plainly right") {
		t.Fatalf("explain: %s", s)
	}
	if _, err := decide("First", ProofApprove, ""); err == nil {
		t.Fatal("an admitted artifact was approved again")
	}
	if _, err := decide("First", ProofReject, ""); err == nil {
		t.Fatal("an admitted artifact was rejected instead of retired")
	}

	// a test admitted the second one with an older model
	p2, _ := st.Proof(ctx, ws, store.ProofLesson, ref["Second"])
	old := proof.Env{ModelProvider: "p", Model: "model-1"}
	js, _ := proof.CanonicalValue(old)
	if err := st.MoveProof(ctx, p2.ID, proof.Candidate, proof.Admitted, old.ID(), string(js), `{"decision":"admit","pairs":[{"task":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	p3, err := decide("Third", ProofReject, "wrong")
	if err != nil || p3.State != proof.Rejected {
		t.Fatalf("reject: %+v %v", p3, err)
	}

	brief, _, _ := m.Brief(ctx, "anything")
	if !strings.Contains(brief, "First lesson") || !strings.Contains(brief, "Second lesson") || strings.Contains(brief, "Third lesson") {
		t.Fatalf("brief before the check:\n%s", brief)
	}
	now := proof.Env{ModelProvider: "p", Model: "model-2"}
	held, changes, err := CheckProofs(ctx, st, kite, ws, &now)
	if err != nil || held != 1 || len(changes) != 1 || changes[0].Name != "lesson:"+ref["Second"] || changes[0].To != proof.Revalidating {
		t.Fatalf("check: held %d, %+v %v", held, changes, err)
	}
	brief, _, _ = m.Brief(ctx, "anything")
	if !strings.Contains(brief, "First lesson") || strings.Contains(brief, "Second lesson") {
		t.Fatalf("brief after the check:\n%s", brief)
	}
	// without a known model nothing more is set aside
	if _, changes, err := CheckProofs(ctx, st, kite, ws, nil); err != nil || len(changes) != 0 {
		t.Fatalf("check without a model: %+v %v", changes, err)
	}

	// a person can bring back what was set aside or rejected; the test that
	// was run stays in the verdict
	p2, err = decide("Second", ProofApprove, "")
	if err != nil || p2.State != proof.Admitted {
		t.Fatalf("approve under revalidation: %+v %v", p2, err)
	}
	if err := jsonInto(p2.Verdict, &v); err != nil || len(v.Pairs) != 1 || v.Human != proof.HumanApproved {
		t.Fatalf("the earlier test was lost: %s", p2.Verdict)
	}
	if p3, err = decide("Third", ProofApprove, ""); err != nil || p3.State != proof.Admitted {
		t.Fatalf("approve after a rejection: %+v %v", p3, err)
	}
	if p3, err = decide("Third", ProofRetire, ""); err != nil || p3.State != proof.Retired {
		t.Fatalf("retire: %+v %v", p3, err)
	}
	if _, err := decide("Third", ProofApprove, ""); err == nil {
		t.Fatal("a retired artifact came back")
	}

	// what does not exist or was never put forward
	if _, err := DecideProof(ctx, st, kite, ws, store.ProofLesson, "9999", ProofApprove, ""); err == nil {
		t.Fatal("a lesson that does not exist was approved")
	}
	if _, err := DecideProof(ctx, st, kite, ws, store.ProofSkill, "nope", ProofRetire, ""); err == nil {
		t.Fatal("a skill that was never put forward was retired")
	}
	if _, err := decide("First", "promote", ""); err == nil {
		t.Fatal("an unknown decision was accepted")
	}
	if _, err := decide("First", ProofRetire, strings.Repeat("x", 501)); err == nil {
		t.Fatal("a note of any length was accepted")
	}
}

func jsonInto(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// With proof on, a run checks first: a lesson proven with another model
// than the one in use is set aside and does not reach the prompt, without
// anybody running `kite proof check`.
func TestRunSetsAsideWhatAnotherModelProved(t *testing.T) {
	deps, _ := admitFixture(t)
	deps.Config.Proof.Enabled = true
	ctx := context.Background()
	a, err := New(ctx, deps, t.TempDir(), "workspace-write", Options{Mode: "auto", NoPlugins: true, NoCompile: true})
	if err != nil {
		t.Fatal(err)
	}
	// the workspace as the run names it (a temporary directory may be a link)
	ws := a.ws.Root
	id, err := memory.New(deps.Store, ws, "").Remember(ctx, memory.Lesson, "Use British spelling in this project.", nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := strconv.FormatInt(id, 10)
	p, err := deps.Store.ProposeProof(ctx, ws, store.ProofLesson, ref, proof.Hash([]byte("Use British spelling in this project.")))
	if err != nil {
		t.Fatal(err)
	}
	old := proof.Env{ModelProvider: "fake", Model: "fake-0"}
	js, _ := proof.CanonicalValue(old)
	if err := deps.Store.MoveProof(ctx, p.ID, proof.Candidate, proof.Admitted, old.ID(), string(js), `{"decision":"admit","pairs":[{"task":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	// admitted, it is in what a run is told
	if brief, _, _ := a.mem.Brief(ctx, "anything"); !strings.Contains(brief, "British spelling") {
		t.Fatalf("an admitted lesson is not in the brief:\n%s", brief)
	}
	if _, err := a.Run(ctx, "Write the word for a hue into out.txt"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(ws, "out.txt"))
	if strings.TrimSpace(string(got)) != "color" {
		t.Fatalf("the lesson of another model reached the prompt: %q", got)
	}
	if p, _ = deps.Store.Proof(ctx, ws, store.ProofLesson, ref); p.State != proof.Revalidating {
		t.Fatalf("state after the run: %s", p.State)
	}
}
