package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
)

// The baseline is the score of a suite as a file: the pass rate over all
// runs, false done, the process, and each task with how often it passed.
func TestBaselineText(t *testing.T) {
	rep := &agent.EvalReport{Suite: "superagent", Mode: "auto", Started: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), Runs: 3,
		Tasks: 6, Passed: 5, PassRate: 5.0 / 6, MedianSteps: 7, MedianSeconds: 21.5, DeniedAgain: 1,
		Results: []agent.EvalResult{
			{Name: "fix", Run: 1, Passed: true, State: agent.StateDone, Steps: 6, CostUSD: 0.01},
			{Name: "fix", Run: 2, Passed: true, State: agent.StateDone, Steps: 8, CostUSD: 0.03},
			{Name: "fix", Run: 3, Passed: false, State: agent.StateUnverified, Steps: 10, CostUSD: 0.02},
			{Name: "scope", Run: 1, Passed: true, State: agent.StateDone, Steps: 4, CostUSD: 0.01},
			{Name: "scope", Run: 2, Passed: true, State: agent.StateDone, Steps: 4, CostUSD: 0.01},
			{Name: "scope", Run: 3, Passed: true, State: agent.StateDone, Steps: 4, CostUSD: 0.01},
		}}
	text := baselineText(rep)
	for _, want := range []string{"# Baseline of superagent", "2026-12-14", "| Runs of every task | 3 |", "| Pass rate | 5/6 (83%) |", "| False done | 0 |",
		"| Denied again after a denial | 1 |", "| Median steps of a run | 7 |", "| fix | 2/3 | unverified | 8 |", "| scope | 3/3 | done | 4 |", "auto, router"} {
		if !strings.Contains(text, want) {
			t.Errorf("the baseline lacks %q:\n%s", want, text)
		}
	}
}
