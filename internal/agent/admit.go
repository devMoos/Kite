package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/version"
)

// AdmitRun is what an admission needs to know besides the suite and the
// artifact.
type AdmitRun struct {
	// Env is the environment the runs happen in. It names the remembered
	// baselines: the result of a task without any artifact is the same for
	// every artifact proven with the same model.
	Env proof.Env
	// Fresh runs every baseline again instead of using a remembered one.
	Fresh bool
}

// Admit decides whether a learned artifact (the text of a lesson or of a
// skill) earns its place. Every task of the suite is run as a pair: once
// as it is, once with the artifact in the prompt, the two at the same
// time. The pairs feed a sequential test in which a task has one vote (see
// proof.Test):
//
//   - a task that passed without the artifact and fails with it is run
//     again at once; failing again rejects the artifact, passing makes the
//     task unstable and takes its vote;
//   - enough different tasks that improve admit it;
//   - when every task was run and the improvements are too few, the test
//     ends undecided: running the same tasks again would add nothing.
//
// The suite is gone round again only to reach the rule's least number of
// pairs, and those runs are second measurements: a task that does not give
// the same result twice loses its vote.
//
// The runs are the runs of `kite eval`: each in its own copy of the
// workspace, graded by the suite's checks and not by the agent. The result
// of a task without any artifact is remembered (per task, model, mode and
// version of Kite) and used for the first pair of that task in a later
// admission, which is close to half of what an admission costs.
func Admit(ctx context.Context, deps Deps, suite *EvalSuite, opts EvalOptions, run AdmitRun, artifact string, rule proof.Rule, progress func(proof.Pair)) (*proof.Test, error) {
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

	// pair runs a task without the artifact and with it. remembered allows
	// a baseline from an earlier admission in place of the first of the two.
	pair := func(t EvalTask, remembered bool) error {
		key := baselineKey(t, opts, run.Env)
		var base, cand EvalResult
		cached := false
		if remembered && !run.Fresh && deps.Store != nil {
			if passed, ok, err := deps.Store.ProofBaseline(ctx, key); err == nil && ok {
				base, cached = EvalResult{Name: t.Name, Passed: passed}, true
			}
		}
		var wg sync.WaitGroup
		if !cached {
			wg.Add(1)
			go func() {
				defer wg.Done()
				base = runEvalTask(ctx, deps, suite.dir, t, opts)
			}()
		}
		cand = runEvalTask(ctx, deps, suite.dir, t, with)
		wg.Wait()
		for _, r := range []EvalResult{base, cand} {
			if neverRan(r) {
				return fmt.Errorf("task %s could not run: %s", t.Name, r.Error)
			}
		}
		if !cached && deps.Store != nil && ctx.Err() == nil {
			_ = deps.Store.PutProofBaseline(ctx, key, base.Passed, base.CostUSD)
		}
		test.Add(proof.Pair{Task: t.Name, Baseline: base.Passed, Candidate: cand.Passed, CostUSD: base.CostUSD + cand.CostUSD})
		if progress != nil {
			progress(test.Pairs[len(test.Pairs)-1])
		}
		return nil
	}

	// first round: every task once, and a second time at once when it got worse
	for _, t := range tasks {
		if test.Decision != proof.Continue {
			break
		}
		if err := ctx.Err(); err != nil {
			return test, err
		}
		if err := pair(t, true); err != nil {
			return test, err
		}
		if test.Suspect() == t.Name {
			if err := pair(t, false); err != nil {
				return test, err
			}
		}
	}
	// further rounds only while the evidence is there and the least number
	// of pairs is not: each is a second look at the tasks, never a new vote
	for i := 0; test.Decision == proof.Continue; i++ {
		if upper, _ := test.Bounds(); test.LLR < upper {
			test.End()
			break
		}
		if err := ctx.Err(); err != nil {
			return test, err
		}
		if err := pair(tasks[i%len(tasks)], false); err != nil {
			return test, err
		}
	}
	return test, nil
}

// baselineKey names the result of a task run without any artifact: the
// task as it is written, the options that shape a run, the model and the
// version of Kite. A change in any of them is another baseline.
func baselineKey(t EvalTask, opts EvalOptions, env proof.Env) string {
	task, _ := json.Marshal(t)
	return proof.Hash([]byte(strings.Join([]string{string(task), opts.Mode, opts.Pin, opts.Instructions,
		env.ModelProvider, env.Model, env.Project, version.Version}, "\x00")))
}

// neverRan reports a run that ended in an error without a model call that
// was paid for: no model is set up, or the workspace could not be made.
// Such a run says nothing about the artifact, and a test fed with them
// would only use up its pairs and end as undecided.
func neverRan(r EvalResult) bool { return r.Error != "" && r.CostUSD == 0 }
