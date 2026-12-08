package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// The suite grades with its own checks: a task the agent solves passes, a
// task it claims to have solved but did not fails and counts as "false done".
func TestEvalSuiteGradesIndependently(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		first := req.Messages[1].Content
		done := len(toolMessages(req)) > 0
		switch {
		case strings.Contains(first, "greeting") && !done:
			return "", []llm.ToolCall{call("g1", "write_file", map[string]any{"path": "greet.py", "content": "print(\"Hello\")\n"})}
		case strings.Contains(first, "LIMIT") && !done:
			// does the wrong thing, then claims success
			return "", []llm.ToolCall{call("s1", "write_file", map[string]any{"path": "settings.py", "content": "LIMIT = 11\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "fixture"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "fixture", "settings.py"), []byte("LIMIT = 10\n"), 0o644)
	suitePath := filepath.Join(dir, "suite.yaml")
	_ = os.WriteFile(suitePath, []byte(`name: demo
tasks:
  - name: fix-greeting
    task: Fix the greeting in greet.py
    files:
      greet.py: |
        print("Helo")
    checks:
      - "file_contains:greet.py::Hello"
      - "command:test -f greet.py"
  - name: rename-limit
    task: Rename LIMIT to MAX_ITEMS in settings.py
    workspace: fixture
    checks:
      - "file_contains:settings.py::MAX_ITEMS"
`), 0o644)
	suite, err := LoadEvalSuite(suitePath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var seen []string
	rep, err := RunEval(context.Background(), Deps{Config: testConfig(srv.URL), Store: st}, suite,
		EvalOptions{Options: Options{Mode: "auto"}, Parallel: 2, Progress: func(r EvalResult) { seen = append(seen, r.Name) }})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tasks != 2 || rep.Passed != 1 || rep.PassRate != 0.5 || len(seen) != 2 {
		t.Fatalf("report: %+v", rep)
	}
	if !rep.Results[0].Passed || rep.Results[1].Passed {
		t.Fatalf("results: %+v", rep.Results)
	}
	if rep.CostUSD <= 0 || rep.CostPerSolved != rep.CostUSD {
		t.Fatalf("cost %v per solved %v", rep.CostUSD, rep.CostPerSolved)
	}
	if rep.Results[1].State != StateUnverified || rep.Results[1].Checks[0].OK {
		t.Fatalf("second task: %+v", rep.Results[1])
	}
	// the fixture itself is never modified
	if b, _ := os.ReadFile(filepath.Join(dir, "fixture", "settings.py")); string(b) != "LIMIT = 10\n" {
		t.Fatalf("fixture changed: %q", b)
	}

	if _, err := LoadEvalSuite(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing suite accepted")
	}
	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("tasks:\n  - task: x\n"), 0o644)
	if _, err := LoadEvalSuite(bad); err == nil || !strings.Contains(err.Error(), "no checks") {
		t.Fatalf("ungradable suite accepted: %v", err)
	}
}
