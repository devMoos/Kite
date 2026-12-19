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
- a preference or skill the agent saves with the `remember` tool is a candidate too, and the tool does not take `kind: lesson` at all;
- lessons a run learned before you turned proof on are **not** used until one is admitted (`kite proof admit lesson:<id>` or `kite proof approve`): they are the agent's own conclusions as much as the new ones;
- a skill is used as before until it is put forward with `kite proof admit skill:<name>`; from then on it is offered to the agent only while it is admitted as it reads now.
- when the record of what is admitted cannot be read (a broken or locked database), a run gets no learned lesson and no skill that needs proof, and says so in a warning: proof fails closed. A lesson the run itself writes is recorded together with its proposal, or not at all.

## Prove something

You need a task suite, the same file `kite eval` runs (see [HARNESS.md](HARNESS.md)). A good suite for this holds tasks the lesson is meant to help with **and** tasks it must not disturb.

```
kite proof                                    # what was put forward, and its state
kite memory list                              # lessons, with their numbers
kite proof admit lesson:12 --suite evals/superagent.yaml
kite proof admit skill:release --suite evals/superagent.yaml
kite proof show lesson:12                     # the verdict, in plain words
```

`admit` runs every task as a pair: once as it is, once with the lesson (or the skill's whole `SKILL.md`) in the prompt, the two at the same time. A skill is judged by its whole file, description included: the description decides when the agent reaches for it, so changing it sets an admitted skill aside like changing its instructions does. `--model` may only name the model runs use (the first of the `standard` tier): every run checks what was admitted against that model, so a verdict under another one would be set aside at the next run, and `admit` refuses it before it costs anything. Each run is a run of `kite eval`: its own copy of the workspace, graded by the suite's checks and not by the agent. The pairs feed two gates:

1. **Nothing may get worse.** A task that passes without the artifact and fails with it is run again at once (so is one that got better: see below). If it fails again, the artifact is rejected, however much else improved (`max_regressions`, default 0). If it passes the second time, the failure was noise of the model: the task is marked unstable and left out.
2. **The improvement has to be more than chance.** Tasks where both runs agree say nothing. Among the tasks that differ, an artifact that does nothing improves half of them; one that helps improves most. A sequential test (Wald's SPRT) between those two stops as soon as the evidence is strong enough either way, so a clear case costs a few pairs and not a fixed large number.

**A task has one vote.** The test assumes its observations are independent, and two runs of the same task are not: an artifact that fixes one task fixes it every time. So however often a task is run, it counts once. Running it again is a second measurement, and a task that does not give the same result twice (with the artifact or without it) loses its vote and is listed as unstable in the verdict. Every task whose two runs differ is run again at once, whichever way it went, and votes only when the second pair agrees with the first. Rerunning only the tasks that got worse would let chance improvements vote untested while chance regressions were filtered out; a simulation of an artifact that does nothing on a model that passes each task half the time admitted it in 16–30% of tests that way, against the 5% the rule promises.

That has a consequence worth knowing before you spend money: with the defaults **six different tasks have to improve**, and none may get worse. A suite in which the artifact can help two tasks cannot admit it, whatever it does to those two. When every task was run and the improvements are too few, the test stops there and says how many were needed; it does not go round the suite again, because that could not change anything. For a lesson that is plainly right and too narrow for a suite to show, see [When a test cannot tell](#when-a-test-cannot-tell).

The suite is gone round a second time only when the evidence is there and `min_pairs` is not reached yet.

The result of each task without the artifact is remembered (per task, model, mode and version of Kite), and a later admission in the same project uses it for the first pair of that task instead of running it again. That is close to half the cost of proving a second lesson on the same suite. A remembered result stands in for at most three admissions and is then measured again, and a task whose pair differs is always run again in full, so a remembered result that was a fluke cannot vote. `--fresh` runs everything again.

It ends with one of:

| Decision | Meaning | State after |
| --- | --- | --- |
| `admit` | improvements beyond chance, no task got worse | admitted |
| `reject_regression` | it broke a task that worked, twice in a row | rejected |
| `reject_no_gain` | the evidence says it does not help | rejected |
| `reject_inconclusive` | every task was run and too few improved, or the limit of pairs or the budget was reached first | rejected |

A rejected artifact may be put forward again (a better suite, another model): run `admit` again. The command exits with status 1 when the artifact is not admitted, so it can gate a script.

With the defaults, six tasks that improve and none that gets worse admit an artifact, and it takes at least ten pairs.

## When the environment changes

A verdict holds in the environment it was reached in. Kite records four parts of it: the model, the project's checks (the hash of `.kite/project.yaml`), the apps (MCP servers) that are switched on, and the version of Kite. By default a change of the **model** or of the **project's checks** sets an admitted artifact aside; apps and the version change too often to pay for a revalidation each time, and are watched only when you say so:

```yaml
proof:
  watch: [model, project, apps, kite]
```

A verdict reached before a part was recorded is not judged by that part.

```
kite proof check            # the model of the standard tier
kite proof check --model strong
```

`check` sets aside (`revalidating`) every admitted artifact that was proven in an environment that differs now in a watched part, or whose text changed since, and retires one that no longer exists. What is set aside is not used until `kite proof admit` proves it again; if it fails then, it is retired.

With proof on you do not have to remember to run it: every run makes the same check for its workspace before it reads what was learned, against the first model of the `standard` tier and the project as it is, and says in a warning what it set aside. So a change of that model in the configuration, or of the project's checks, takes effect with the next run. A model pinned for one run (`--model`) does not count as a change.

`kite proof retire <ref>` takes an artifact out for good.

## When runs keep failing with it

An admission decides once, on a suite. After it, every run that was given an admitted lesson reports back: a run that fails adds to the lesson's failures in a row, a run that ends done and verified ends the row. At three in a row (`live_failures`) the lesson is set aside like after a change of model, and the run says so with the command that turns it into a task of your suite (`kite eval add <session>`), so the next admission is judged on the case that went wrong. A run that was cancelled or ended unverified counts neither way. `kite proof show` and the dashboard show the count.

One failed run says little, since runs fail for many reasons; that is why it takes a row. `live_failures: -1` switches the count off. Skills are not counted this way.

The score the memory keeps for a lesson is a separate thing: it orders the lessons in the prompt (the twelve best are given), and it falls with failed runs too, but it never changes a lesson's state.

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
  watch: [model, project]   # what sets an admitted artifact aside when it changes (also: apps, kite)
  live_failures: 3     # failed runs in a row, each given the lesson, that set it aside (-1: never)
```

## What it does not do

- It does not prove a lesson by itself: admission costs model runs, so a person (or a schedule) starts it. A run only checks what was admitted before.
- A verdict is as good as the suite. A suite with three easy tasks that all pass either way ends as `reject_inconclusive`: there is nothing to tell the artifact by. So does any suite with fewer than six tasks the artifact can improve.
- A task that is unstable is found only when it is run twice, which happens to every task whose pair differed and when the suite is gone round again. A task that fails by chance without the artifact and passes with it twice in a row still has a vote; the test allows for that, as noise of that kind is as likely in one direction as in the other.
- Of the environment it watches the model of the `standard` tier and the project's file of checks. It does not see a router that picks another tier for a task, a change of a built-in tool, or a change of the code the lesson is about; run `admit` again after a change that matters.
- The runs of an admission use no apps (as `kite eval` does not), so a verdict says nothing about how the artifact works together with them.
- The same lesson text reached in another workspace is a separate artifact there.
