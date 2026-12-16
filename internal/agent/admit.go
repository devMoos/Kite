package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/devmoos/kite/internal/proof"
)

// Admit decides whether a learned artifact (the text of a lesson or of a
// skill) earns its place. Every task of the suite is run as a pair: once
// as it is, once with the artifact in the prompt. The pairs feed a
// sequential test that stops as soon as it knows: a task that passed
// without the artifact and fails with it rejects it at once, enough
// improvements admit it, and the limits of the rule end a test that stays
// undecided. The suite is gone round again while the test needs more pairs.
//
// The runs are the runs of `kite eval`: each in its own copy of the
// workspace, graded by the suite's checks and not by the agent.
func Admit(ctx context.Context, deps Deps, suite *EvalSuite, opts EvalOptions, artifact string, rule proof.Rule, progress func(proof.Pair)) (*proof.Test, error) {
	if strings.TrimSpace(artifact) == "" {
		return nil, errors.New("the artifact is empty")
	}
	if err := rule.Check(); err != nil {
		return nil, err
	}
	var tasks []EvalTask
	for _, t := range suite.Tasks {
		if opts.Only == "" || strings.Contains(t.Name, opts.Only) {
			tasks = append(tasks, t)
		}
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("no task matches %q", opts.Only)
	}
	with := opts
	with.Instructions = strings.TrimSpace(opts.Instructions + "\n\nLearned from earlier runs:\n" + artifact)
	test := proof.NewTest(rule)
	for i := 0; test.Decision == proof.Continue; i++ {
		if err := ctx.Err(); err != nil {
			return test, err
		}
		t := tasks[i%len(tasks)]
		base := runEvalTask(ctx, deps, suite.dir, t, opts)
		if neverRan(base) {
			return test, fmt.Errorf("task %s could not run: %s", t.Name, base.Error)
		}
		cand := runEvalTask(ctx, deps, suite.dir, t, with)
		if neverRan(cand) {
			return test, fmt.Errorf("task %s could not run: %s", t.Name, cand.Error)
		}
		test.Add(proof.Pair{Task: t.Name, Baseline: base.Passed, Candidate: cand.Passed, CostUSD: base.CostUSD + cand.CostUSD})
		if progress != nil {
			progress(test.Pairs[len(test.Pairs)-1])
		}
	}
	return test, nil
}

// neverRan reports a run that ended in an error without a model call that
// was paid for: no model is set up, or the workspace could not be made.
// Such a run says nothing about the artifact, and a test fed with them
// would only use up its pairs and end as undecided.
func neverRan(r EvalResult) bool { return r.Error != "" && r.CostUSD == 0 }
