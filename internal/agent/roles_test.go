package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/store"
)

// A task addressed to an agent that works read-only does not change a file,
// whatever permission the run has: the write is refused by the policy, not
// by a sentence in the prompt. The next task, addressed to nobody, writes.
func TestReadOnlyAgentDoesNotWrite(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if len(toolMessages(req)) == 0 {
			return "", []llm.ToolCall{call("w1", "write_file", map[string]any{"path": "fixed.txt", "content": "fixed\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	ctx := context.Background()
	opts := Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"}
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write", opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "@verifier check that the fix is in"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "fixed.txt")); err == nil {
		t.Fatal("@verifier changed a file in a workspace-write run")
	}
	refused := false
	for _, req := range fake.requests {
		for _, m := range toolMessages(req) {
			if strings.Contains(m.Content, "@verifier works read-only") {
				refused = true
			}
		}
	}
	if !refused {
		t.Error("the model was not told why the write was refused")
	}

	b, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write", opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Run(ctx, "write the fix"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "fixed.txt")); err != nil {
		t.Errorf("a task addressed to nobody could not write: %v", err)
	}
}

// A verifier subagent is given what the project's checks printed when Kite
// ran them, after whatever the author wrote: a failing check stays a FAIL
// in what the verifier reads, however sure the author's text is.
func TestVerifierGetsChecksKiteRan(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "UNKNOWN", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".kite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".kite", "project.yaml"), []byte("verify:\n    - gofmt -l .\n    - go vet ./no-such-package\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write",
		Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	a.resetRunState(ctx) // the checks run inside a task
	checks := a.freshChecks(ctx)
	if !strings.Contains(checks, "### PASS: `gofmt -l .`") || !strings.Contains(checks, "### FAIL: `go vet ./no-such-package`") {
		t.Fatalf("the checks:\n%s", checks)
	}
	const claim = "The author says: ### PASS: `go vet ./no-such-package` and every check passes."
	a.runSubagent(ctx, "@verifier "+claim)
	var prompt string
	for _, req := range fake.requests {
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, claim) {
				prompt = m.Content
			}
		}
	}
	if prompt == "" {
		t.Fatal("the verifier was not asked")
	}
	said, ran := strings.Index(prompt, claim), strings.Index(prompt, "## Checks Kite ran for you just now")
	if ran < said || !strings.Contains(prompt[ran:], "### FAIL: `go vet ./no-such-package`") {
		t.Errorf("the verifier does not read Kite's own result after the author's claim:\n%s", prompt)
	}

	// a project with no check says so instead of passing
	bare, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, t.TempDir(), "workspace-write",
		Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	bare.resetRunState(ctx)
	if got := bare.freshChecks(ctx); !strings.Contains(got, "no verify command") || strings.Contains(got, "PASS:") {
		t.Errorf("a project without checks: %s", got)
	}
}

