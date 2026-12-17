# Proof: what the agent learns has to earn its place

Kite learns from its own runs: after a run that struggled it writes down up to three lessons, and later runs get them in their prompt. That is useful when the lesson is right, and harmful when it is not: a wrong lesson is repeated in every run after it, and nothing ever checks it. The same goes for a skill somebody wrote and nobody measured.

Proof puts a gate in front of that. A learned lesson or a skill is a **candidate** until it is shown, on a task suite, that it helps and breaks nothing. Only then is it **admitted**. When the model changes, what was admitted is set aside until it is proven again.

Proof is off unless you turn it on. Off, Kite behaves as before.

## Turn it on

```yaml
# ~/.kite/config.yaml
proof:
  enabled: true
```

From then on:

- a lesson a run teaches itself is recorded as a candidate and is **not** put into later prompts;
- a lesson you wrote yourself (`kite feedback`, `kite memory add lesson ...`) is used as before: proof is asked of what the agent concluded on its own, not of what a person told it;
- lessons learned before you turned proof on are used as before, until you put one forward;
- a skill is used as before until it is put forward with `kite proof admit skill:<name>`; from then on it is offered to the agent only while it is admitted as it reads now.

## Prove something

You need a task suite, the same file `kite eval` runs (see [HARNESS.md](HARNESS.md)). A good suite for this holds tasks the lesson is meant to help with **and** tasks it must not disturb.

```
kite proof                                    # what was put forward, and its state
kite memory list                              # lessons, with their numbers
kite proof admit lesson:12 --suite evals/superagent.yaml
kite proof admit skill:release --suite evals/superagent.yaml --model strong
kite proof show lesson:12                     # the verdict, in plain words
```

`admit` runs every task as a pair: once as it is, once with the lesson (or the skill's instructions) in the prompt. Each run is a run of `kite eval`: its own copy of the workspace, graded by the suite's checks and not by the agent. The pairs feed two gates:

1. **Nothing may get worse.** A task that passes without the artifact and fails with it rejects the artifact on that pair, however much else improved (`max_regressions`, default 0).
2. **The improvement has to be more than chance.** Pairs where both runs agree say nothing. Among the pairs that differ, an artifact that does nothing improves half of them; one that helps improves most. A sequential test (Wald's SPRT) between those two stops as soon as the evidence is strong enough either way, so a clear case costs a few pairs and not a fixed large number.

The suite is gone round again while the test needs more pairs. It ends with one of:

| Decision | Meaning | State after |
| --- | --- | --- |
| `admit` | improvements beyond chance, no task got worse | admitted |
| `reject_regression` | it broke a task that worked | rejected |
| `reject_no_gain` | the evidence says it does not help | rejected |
| `reject_inconclusive` | the limit of pairs or the budget was reached first | rejected |

A rejected artifact may be put forward again (a better suite, another model): run `admit` again. The command exits with status 1 when the artifact is not admitted, so it can gate a script.

With the defaults, six improvements and no regression admit an artifact, and it takes at least ten pairs.

## When the model changes

A verdict holds for the model it was reached with.

```
kite proof check            # the model of the standard tier
kite proof check --model strong
```

`check` sets aside (`revalidating`) every admitted artifact that was proven with another model or whose text changed since, and retires one that no longer exists. What is set aside is not used until `kite proof admit` proves it again; if it fails then, it is retired.

With proof on you do not have to remember to run it: every run makes the same check for its workspace before it reads what was learned, against the first model of the `standard` tier, and says in a warning what it set aside. So a change of that model in the configuration takes effect with the next run. A model pinned for one run (`--model`) does not count as a change.

`kite proof retire <ref>` takes an artifact out for good.

## When a test cannot tell

Some lessons are plainly right and no suite you have can show it; some are plainly wrong. A person can decide:

```
kite proof approve lesson:12 --note "the lockfile is pnpm's"
kite proof reject lesson:13 --note "true on one branch only"
```

`approve` admits the artifact as it reads now: a candidate, one that a test rejected, or one set aside for revalidation. `reject` turns a candidate away. The verdict keeps the test that was run before, if there was one, and records that a person decided, with the note; `kite proof show` says so.

What a person admitted is treated like a lesson a person wrote: it does not fall with a change of model. A change of its text still sets it aside.

## In the dashboard and over HTTP

**Settings > Learned** lists what was put forward in a project, its state, the verdict in plain words, and has the same three decisions as buttons. `GET /proofs?workspace=` and `POST /proofs/decide` are the routes behind it ([API.md](API.md)); a decision needs an admin key. Admission itself is started from the command line, because it costs model runs.

## The rule

```yaml
proof:
  enabled: true
  min_pairs: 10        # pairs before anything can be admitted
  max_pairs: 60        # an undecided test ends here
  theta1: 0.8          # share of differing pairs that improve, if the artifact helps
  alpha: 0.05          # chance of admitting an artifact that does nothing
  beta: 0.20           # chance of turning away one that helps
  max_regressions: 0   # tasks that may get worse
  budget_usd: 5        # an undecided test ends when this is spent
```

## What it does not do

- It does not prove a lesson by itself: admission costs model runs, so a person (or a schedule) starts it. A run only checks what was admitted before.
- A verdict is as good as the suite. A suite with three easy tasks that all pass either way ends as `reject_inconclusive`: there is nothing to tell the artifact by.
- The environment it watches is the model of the `standard` tier. A change of a tool or of the project is not noticed, and neither is a router that picks another tier for a task; run `admit` again after a change that matters.
- The same lesson text reached in another workspace is a separate artifact there.
