package proof

import (
	"fmt"
	"math"
)

// Decisions of an admission.
const (
	Admit              = "admit"
	RejectRegression   = "reject_regression"
	RejectNoGain       = "reject_no_gain"
	RejectInconclusive = "reject_inconclusive"
	Continue           = ""
)

// Rule is how sure an admission must be.
type Rule struct {
	MinPairs       int     `yaml:"min_pairs" json:"min_pairs"`             // pairs run before an artifact can be admitted
	MaxPairs       int     `yaml:"max_pairs" json:"max_pairs"`             // pairs after which an undecided test ends
	Theta1         float64 `yaml:"theta1" json:"theta1"`                   // share of discordant pairs that are improvements if the artifact helps
	Alpha          float64 `yaml:"alpha" json:"alpha"`                     // chance of admitting an artifact that does nothing
	Beta           float64 `yaml:"beta" json:"beta"`                       // chance of turning away one that helps
	MaxRegressions int     `yaml:"max_regressions" json:"max_regressions"` // tasks that may get worse (0: none)
	BudgetUSD      float64 `yaml:"budget_usd" json:"budget_usd"`           // spend after which an undecided test ends (0: no limit)
}

// DefaultRule is the rule used when a configuration names none.
func DefaultRule() Rule {
	return Rule{MinPairs: 10, MaxPairs: 60, Theta1: 0.8, Alpha: 0.05, Beta: 0.20, MaxRegressions: 0, BudgetUSD: 5}
}

// Check reports what is wrong with a rule.
func (r Rule) Check() error {
	switch {
	case r.MinPairs < 1 || r.MaxPairs < r.MinPairs:
		return fmt.Errorf("proof: min_pairs must be at least 1 and max_pairs at least min_pairs")
	case !(r.Theta1 > 0.5 && r.Theta1 < 1):
		return fmt.Errorf("proof: theta1 must be between 0.5 and 1")
	case !(r.Alpha > 0 && r.Alpha < 0.5) || !(r.Beta > 0 && r.Beta < 0.5):
		return fmt.Errorf("proof: alpha and beta must be between 0 and 0.5")
	case r.MaxRegressions < 0 || r.BudgetUSD < 0:
		return fmt.Errorf("proof: max_regressions and budget_usd cannot be negative")
	}
	return nil
}

// Pair is one task run twice: without the artifact and with it.
type Pair struct {
	Task      string  `json:"task"`
	Baseline  bool    `json:"baseline_pass"`
	Candidate bool    `json:"candidate_pass"`
	CostUSD   float64 `json:"cost_usd"`
	// LLR is the log-likelihood ratio after this pair.
	LLR float64 `json:"llr"`
}

// Test is a sequential test of one artifact. Pairs are added as they are
// run; after each the test says whether it has decided.
//
// Only pairs whose two runs differ say anything about the artifact. Among
// those, the share that are improvements is 1/2 if the artifact does
// nothing (the hypothesis H0) and Theta1 if it helps (H1). The test is
// Wald's sequential probability ratio test between the two: it stops as
// soon as the evidence is strong enough either way, which is what keeps an
// admission from costing a fixed, large number of runs.
//
// The test assumes its observations are independent, and two pairs of the
// same task are not: an artifact that fixes one task fixes it every time it
// is run. So a task has one vote, however often it is run. Running it again
// is a second measurement of the same thing, and it is used as one: a task
// whose pairs do not agree with each other is unstable, which is noise of
// the model and not an effect of the artifact, and it loses its vote. A
// task votes only once its two runs agree: one that got better or worse
// the one time it was run is run again before it counts. Rerunning only
// the tasks that got worse would let noise in one direction through
// untested and noise in the other not, and an artifact that does nothing
// would be admitted far more often than alpha.
type Test struct {
	Rule         Rule    `json:"rule"`
	Pairs        []Pair  `json:"pairs"`
	LLR          float64 `json:"llr"`
	Improvements int     `json:"improvements"` // tasks that improved, each counted once
	// Regressions are the tasks that got worse every time, and at least twice.
	Regressions  []string `json:"regressions"`
	BaselinePass int      `json:"baseline_successes"`
	CandPass     int      `json:"candidate_successes"`
	CostUSD      float64  `json:"cost_usd"`
	Decision     string   `json:"decision"`
	// Human is set when a person decided instead of, or after, the test;
	// Note is what they gave as the reason.
	Human string `json:"human,omitempty"`
	Note  string `json:"note,omitempty"`
	// Tasks is how many different tasks were run.
	Tasks int `json:"tasks,omitempty"`
	// Worse are the tasks that got worse the one time they were run.
	Worse []string `json:"worse,omitempty"`
	// Better are the tasks that improved the one time they were run; like
	// Worse, they have no vote until they are run again.
	Better []string `json:"better,omitempty"`
	// Unstable are the tasks whose pairs did not agree with each other.
	Unstable []string `json:"unstable,omitempty"`
	// Ended says why a test that did not decide stopped: EndedPairs,
	// EndedBudget or EndedSuite.
	Ended string `json:"ended,omitempty"`
}

