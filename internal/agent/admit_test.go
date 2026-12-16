package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// The fake model writes the right file only when its prompt carries the
// lesson "use British spelling", and breaks another task when it carries
// the lesson "delete the config".
func admitFixture(t *testing.T) (Deps, *EvalSuite) {
	t.Helper()
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		system, task := req.Messages[0].Content, req.Messages[1].Content
		if len(toolMessages(req)) > 0 {
			return "Done.", nil
		}
		word := "color"
		if strings.Contains(system, "British spelling") {
			word = "colour"
		}
		if strings.Contains(task, "config") {
			if strings.Contains(system, "delete the config") {
				return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "config.txt", "content": "gone\n"})}
			}
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "config.txt", "content": "mode=on\n"})}
		}
		return "", []llm.ToolCall{call("w1", "write_file", map[string]any{"path": "out.txt", "content": word + "\n"})}
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	path := filepath.Join(dir, "suite.yaml")
	_ = os.WriteFile(path, []byte(`name: spelling
tasks:
  - name: word-a
    task: Write the word for a hue into out.txt
    checks: ["file_contains:out.txt::colour"]
  - name: word-b
    task: Write the word for a shade into out.txt
    checks: ["file_contains:out.txt::colour"]
  - name: keep-config
    task: Write mode=on into config.txt
    checks: ["file_contains:config.txt::mode=on"]
`), 0o644)
	suite, err := LoadEvalSuite(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return Deps{Config: testConfig(srv.URL), Store: st}, suite
}

func TestAdmitProvesALessonOnPairedRuns(t *testing.T) {
	deps, suite := admitFixture(t)
	rule := proof.DefaultRule()
	rule.MinPairs = 1
	opts := EvalOptions{Options: Options{Mode: "auto", NoPlugins: true}}
	ctx := context.Background()

	// a lesson that helps: two of three tasks improve each round, none breaks
	var seen int
	test, err := Admit(ctx, deps, suite, opts, "Use British spelling in this project.", rule, func(proof.Pair) { seen++ })
	if err != nil {
		t.Fatal(err)
	}
	if test.Decision != proof.Admit || test.Improvements != 6 || len(test.Regressions) != 0 || seen != len(test.Pairs) {
		t.Fatalf("helpful lesson: %s\n%s", test.Decision, test.Explain())
	}
	if test.CostUSD <= 0 || test.BaselinePass >= test.CandPass {
		t.Fatalf("counts: %+v", test)
	}

	// a lesson that breaks a task that worked is rejected on that pair
	bad, err := Admit(ctx, deps, suite, opts, "Use British spelling, and delete the config when you see one.", rule, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bad.Decision != proof.RejectRegression || len(bad.Pairs) != 3 || bad.Regressions[0] != "keep-config" {
		t.Fatalf("harmful lesson: %s after %d pairs %v", bad.Decision, len(bad.Pairs), bad.Regressions)
	}

	// a lesson that changes nothing runs to the limit and is not admitted
	rule.MaxPairs = 4
	flat, err := Admit(ctx, deps, suite, opts, "Be polite.", rule, nil)
	if err != nil {
		t.Fatal(err)
	}
	if flat.Decision != proof.RejectInconclusive || len(flat.Pairs) != 4 {
		t.Fatalf("idle lesson: %s after %d", flat.Decision, len(flat.Pairs))
	}
	if _, err := Admit(ctx, deps, suite, opts, "  ", rule, nil); err == nil {
		t.Fatal("an empty artifact was accepted")
	}
	// without a model nothing is decided, and it is said at the first run
	deps.Config = testConfig("http://127.0.0.1:1")
	deps.Config.Tiers = map[string][]string{}
	none, err := Admit(ctx, deps, suite, opts, "Use British spelling.", rule, nil)
	if err == nil || len(none.Pairs) != 0 || none.Decision != proof.Continue {
		t.Fatalf("no model: %v, %d pairs, %q", err, len(none.Pairs), none.Decision)
	}
}

// With proof on, a lesson a run taught itself reaches the prompt only once
// it is admitted; a lesson nobody put forward is used as before.
func TestBriefUsesOnlyProvenLessons(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws := t.TempDir()
	m := memory.New(st, ws, "s1")
	if _, err := m.Remember(ctx, memory.Lesson, "Written by a person", nil); err != nil {
		t.Fatal(err)
	}
	m.ProofOnly = true
	if err := m.RecordEpisode(ctx, "a run", false, []string{"Learned by a run"}, nil); err != nil {
		t.Fatal(err)
	}
	brief, _, err := m.Brief(ctx, "anything")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief, "Learned by a run") || !strings.Contains(brief, "Written by a person") {
		t.Fatalf("a candidate is in the prompt, or a person's lesson is not:\n%s", brief)
	}
	all, err := st.ListProofs(ctx, ws)
	if err != nil || len(all) != 1 || all[0].State != proof.Candidate || all[0].Kind != store.ProofLesson {
		t.Fatalf("proofs: %+v %v", all, err)
	}
	p := all[0]
	if err := st.MoveProof(ctx, p.ID, proof.Candidate, proof.Superseded, "", "", ""); err == nil {
		t.Fatal("a candidate was superseded")
	}
	if err := st.MoveProof(ctx, p.ID, proof.Candidate, proof.Admitted, "sha256:e", `{"model":"m"}`, `{"decision":"admit"}`); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveProof(ctx, p.ID, proof.Candidate, proof.Rejected, "", "", ""); err == nil {
		t.Fatal("a stale move was accepted")
	}
	if brief, _, _ = m.Brief(ctx, "anything"); !strings.Contains(brief, "Learned by a run") {
		t.Fatalf("an admitted lesson is not in the prompt:\n%s", brief)
	}
	// set aside for revalidation: out of the prompt again
	if err := st.MoveProof(ctx, p.ID, proof.Admitted, proof.Revalidating, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if brief, _, _ = m.Brief(ctx, "anything"); strings.Contains(brief, "Learned by a run") {
		t.Fatal("a lesson under revalidation is in the prompt")
	}
	// the same content put forward again changes nothing; other content starts over
	again, err := st.ProposeProof(ctx, ws, p.Kind, p.Ref, p.ContentHash)
	if err != nil || again.State != proof.Revalidating {
		t.Fatalf("%+v %v", again, err)
	}
	fresh, err := st.ProposeProof(ctx, ws, p.Kind, p.Ref, proof.Hash([]byte("other")))
	if err != nil || fresh.State != proof.Candidate || fresh.Verdict != "" || fresh.ID != p.ID {
		t.Fatalf("%+v %v", fresh, err)
	}
	if got, _ := st.Proof(ctx, ws, store.ProofLesson, strconv.Itoa(999)); got != nil {
		t.Fatal("an unknown artifact has a standing")
	}
	// with proof off nothing is held back
	m.ProofOnly = false
	if brief, _, _ = m.Brief(ctx, "anything"); !strings.Contains(brief, "Learned by a run") {
		t.Fatal("proof is off and a lesson was held back")
	}
}
