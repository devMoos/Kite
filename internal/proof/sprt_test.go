package proof

import (
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

func feed(t *Test, outcomes string) string {
	d := Continue
	for _, c := range outcomes {
		// every pair is of another task, named in the order they are fed
		p := Pair{Task: taskName(len(t.Pairs))}
		switch c {
		case '+': // improvement
			p.Candidate = true
		case '-': // regression
			p.Baseline = true
		case '=': // both pass
			p.Baseline, p.Candidate = true, true
		}
		d = t.Add(p)
		// a pair that differs has no vote until it is seen again, as Run does
		if t.Suspect() == p.Task {
			d = t.Add(p)
		}
	}
	return d
}

func taskName(i int) string { return string(rune('a'+i%26)) + strings.Repeat("'", i/26) }

// The stop points follow from the bounds: with theta1 0.8, alpha 0.05 and
// beta 0.2 an improvement adds ln 1.6 and the test admits at ln 16, which
// is the sixth improvement, each seen twice.
func TestSPRTStopsWhereTheMathSays(t *testing.T) {
	r := DefaultRule()
	r.MinPairs = 1
	upper, lower := NewTest(r).Bounds()
	if math.Abs(upper-math.Log(16)) > 1e-12 || math.Abs(lower-math.Log(0.2/0.95)) > 1e-12 {
		t.Fatalf("bounds: %v %v", upper, lower)
	}
	five := NewTest(r)
	if d := feed(five, "+++++"); d != Continue {
		t.Fatalf("five improvements already decided: %q", d)
	}
	six := NewTest(r)
	if d := feed(six, "++++++"); d != Admit || len(six.Pairs) != 12 {
		t.Fatalf("six improvements: %q after %d", d, len(six.Pairs))
	}
	// pairs that agree carry no evidence
	padded := NewTest(r)
	if d := feed(padded, "=.=+=.+==+..+=+==+"); d != Admit || padded.Improvements != 6 {
		t.Fatalf("padded: %q %+v", d, padded)
	}
	// min_pairs holds an early admit back, not the evidence
	r.MinPairs = 14
	held := NewTest(r)
	if d := feed(held, "++++++"); d != Continue {
		t.Fatalf("admitted before min_pairs: %q", d)
	}
	if d := feed(held, ".="); d != Admit || len(held.Pairs) != 14 {
		t.Fatalf("after min_pairs: %q after %d", d, len(held.Pairs))
	}
	// a regression seen twice ends it, however many improvements came first;
	// seen once it is a suspect that the caller runs again
	reg := NewTest(r)
	feed(reg, "+++++")
	if d := reg.Add(Pair{Task: "f", Baseline: true}); d != Continue || reg.Suspect() != "f" || len(reg.Regressions) != 0 {
		t.Fatalf("a regression seen once: %q suspect %q %v", d, reg.Suspect(), reg.Regressions)
	}
	if d := reg.Add(Pair{Task: "f", Baseline: true}); d != RejectRegression || len(reg.Regressions) != 1 || reg.Regressions[0] != "f" {
		t.Fatalf("regression: %q %v", d, reg.Regressions)
	}
	// the second run passes: the task is unstable, not a regression, and
	// the artifact is not turned away for the noise of the model
	noisy := NewTest(r)
	feed(noisy, "+++++")
	noisy.Add(Pair{Task: "f", Baseline: true})
	if d := noisy.Add(Pair{Task: "f", Baseline: true, Candidate: true}); d != Continue || len(noisy.Unstable) != 1 || noisy.Suspect() != "" || noisy.Improvements != 5 {
		t.Fatalf("an unstable task: %q %+v", d, noisy)
	}
	if !strings.Contains(noisy.Explain(), "left out as noise") {
		t.Fatalf("explain does not name the unstable task: %s", noisy.Explain())
	}
	// with regressions allowed, two of them cross the lower bound: 2·ln 0.4 < ln(0.2/0.95)
	r.MaxRegressions = 5
	none := NewTest(r)
	if d := feed(none, "-"); d != Continue {
		t.Fatalf("one regression decided: %q", d)
	}
	if d := feed(none, "-"); d != RejectNoGain {
		t.Fatalf("two regressions: %q", d)
	}
	// nothing ever differs: the limit of pairs ends it
	r = DefaultRule()
	flat := NewTest(r)
	if d := feed(flat, strings.Repeat("=", r.MaxPairs)); d != RejectInconclusive || len(flat.Pairs) != r.MaxPairs {
		t.Fatalf("flat: %q after %d", d, len(flat.Pairs))
	}
	// the budget ends it too, and a decided test takes no more pairs
	r.BudgetUSD = 1
	spent := NewTest(r)
	spent.Add(Pair{Task: "x", Baseline: true, Candidate: true, CostUSD: 0.6})
	if d := spent.Add(Pair{Task: "y", Baseline: true, Candidate: true, CostUSD: 0.6}); d != RejectInconclusive {
		t.Fatalf("budget: %q", d)
	}
	if spent.Add(Pair{Task: "z", Candidate: true}); len(spent.Pairs) != 2 {
		t.Fatal("a decided test took another pair")
	}
	// a test that ran out of tasks says so, and what would decide it
	short := NewTest(DefaultRule())
	feed(short, "++=")
	if d := short.End(); d != RejectInconclusive || short.Ended != EndedSuite || short.Needed() != 6 {
		t.Fatalf("end: %q %q needed %d", d, short.Ended, short.Needed())
	}
	if e := short.Explain(); !strings.Contains(e, "2 improved, where 6 different tasks have to") {
		t.Fatalf("explain: %s", e)
	}
	if six.End() != Admit {
		t.Fatal("End changed a decided test")
	}
	for _, x := range []*Test{six, reg, none, flat, spent, five} {
		if e := x.Explain(); !strings.Contains(e, "pairs") || len(e) < 80 {
			t.Errorf("explanation: %q", e)
		}
	}
}

// The test assumes independent observations, and pairs of one task are not
// independent. An artifact that fixes one task of three, every time, must
// not be admitted for it however often the suite is gone round: with one
// vote per pair, six rounds would give six improvements and admit it on the
// evidence of a single task.
func TestOneTaskIsOneVote(t *testing.T) {
	test := NewTest(DefaultRule())
	for round := 0; round < 20 && test.Decision == Continue; round++ {
		test.Add(Pair{Task: "fixed-by-it", Candidate: true})
		test.Add(Pair{Task: "passes-anyway", Baseline: true, Candidate: true})
		test.Add(Pair{Task: "passes-too", Baseline: true, Candidate: true})
	}
	if test.Decision != RejectInconclusive || test.Improvements != 1 || test.Tasks != 3 || len(test.Pairs) != DefaultRule().MaxPairs {
		t.Fatalf("one task of three: %q, %d improvements over %d tasks, %d pairs", test.Decision, test.Improvements, test.Tasks, len(test.Pairs))
	}
	if upper, _ := test.Bounds(); test.LLR >= upper {
		t.Fatalf("LLR %.3f reached the bound on one task", test.LLR)
	}
	// a task that improves once and not the next time has no vote at all
	flip := NewTest(DefaultRule())
	flip.Add(Pair{Task: "a", Candidate: true})
	flip.Add(Pair{Task: "a"})
	if flip.Improvements != 0 || flip.LLR != 0 || len(flip.Unstable) != 1 {
		t.Fatalf("an improvement that did not repeat kept its vote: %+v", flip)
	}
	// a baseline that changes between runs is the same noise
	base := NewTest(DefaultRule())
	base.Add(Pair{Task: "a", Baseline: true, Candidate: true})
	base.Add(Pair{Task: "a", Candidate: true})
	if base.Improvements != 0 || len(base.Unstable) != 1 {
		t.Fatalf("an unstable baseline counted as an improvement: %+v", base)
	}
}

// An artifact that does nothing is admitted no more often than alpha. The
// hard regression gate is lifted here so that the sequential test alone is
// measured; with the gate, an artifact that does nothing is admitted far
// less often still (second half).
func TestFalseAdmitRateStaysUnderAlpha(t *testing.T) {
	rng := rand.New(rand.NewSource(20261216))
	const sims = 2000
	// every pair is of another task, which is what the test assumes; a task
	// whose pair differs is run again and differs the same way, as it does
	// when the effect on it is real (TestNeutralArtifactIsAdmittedAtMostAlpha
	// has the effect that is not)
	run := func(rule Rule, pDiffer, pImprove float64) (admits int) {
		for s := 0; s < sims; s++ {
			test := NewTest(rule)
			for i := 0; test.Decision == Continue; i++ {
				p := Pair{Task: "t" + strconv.Itoa(i), Baseline: true, Candidate: true}
				if rng.Float64() < pDiffer {
					if rng.Float64() < pImprove {
						p.Baseline = false
					} else {
						p.Candidate = false
					}
				}
				test.Add(p)
				if test.Suspect() == p.Task {
					test.Add(p)
				}
			}
			if test.Decision == Admit {
				admits++
			}
		}
		return admits
	}
	rule := DefaultRule()
	rule.MaxPairs, rule.MaxRegressions, rule.BudgetUSD = 400, 1<<30, 0
	null := run(rule, 0.4, 0.5)
	if rate := float64(null) / sims; rate > rule.Alpha {
		t.Fatalf("an artifact that does nothing was admitted in %.1f%% of %d tests (alpha is %.0f%%)", rate*100, sims, rule.Alpha*100)
	}
	// one that helps as much as H1 says is admitted at least 1-beta of the time
	helps := run(rule, 0.4, rule.Theta1)
	if rate := float64(helps) / sims; rate < 1-rule.Beta {
		t.Fatalf("an artifact that helps was admitted in only %.1f%% of tests (power should be %.0f%%)", rate*100, (1-rule.Beta)*100)
	}
	gated := DefaultRule()
	gated.MaxPairs, gated.BudgetUSD = 400, 0
	if withGate := run(gated, 0.4, 0.5); withGate > null {
		t.Fatalf("the regression gate admitted more (%d) than the test alone (%d)", withGate, null)
	}
	t.Logf("of %d tests: null admitted %d, helpful admitted %d", sims, null, helps)
}

func TestLifecycleAllowsOnlyItsTransitions(t *testing.T) {
	allowed := map[[2]string]bool{
		{Candidate, Admitted}: true, {Candidate, Rejected}: true, {Candidate, Retired}: true,
		{Admitted, Revalidating}: true, {Admitted, Retired}: true, {Admitted, Superseded}: true,
		{Revalidating, Admitted}: true, {Revalidating, Retired}: true,
		{Rejected, Candidate}: true, {Rejected, Retired}: true,
	}
	for _, from := range States() {
		for _, to := range States() {
			err := Move(from, to)
			if allowed[[2]string{from, to}] != (err == nil) {
				t.Errorf("%s -> %s: %v", from, to, err)
			}
		}
		if Served(from) != (from == Admitted) {
			t.Errorf("%s served: %v", from, Served(from))
		}
	}
	// no walk of any length leaves the states or serves what was retired
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 500; i++ {
		s := Candidate
		for step := 0; step < 30; step++ {
			to := States()[rng.Intn(len(States()))]
			if Move(s, to) == nil {
				if s == Retired || s == Superseded {
					t.Fatalf("left a final state: %s -> %s", s, to)
				}
				s = to
			}
		}
	}
	if Move("bogus", Admitted) == nil || Move(Admitted, "bogus") == nil {
		t.Error("an unknown state was accepted")
	}
	a, b := Env{ModelProvider: "p", Model: "m", Suite: "sha256:1"}, Env{ModelProvider: "p", Model: "m", Suite: "sha256:2"}
	if a.ID() == b.ID() || !a.SameModel(b) || a.SameModel(Env{ModelProvider: "p", Model: "m2"}) {
		t.Error("environments compare wrongly")
	}
}