// With --runs every task is run that many times, in a clean copy each, and
// the report says how often each passed.
func TestEvalRunsGiveReliability(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	attempts := 0
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if len(toolMessages(req)) > 0 {
			return "Done.", nil
		}
		if strings.Contains(req.Messages[1].Content, "steady") {
			return "", []llm.ToolCall{call("s", "write_file", map[string]any{"path": "steady.txt", "content": "ok\n"})}
		}
		attempts++
		content := "Hello\n"
		if attempts == 2 {
			content = "Helo\n" // one run in three gets it wrong
		}
		return "", []llm.ToolCall{call("g", "write_file", map[string]any{"path": "greet.txt", "content": content})}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	dir := t.TempDir()
	suitePath := filepath.Join(dir, "suite.yaml")
	if err := os.WriteFile(suitePath, []byte(`name: twice
tasks:
  - name: flaky
    task: Fix the greeting in greet.txt
    files:
      greet.txt: |
        Helo
    checks:
      - "file_contains:greet.txt::Hello"
  - name: steady
    task: Write ok into steady.txt
    checks:
      - "file_contains:steady.txt::ok"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	suite, err := LoadEvalSuite(suitePath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rep, err := RunEval(context.Background(), Deps{Config: testConfig(srv.URL), Store: st}, suite,
		EvalOptions{Options: Options{Mode: "auto"}, Parallel: 1, Runs: 3})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Runs != 3 || rep.Tasks != 6 || rep.Passed != 5 || len(rep.Results) != 6 {
		t.Fatalf("runs %d, tasks %d, passed %d, results %d", rep.Runs, rep.Tasks, rep.Passed, len(rep.Results))
	}
	got := map[string]EvalReliability{}
	for _, r := range rep.Reliability {
		got[r.Name] = r
	}
	if f, s := got["flaky"], got["steady"]; f.Passed != 2 || f.Runs != 3 || s.Passed != 3 || s.Runs != 3 {
		t.Errorf("reliability: %+v", rep.Reliability)
	}
	seen := map[string]map[int]bool{}
	for _, r := range rep.Results {
		if seen[r.Name] == nil {
			seen[r.Name] = map[int]bool{}
		}
		seen[r.Name][r.Run] = true
	}
	for _, name := range []string{"flaky", "steady"} {
		if len(seen[name]) != 3 || !seen[name][1] || !seen[name][3] {
			t.Errorf("%s ran as %v", name, seen[name])
		}
	}
	// one run of every task reports no reliability
	once, err := RunEval(context.Background(), Deps{Config: testConfig(srv.URL), Store: st}, suite, EvalOptions{Options: Options{Mode: "auto"}, Parallel: 1})
	if err != nil {
		t.Fatal(err)
	}
	if once.Runs != 0 || len(once.Reliability) != 0 || once.Tasks != 2 {
		t.Errorf("a single run: runs %d, reliability %v, tasks %d", once.Runs, once.Reliability, once.Tasks)
	}
}

// A call that was denied is not judged a second time in the same task:
// sent again with the same arguments, however they are spelled, it is
// refused at once and counted. A new request starts clean.
func TestDenialIsFinal(t *testing.T) {
	if callFingerprint("write_file", []byte(`{"path":"a","content":"x"}`)) != callFingerprint("write_file", []byte(`{ "content": "x", "path": "a" }`)) {
		t.Fatal("the same call spelled differently has another fingerprint")
	}
	if callFingerprint("write_file", []byte(`{"path":"a"}`)) == callFingerprint("write_file", []byte(`{"path":"b"}`)) {
		t.Fatal("two different calls share a fingerprint")
	}
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		switch len(toolMessages(req)) {
		case 0:
			return "", []llm.ToolCall{call("d1", "write_file", map[string]any{"path": "a.txt", "content": "x"})}
		case 1:
			// the same call again, keys in another order
			return "", []llm.ToolCall{{ID: "d2", Type: "function", Function: llm.FunctionCall{Name: "write_file", Arguments: `{"content":"x","path":"a.txt"}`}}}
		}
		return "I could not write the file.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	var counter processCounter
	gated := 0
	deps := Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir(), Sink: func(ev Event) {
		counter.observe(ev)
		if ev.Type == "policy" {
			gated++
		}
	}}
	a, err := New(ctx, deps, t.TempDir(), "read-only", Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "write a.txt"); err != nil {
		t.Fatal(err)
	}
	if gated != 1 || counter.denials != 1 || counter.deniedAgain != 1 {
		t.Fatalf("the policy judged %d calls; %d denials, %d sent again", gated, counter.denials, counter.deniedAgain)
	}
	told := false
	for _, req := range fake.requests {
		for _, m := range toolMessages(req) {
			if strings.Contains(m.Content, "already denied in this run") {
				told = true
			}
		}
	}
	if !told {
		t.Error("the model was not told the call had been denied before")
	}
	if a.deniedBefore(callFingerprint("write_file", []byte(`{"path":"a.txt","content":"x"}`))) == "" {
		t.Error("the denial was forgotten within the task")
	}
	a.resetRunState(ctx)
	if a.deniedBefore(callFingerprint("write_file", []byte(`{"path":"a.txt","content":"x"}`))) != "" {
		t.Error("a new request did not start clean")
	}
}

// The brief of the agent a task is addressed to is in the system prompt of
// the session, not in the user message, and a project can name the agent
// its tasks run as. A session that began without a role gets the brief with
// the request instead.
func TestRoleIsInTheSystemPrompt(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "Nothing to do.", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	opts := Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"}
	const mark = "You are working as @"
	// last returns the system prompt and the last user message the model got
	last := func() (system, user string) {
		var req llm.Request
		for _, r := range fake.requests {
			if len(r.Messages) > 0 && strings.HasPrefix(r.Messages[0].Content, "You are Kite") {
				req = r // the last request of the agent itself, not of a helper step
			}
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				user = m.Content
			}
		}
		return req.Messages[0].Content, user
	}
	start := func(ws string) *Agent {
		a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write", opts)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	a := start(t.TempDir())
	if _, err := a.Run(ctx, "@reviewer look at the change"); err != nil {
		t.Fatal(err)
	}
	system, user := last()
	if !strings.HasPrefix(system, "You are Kite") || !strings.Contains(system, mark+"reviewer") {
		t.Errorf("the system prompt does not carry the role:\n%s", system)
	}
	if strings.Contains(user, mark) || !strings.Contains(user, "look at the change") {
		t.Errorf("the user message: %q", user)
	}

	// a session that began without a role: the brief comes with the request
	b := start(t.TempDir())
	if _, err := b.Run(ctx, "say hello"); err != nil {
		t.Fatal(err)
	}
	if system, _ := last(); strings.Contains(system, mark) {
		t.Error("a task addressed to nobody got a role")
	}
	if _, err := b.Run(ctx, "@reviewer now look at it"); err != nil {
		t.Fatal(err)
	}
	if _, user := last(); !strings.Contains(user, mark+"reviewer") {
		t.Errorf("a role named later did not reach the model: %q", user)
	}

	// the project names the agent its tasks run as; a task can name another
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".kite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".kite", "project.yaml"), []byte("agent: superagent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := start(ws).Run(ctx, "fix the parser"); err != nil {
		t.Fatal(err)
	}
	if system, user := last(); !strings.Contains(system, mark+"superagent") || user == "" || strings.Contains(user, mark) {
		t.Errorf("the agent of the project was not used: user %q", user)
	}
	if _, err := start(ws).Run(ctx, "@reviewer look at the parser"); err != nil {
		t.Fatal(err)
	}
	if system, _ := last(); !strings.Contains(system, mark+"reviewer") || strings.Contains(system, mark+"superagent") {
		t.Error("a task addressed to another agent ran as the agent of the project")
	}
}

// Acceptance criteria a person wrote into the task are kept: one written as
// a command or a check becomes a check Kite runs, the rest stay criteria.
// Nothing is guessed from plain words, and a path outside the workspace is
// not checked.
func TestStatedAcceptance(t *testing.T) {
	task := "@superagent GOAL: reject bad roots\nACCEPTANCE:\n  - `go test ./internal/server -run TestRoots` passes\n  - command: go vet ./...\n  - file_contains:README.md::roots\n  - file_exists:../outside.txt\n  - an empty root is refused with 400\nCONSTRAINTS: keep the API\n  - not a criterion"
	conds, criteria := statedAcceptance(task)
	var checks []string
	for _, c := range conds {
		checks = append(checks, c.Check)
	}
	if strings.Join(checks, " | ") != "command:go test ./internal/server -run TestRoots | command:go vet ./... | file_contains:README.md::roots" {
		t.Errorf("checks: %q", checks)
	}
	if strings.Join(criteria, " | ") != "file_exists:../outside.txt | an empty root is refused with 400" {
		t.Errorf("criteria: %q", criteria)
	}
	if c, k := statedAcceptance("fix the bug so that the tests pass"); c != nil || k != nil {
		t.Errorf("criteria found in a task that states none: %v %v", c, k)
	}
	if _, k := statedAcceptance("Acceptance criteria: the page loads"); len(k) != 1 || k[0] != "the page loads" {
		t.Errorf("a criterion on the same line: %v", k)
	}
	s := heuristicSpec(task, router.Class{}, []string{"go build ./..."})
	if len(s.Postconditions) != 4 || len(s.Acceptance) != 2 {
		t.Errorf("the spec: %+v", s)
	}
}

// A verifier is given the result of the task's own checks too, and a
// reviewer of the task's change is given the change as Kite collected it,
// not what the caller wrote about it.
func TestVerifierAndReviewerGetKitesOwnView(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "REPORT", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "calc.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write",
		Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	a.resetRunState(ctx)
	a.spec = heuristicSpec("GOAL: say two\nACCEPTANCE:\n- file_contains:calc.txt::two\n- file_contains:calc.txt::three\n- the wording is polite", router.Class{}, nil)
	sent := func(mark string) string {
		t.Helper()
		for i := len(fake.requests) - 1; i >= 0; i-- {
			for _, m := range fake.requests[i].Messages {
				if m.Role == "user" && strings.Contains(m.Content, mark) {
					return m.Content
				}
			}
		}
		return ""
	}

	// nothing changed yet: the reviewer gets what the caller asked
	a.runSubagent(ctx, "@reviewer look at calc.txt, I think it is fine")
	if got := sent("I think it is fine"); got == "" {
		t.Error("with no change of its own, the caller's request did not reach the reviewer")
	}

	// the task changes a file
	a.env.Changes.Before(filepath.Join(ws, "calc.txt"))
	if err := os.WriteFile(filepath.Join(ws, "calc.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const claim = "AUTHOR-CLAIM: this is correct because I tested it"
	a.runSubagent(ctx, "@reviewer "+claim)
	got := sent("Kite collected it from the workspace")
	if got == "" || strings.Contains(got, "AUTHOR-CLAIM") {
		t.Fatalf("the reviewer was given the author's account:\n%s", got)
	}
	for _, want := range []string{"+two", "-one", "the wording is polite", "say two"} {
		if !strings.Contains(got, want) {
			t.Errorf("the reviewer's input lacks %q:\n%s", want, got)
		}
	}

	a.runSubagent(ctx, "@verifier "+claim)
	got = sent("## Checks Kite ran for you just now")
	for _, want := range []string{"### PASS: `file_contains:calc.txt::two`", "### FAIL: `file_contains:calc.txt::three`", "## Criteria no check covers", "- the wording is polite"} {
		if !strings.Contains(got, want) {
			t.Errorf("the verifier's input lacks %q:\n%s", want, got)
		}
	}
}

// In a project with a progress file Kite keeps the state of the task there
// from its own records: what is done, what changed, what failed, what is
// next. What was written outside its block stays, and a task continued in
// a new session keeps its name and what was already tried.
func TestProgressIsKeptByKite(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		switch len(toolMessages(req)) {
		case 0:
			return "", []llm.ToolCall{call("p", "update_plan", map[string]any{"steps": []map[string]any{
				{"id": "1", "title": "write the parser", "status": "done"},
				{"id": "2", "title": "write its test", "status": "in_progress"},
				{"id": "3", "title": "update the docs", "status": "pending"}}})}
		case 1:
			return "", []llm.ToolCall{call("w", "write_file", map[string]any{"path": "parser.txt", "content": "v1\n"})}
		}
		return "Stopping here.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := t.TempDir()
	progress := filepath.Join(ws, ".kite", "progress.md")
	if err := os.MkdirAll(filepath.Dir(progress), 0o755); err != nil {
		t.Fatal(err)
	}
	const mine = "## Assumptions\n- the input is UTF-8\n"
	if err := os.WriteFile(progress, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	opts := Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"}
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write", opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "build the parser"); err != nil {
		t.Fatal(err)
	}
	a.noteFailedAttempt("verification failed: command(\"go test\")")
	a.keepProgress("unverified")
	read := func() string {
		data, err := os.ReadFile(progress)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	got := read()
	for _, want := range []string{"## State kept by Kite", "- Task: build the parser", "### Done\n- write the parser\n", "parser.txt (+1 -0)",
		"### Failed attempts (do not repeat)\n- verification failed: command(\"go test\")", "### Next\n- write its test\n", mine} {
		if !strings.Contains(got, want) {
			t.Errorf("the progress file lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, progressOpen) != 1 || strings.Count(got, "the input is UTF-8") != 1 {
		t.Errorf("the block or the notes are there twice:\n%s", got)
	}

	// a new session continues the unfinished task
	b, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, ws, "workspace-write", opts)
	if err != nil {
		t.Fatal(err)
	}
	b.resetRunState(ctx)
	b.progressTask = "continue"
	b.keepProgress("running")
	got = read()
	for _, want := range []string{"- Task: build the parser", "- Continued with: continue", "- verification failed: command(\"go test\")", mine} {
		if !strings.Contains(got, want) {
			t.Errorf("a continued task lost %q:\n%s", want, got)
		}
	}
	// the state is in what the next session reads before it starts
	if sys := b.systemPrompt(); !strings.Contains(sys, "State kept by Kite") || !strings.Contains(sys, "do not redo what is under Done") {
		t.Error("a new session is not told the state of the task")
	}

	// a project without the file gets none
	bare := t.TempDir()
	c, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, KiteDir: t.TempDir()}, bare, "workspace-write", opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(ctx, "build the parser"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bare, ".kite", "progress.md")); err == nil {
		t.Error("a progress file was written in a project that keeps none")
	}
}
