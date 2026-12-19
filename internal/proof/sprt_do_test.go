package proof

import (
	"math/rand"
	"strconv"
	"testing"
)

// An artifact that does nothing must be admitted no more often than the
// rule's alpha. A model that passes each task by a coin flip, with and
// without the artifact, gives discordant pairs that are noise in either
// direction; the test has to treat both directions alike.
func TestNeutralArtifactIsAdmittedAtMostAlpha(t *testing.T) {
	for _, n := range []int{20, 40} {
		rng := rand.New(rand.NewSource(int64(n)))
		tasks := make([]string, n)
		for i := range tasks {
			tasks[i] = "t" + strconv.Itoa(i)
		}
		const iters = 2000
		admitted := 0
		for it := 0; it < iters; it++ {
			test := NewTest(DefaultRule())
			test.Rule.BudgetUSD = 0
			pair := func(task string, first bool) error {
				test.Add(Pair{Task: task, Baseline: rng.Intn(2) == 0, Candidate: rng.Intn(2) == 0})
				return nil
			}
			if err := test.Run(tasks, pair, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if test.Decision == Admit {
				admitted++
			}
		}
		if rate := float64(admitted) / iters; rate > 0.05 {
			t.Errorf("%d tasks: a neutral artifact was admitted %.3f of the time", n, rate)
		}
	}
}
