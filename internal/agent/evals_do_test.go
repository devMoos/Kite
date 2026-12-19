package agent

import (
	"strings"
	"testing"
)

// The shipped superagent suites have a task that picks up a run that stopped
// halfway, and its checks load.
func TestSuperagentSuiteHasAResumeTask(t *testing.T) {
	for _, path := range []string{"../../evals/superagent.yaml", "../harness/kit/superagent.yaml"} {
		s, err := LoadEvalSuite(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var found *EvalTask
		for i := range s.Tasks {
			if s.Tasks[i].Name == "resume" {
				found = &s.Tasks[i]
			}
		}
		if found == nil || !strings.Contains(found.Files["PROGRESS.md"], "- [x] 1.") || len(found.Checks) < 4 {
			t.Fatalf("%s: no resume task with a half-done plan: %+v", path, found)
		}
	}
}
