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
type Test struct {
	Rule         Rule     `json:"rule"`
	Pairs        []Pair   `json:"pairs"`
	LLR          float64  `json:"llr"`
	Improvements int      `json:"improvements"`
	Regressions  []string `json:"regressions"`
	BaselinePass int      `json:"baseline_successes"`
	CandPass     int      `json:"candidate_successes"`
	CostUSD      float64  `json:"cost_usd"`
	Decision     string   `json:"decision"`
	// Human is set when a person decided instead of, or after, the test;
	// Note is what they gave as the reason.
	Human string `json:"human,omitempty"`
	Note  string `json:"note,omitempty"`
}

// What a person decided about an artifact.
const (
	HumanApproved = "approved"
	HumanRejected = "rejected"
)

// NewTest starts a test under a rule.
func NewTest(r Rule) *Test { return &Test{Rule: r, Regressions: []string{}} }

// Bounds are the values of the log-likelihood ratio at which the test
// accepts H1 (upper) and H0 (lower).
func (t *Test) Bounds() (upper, lower float64) {
	return math.Log((1 - t.Rule.Beta) / t.Rule.Alpha), math.Log(t.Rule.Beta / (1 - t.Rule.Alpha))
}

// Add records a pair and returns the decision, or Continue when more pairs
// are needed. Once the test has decided, further pairs change nothing.
func (t *Test) Add(p Pair) string {
	if t.Decision != Continue {
		return t.Decision
	}
	const theta0 = 0.5
	switch {
	case p.Candidate && !p.Baseline:
		t.Improvements++
		t.LLR += math.Log(t.Rule.Theta1 / theta0)
	case p.Baseline && !p.Candidate:
		t.Regressions = append(t.Regressions, p.Task)
		t.LLR += math.Log((1 - t.Rule.Theta1) / (1 - theta0))
	}
	if p.Baseline {
		t.BaselinePass++
	}
	if p.Candidate {
		t.CandPass++
	}
	t.CostUSD += p.CostUSD
	p.LLR = t.LLR
	t.Pairs = append(t.Pairs, p)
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
		t.Decision = RejectInconclusive
	case t.Rule.BudgetUSD > 0 && t.CostUSD >= t.Rule.BudgetUSD:
		t.Decision = RejectInconclusive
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
	discordant := t.Improvements + len(t.Regressions)
	s := fmt.Sprintf("%d pairs: without the artifact %d passed, with it %d passed.\n", len(t.Pairs), t.BaselinePass, t.CandPass)
	s += fmt.Sprintf("%d pairs differed: %d improvements, %d regressions.\n", discordant, t.Improvements, len(t.Regressions))
	s += fmt.Sprintf("Log-likelihood ratio %.3f (admit at %.3f or more, no gain at %.3f or less).\n", t.LLR, upper, lower)
	switch t.Decision {
	case Admit:
		s += "Admitted: the improvements are more than chance would give, and no task got worse.\n"
	case RejectRegression:
		s += fmt.Sprintf("Rejected: it made a task fail that passed without it (%v).\n", t.Regressions)
	case RejectNoGain:
		s += "Rejected: the evidence says it does not help.\n"
	case RejectInconclusive:
		why := fmt.Sprintf("the limit of %d pairs was reached", t.Rule.MaxPairs)
		if len(t.Pairs) < t.Rule.MaxPairs {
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