// What a person decided about an artifact.
const (
	HumanApproved = "approved"
	HumanRejected = "rejected"
)

// Why an undecided test stopped.
const (
	EndedPairs  = "pairs"  // the limit of pairs
	EndedBudget = "budget" // the budget
	EndedSuite  = "suite"  // every task was run and has given its vote
)

// NewTest starts a test under a rule.
func NewTest(r Rule) *Test { return &Test{Rule: r, Regressions: []string{}} }

// Bounds are the values of the log-likelihood ratio at which the test
// accepts H1 (upper) and H0 (lower).
func (t *Test) Bounds() (upper, lower float64) {
	return math.Log((1 - t.Rule.Beta) / t.Rule.Alpha), math.Log(t.Rule.Beta / (1 - t.Rule.Alpha))
}

// Needed is how many different tasks have to improve, with none getting
// worse, before the evidence admits an artifact.
func (t *Test) Needed() int {
	upper, _ := t.Bounds()
	return int(math.Ceil(upper/math.Log(t.Rule.Theta1/0.5) - 1e-9))
}

// tally works out the votes from the pairs: one per task.
func (t *Test) tally() {
	const theta0 = 0.5
	type seen struct {
		base, cand bool
		n          int
		unstable   bool
	}
	byTask := map[string]*seen{}
	var order []string
	for _, p := range t.Pairs {
		s := byTask[p.Task]
		if s == nil {
			byTask[p.Task] = &seen{base: p.Baseline, cand: p.Candidate, n: 1}
			order = append(order, p.Task)
			continue
		}
		s.n++
		if s.base != p.Baseline || s.cand != p.Candidate {
			s.unstable = true
		}
	}
	t.LLR, t.Improvements, t.Tasks = 0, 0, len(order)
	t.Regressions, t.Worse, t.Better, t.Unstable = []string{}, nil, nil, nil
	for _, name := range order {
		s := byTask[name]
		switch {
		case s.unstable:
			t.Unstable = append(t.Unstable, name)
		case s.cand && !s.base && s.n < 2:
			t.Better = append(t.Better, name)
		case s.cand && !s.base:
			t.Improvements++
			t.LLR += math.Log(t.Rule.Theta1 / theta0)
		case s.base && !s.cand && s.n < 2:
			t.Worse = append(t.Worse, name)
		case s.base && !s.cand:
			t.LLR += math.Log((1 - t.Rule.Theta1) / (1 - theta0))
			t.Regressions = append(t.Regressions, name)
		}
	}
}

// Suspect names a task whose one pair differed, better or worse, or "".
// The caller runs it again: the same result a second time gives it its
// vote, anything else makes it unstable.
func (t *Test) Suspect() string {
	switch {
	case t.Decision != Continue:
		return ""
	case len(t.Worse) > 0:
		return t.Worse[0]
	case len(t.Better) > 0:
		return t.Better[0]
	}
	return ""
}

// Add records a pair and returns the decision, or Continue when more pairs
// are needed. Once the test has decided, further pairs change nothing.
func (t *Test) Add(p Pair) string {
	if t.Decision != Continue {
		return t.Decision
	}
	if p.Baseline {
		t.BaselinePass++
	}
	if p.Candidate {
		t.CandPass++
	}
	t.CostUSD += p.CostUSD
	t.Pairs = append(t.Pairs, p)
	t.tally()
	t.Pairs[len(t.Pairs)-1].LLR = t.LLR
	upper, lower := t.Bounds()
	switch {
	// a task that worked and now does not is the one thing an artifact may
	// never do, whatever else it improves
	case len(t.Regressions) > t.Rule.MaxRegressions:
		t.Decision = RejectRegression
	case t.LLR <= lower:
		t.Decision = RejectNoGain
	case t.LLR >= upper && len(t.Pairs) >= t.Rule.MinPairs:
		t.Decision = Admit
	case len(t.Pairs) >= t.Rule.MaxPairs:
		t.Decision, t.Ended = RejectInconclusive, EndedPairs
	case t.Rule.BudgetUSD > 0 && t.CostUSD >= t.Rule.BudgetUSD:
		t.Decision, t.Ended = RejectInconclusive, EndedBudget
	}
	return t.Decision
}

