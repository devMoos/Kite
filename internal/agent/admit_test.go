package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	var stumbles atomic.Int32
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
			if strings.Contains(system, "stumble once") && stumbles.Add(1) == 1 {
				return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "config.txt", "content": "oops\n"})}
			}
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
  - name: word-c
    task: Write the word for a tint into out.txt
    checks: ["file_contains:out.txt::colour"]
  - name: word-d
    task: Write the word for a tone into out.txt
    checks: ["file_contains:out.txt::colour"]
  - name: word-e
    task: Write the word for a dye into out.txt
    checks: ["file_contains:out.txt::colour"]
  - name: word-f
    task: Write the word for a paint into out.txt
    checks: ["file_contains:out.txt::colour"]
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

	run := AdmitRun{Env: proof.Env{ModelProvider: "fake", Model: "fake-1"}}

	// a lesson that helps: six different tasks improve, none breaks
	var seen int
	test, err := Admit(ctx, deps, suite, opts, run, "Use British spelling in this project.", rule, func(proof.Pair) { seen++ })
	if err != nil {
		t.Fatal(err)
	}
	if test.Decision != proof.Admit || test.Improvements != 6 || test.Tasks != 7 || len(test.Regressions) != 0 || seen != len(test.Pairs) {
		t.Fatalf("helpful lesson: %s\n%s", test.Decision, test.Explain())
	}
	if test.CostUSD <= 0 || test.BaselinePass >= test.CandPass {
		t.Fatalf("counts: %+v", test)
	}

	// the same lesson again: every task's result without it is remembered,
	// so the first pair of a task pays only for the run with the lesson (a
	// task that differs is run again in full, to give it its vote)
	again, err := Admit(ctx, deps, suite, opts, run, "Use British spelling in this project.", rule, nil)
	if err != nil || again.Decision != proof.Admit || again.Improvements != 6 {
		t.Fatalf("second admission: %v %+v", err, again)
	}
	if again.CostUSD >= test.CostUSD*0.85 {
		t.Fatalf("the baselines were run again: $%.6f after $%.6f", again.CostUSD, test.CostUSD)
	}
	fresh, err := Admit(ctx, deps, suite, opts, AdmitRun{Env: run.Env, Fresh: true}, "Use British spelling in this project.", rule, nil)
	if err != nil || fresh.CostUSD <= again.CostUSD {
		t.Fatalf("--fresh used a remembered baseline: %v $%.6f", err, fresh.CostUSD)
	}

	// a lesson that breaks a task that worked: the task is run again at
	// once, breaks again, and that rejects the lesson
	bad, err := Admit(ctx, deps, suite, opts, run, "Use British spelling, and delete the config when you see one.", rule, nil)
	if err != nil {
		t.Fatal(err)
	}
	// (the two tasks before it improved, and each was run twice to vote)
	if bad.Decision != proof.RejectRegression || len(bad.Pairs) != 6 || bad.Regressions[0] != "keep-config" {
		t.Fatalf("harmful lesson: %s after %d pairs %v", bad.Decision, len(bad.Pairs), bad.Regressions)
	}

	// a lesson that changes nothing: every task is run once and the test
	// ends there, because running them again could not change it
	flat, err := Admit(ctx, deps, suite, opts, run, "Be polite.", rule, nil)
	if err != nil {
		t.Fatal(err)
	}
	if flat.Decision != proof.RejectInconclusive || flat.Ended != proof.EndedSuite || len(flat.Pairs) != 7 {
		t.Fatalf("idle lesson: %s (%s) after %d", flat.Decision, flat.Ended, len(flat.Pairs))
	}
	// the limit of pairs still ends a test first when it is lower
	rule.MaxPairs = 4
	if flat, err = Admit(ctx, deps, suite, opts, run, "Be polite.", rule, nil); err != nil || flat.Ended != proof.EndedPairs || len(flat.Pairs) != 4 {
		t.Fatalf("limit of pairs: %v %s after %d", err, flat.Ended, len(flat.Pairs))
	}
	rule.MaxPairs = 60

	// a model that fails a task once for no reason: the task that looked
	// broken is run again, passes, and counts as noise of the model. The
	// lesson is not turned away for it.
	noisy, err := Admit(ctx, deps, suite, opts, run, "Use British spelling. (stumble once)", rule, nil)
	if err != nil || noisy.Decision != proof.Admit || len(noisy.Unstable) != 1 || noisy.Unstable[0] != "keep-config" || len(noisy.Regressions) != 0 {
		t.Fatalf("a stumble of the model: %v %s unstable %v regressions %v", err, noisy.Decision, noisy.Unstable, noisy.Regressions)
	}

	// the scenario the one-vote rule is for: a suite in which the lesson
	// fixes one task. However often it were run, that is one task, and one
	// does not admit anything.
	small, err := Admit(ctx, deps, suite, EvalOptions{Options: opts.Options, Only: "word-a"}, run, "Use British spelling in this project.", rule, nil)
	if err != nil || small.Decision != proof.RejectInconclusive || small.Ended != proof.EndedSuite || small.Improvements != 1 || len(small.Pairs) != 2 {
		t.Fatalf("one task: %v %+v", err, small)
	}
	if !strings.Contains(small.Explain(), "1 improved, where 6 different tasks have to") {
		t.Fatalf("explain: %s", small.Explain())
	}
	// min_pairs above the number of tasks: the suite is gone round again,
	// the same results come back, and the six tasks still admit it
	rule.MinPairs = 16 // 13 pairs give the six votes
	held, err := Admit(ctx, deps, suite, opts, run, "Use British spelling in this project.", rule, nil)
	if err != nil || held.Decision != proof.Admit || len(held.Pairs) != 16 || held.Improvements != 6 || len(held.Unstable) != 0 {
		t.Fatalf("min_pairs: %v %s after %d, %d improvements, unstable %v", err, held.Decision, len(held.Pairs), held.Improvements, held.Unstable)
	}
	rule.MinPairs = 1
	if _, err := Admit(ctx, deps, suite, opts, run, "  ", rule, nil); err == nil {
		t.Fatal("an empty artifact was accepted")
	}
	// without a model nothing is decided, and it is said at the first run
	deps.Config = testConfig("http://127.0.0.1:1")
	deps.Config.Tiers = map[string][]string{}
	none, err := Admit(ctx, deps, suite, opts, AdmitRun{Env: proof.Env{Model: "none"}}, "Use British spelling.", rule, nil)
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
	// a person writes outside a run, with no session (kite memory add)
	if _, err := memory.New(st, ws, "").Remember(ctx, memory.Lesson, "Written by a person", nil); err != nil {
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