// End closes a test that has not decided because there is nothing more to
// run that could change it: every task has given its vote.
func (t *Test) End() string {
	if t.Decision == Continue {
		t.Decision, t.Ended = RejectInconclusive, EndedSuite
	}
	return t.Decision
}

// Explain says in plain words how the test came to where it is, from what
// it holds and nothing else.
func (t *Test) Explain() string {
	if len(t.Pairs) == 0 && t.Human != "" {
		return "No test was run.\n" + t.human()
	}
	upper, lower := t.Bounds()
	tasks := t.Tasks
	if tasks == 0 { // a verdict stored before tasks were counted
		tasks = len(t.Pairs)
	}
	s := fmt.Sprintf("%d pairs over %d tasks: without the artifact %d passed, with it %d passed.\n", len(t.Pairs), tasks, t.BaselinePass, t.CandPass)
	s += fmt.Sprintf("A task has one vote: %d improved, %d got worse.\n", t.Improvements, len(t.Regressions)+len(t.Worse))
	if len(t.Unstable) > 0 {
		s += fmt.Sprintf("%d did not give the same result twice and were left out as noise of the model (%v).\n", len(t.Unstable), t.Unstable)
	}
	s += fmt.Sprintf("Log-likelihood ratio %.3f (admit at %.3f or more, no gain at %.3f or less).\n", t.LLR, upper, lower)
	switch t.Decision {
	case Admit:
		s += "Admitted: the improvements are more than chance would give, and no task got worse.\n"
	case RejectRegression:
		s += fmt.Sprintf("Rejected: it made a task fail that passed without it, twice in a row (%v).\n", t.Regressions)
	case RejectNoGain:
		s += "Rejected: the evidence says it does not help.\n"
	case RejectInconclusive:
		why := fmt.Sprintf("the limit of %d pairs was reached", t.Rule.MaxPairs)
		switch {
		case t.Ended == EndedSuite:
			why = fmt.Sprintf("every task was run and %d improved, where %d different tasks have to. A suite with more tasks the artifact is meant to help can decide it; or decide yourself with `kite proof approve`", t.Improvements, t.Needed())
		case t.Ended == EndedBudget || (t.Ended == "" && len(t.Pairs) < t.Rule.MaxPairs):
			why = fmt.Sprintf("the budget of $%.2f was spent", t.Rule.BudgetUSD)
		}
		s += "Rejected as undecided: " + why + " before the evidence was strong enough either way.\n"
	default:
		s += "Not decided yet.\n"
	}
	return s + t.human()
}

// human is the line about a person's decision, or "".
func (t *Test) human() string {
	s := ""
	switch t.Human {
	case HumanApproved:
		s = "A person admitted it."
	case HumanRejected:
		s = "A person rejected it."
	default:
		return ""
	}
	if t.Note != "" {
		s += " Note: " + t.Note
	}
	return s + "\n"
}

// Run drives a test over a suite: every task once, and a second time at
// once when its one pair is a suspect; then the suite is gone round again
// only while the evidence is there and the least number of pairs is not,
// each round a second look at the tasks and never a new vote. pair runs a
// task and adds its pair to the test; first says that a remembered
// baseline may stand in for the run without the artifact. stop is asked
// before each pair and ends the run with its error.
func (t *Test) Run(tasks []string, pair func(task string, first bool) error, stop func() error) error {
	for _, name := range tasks {
		if t.Decision != Continue {
			break
		}
		if err := stop(); err != nil {
			return err
		}
		if err := pair(name, true); err != nil {
			return err
		}
		if t.Suspect() == name {
			if err := pair(name, false); err != nil {
				return err
			}
		}
	}
	for i := 0; t.Decision == Continue; i++ {
		if upper, _ := t.Bounds(); t.LLR < upper || len(tasks) == 0 {
			t.End()
			break
		}
		if err := stop(); err != nil {
			return err
		}
		if err := pair(tasks[i%len(tasks)], false); err != nil {
			return err
		}
	}
	return nil
}
