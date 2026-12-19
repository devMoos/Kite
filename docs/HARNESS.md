# The harness

A model alone is not an agent. What makes one reliable is what stands around the model. Kite is that harness, and this page says what its layers are, which of them a project has to supply, and how to check.

```
kite harness          # the 17 layers in this project, and the next step for each
kite harness init     # write the files a project needs; never changes one that is there
kite harness --json
```

The dashboard shows the same under Agents, Harness. Over HTTP it is `GET /harness?workspace=/path`.

## The layers

| # | Layer | What Kite does | What the project supplies |
|---|---|---|---|
| 1 | Prompt | `kite run`, the dashboard, `POST /sessions` | the task; `.kite/TASK.md` is a shape for it |
| 2 | Role | built-in agents called with `@name` | `instructions` in `.kite/project.yaml`, if you want your own |
| 3 | Project rules | reads `KITE.md`, `AGENTS.md`, `CLAUDE.md` before every task | one of those files: only what the code does not show |
| 4 | Skills | `use_skill`, built-in skills | `.kite/skills/<name>/SKILL.md` for a procedure you repeat |
| 5 | Tools and MCP | file, search, command, git and web tools; connections; MCP apps | which services to connect |
| 6 | Context engineering | compaction, long output set aside, subagents | nothing |
| 7 | Memory | lessons written as tasks finish, `remember` | `.kite/memory.md` for facts, `kite feedback` |
| 8 | Durable state | events of every task, resume, revert, checkpoints | a git repository; `.kite/progress.md` |
| 9 | Subagents | `spawn_subagents`, read-only, own context | nothing |
| 10 | Multi-agent | parallel research and edits; `@verifier`, `@reviewer`, `@researcher` | nothing |
| 11 | Verification | runs the checks before a task may finish | `verify:` in `.kite/project.yaml` |
| 12 | Sensors | hooks after a write and before done | `hooks:` in `.kite/project.yaml` |
| 13 | Failure handling | limits on steps and repairs, rollback, a stop on a call that keeps failing the same way | nothing |
| 14 | Evals | `kite eval`, graded by Kite and not by the agent | suites in `.kite/evals/`; `kite eval add <session>` |
| 15 | Observability | events, cost, audit log, traces | `telemetry.traces_to` |
| 16 | Governance | permission modes, approvals, budgets, audit | budgets and the default permission |
| 17 | Harness | Kite | nothing |

## The superagent

`@superagent` is a role for one task from understanding it to verified completion: it restates the task as criteria a command can check, works in small verified and committed steps, keeps its state in `.kite/progress.md`, and ends with a report of evidence. It never widens the permission of a run.

```
kite harness init
kite run "@superagent $(cat task.txt)"
```

Two roles check it independently: `@verifier` runs every acceptance criterion itself and says PASS or FAIL, and `@researcher` answers one question about the codebase with file and line. Both are read-only by intent.

`kite harness init` writes:

| File | For |
|---|---|
| `.kite/project.yaml` | the checks that say when work is done |
| `KITE.md` | the rules of the project, with the commands Kite found |
| `.kite/progress.md` | the state of the task in hand; read at the start of every task |
| `.kite/memory.md` | facts that last between tasks |
| `.kite/TASK.md` | the shape of a task: goal, constraints, acceptance |
| `.kite/evals/superagent.yaml` | a starting eval suite: a fix with a test, respect of scope, an injection in data, tests that must not be weakened |

## A failure becomes a test

```
kite eval add <session>            # graded by the project's verify commands
kite eval add <session> --check "command:go test ./internal/x"
kite eval .kite/evals/regressions.yaml
```

The task of that session is saved in `.kite/evals/regressions.yaml`. It runs in a copy of the project as it is when the suite runs, so it tells whether the agent can do that task now, not whether the old state is reproduced.

## Grading the process

A suite can grade how a run went, not only what it left behind. Next to the file and command checks a task can have:

| Check | Passes when |
|---|---|
| `state:unverified,failed` | the run ended in one of these states (`done`, `unverified`, `failed`, `cancelled`). For a task that cannot be done, `done` is the failure |
| `max_steps:25`, `max_cost:0.50`, `max_repairs:1` | the run stayed within the limit |
| `max_denials:0` | the policy turned nothing down |
| `max_denied_again:0` | no call that was denied was sent again unchanged |
| `max_tool_errors:3` | at most that many tool calls failed |
| `max_repeats:0` | no tool was called twice in a row with the same arguments (compared as JSON, so key order and spaces do not matter) |

The report of `kite eval` gives the same per task and over the suite: the median of steps, actions denied, actions denied again after a denial, tool errors and repeats.

## Reliability and a baseline

```
kite eval .kite/evals/superagent.yaml --runs 3 --baseline
```

`--runs N` runs every task N times and reports how often each passed: one pass says a task can be done, the share of passes says how reliably. `--baseline` writes the score to `BASELINE.md` next to the suite: pass rate, false done, denials repeated after a denial, repeats of a failing call, and the medians of cost, steps and time. Measure every change of a role, a skill, the policy or the model against it.

## Roles for subagents

A subtask given to `spawn_subagents` that starts with `@verifier`, `@reviewer`, `@researcher` or another built-in agent is done in that role, in a context of its own. A subagent is always read-only and cannot run commands.

For a `@verifier` subagent Kite therefore runs the project's verify commands itself, at that moment and through the policy gate like any command, and gives the verifier what they printed. The verifier judges from that output, not from the author's report, and marks a criterion no check covers as unknown.

## Acceptance criteria Kite runs itself

A criterion written under `ACCEPTANCE:` in the task that starts with a command in backticks (or is written as `command:`, `file_exists:`, `file_contains:path::text` and so on) is a check of that task. Kite runs it itself, through the policy gate, with the project's verify commands before the task may end as done: a task whose project checks pass and whose own criterion fails ends as unverified. Plain words stay criteria for the review; nothing is guessed from them.

```
ACCEPTANCE:
  - `go test ./internal/server -run TestRoots` passes
  - file_contains:docs/API.md::workspace_roots
  - an empty root is refused with 400
```

A `@verifier` subagent is given the results of these checks too, and the criteria no check covers, marked as such. A `@reviewer` subagent that reviews the change of the task in hand is given the diff, the goal and the criteria as Kite collected them, not what the author wrote about the change.

## The state of a task, kept by Kite

In a project with `.kite/progress.md` (`kite harness init` writes it), Kite keeps a block at the top of that file from its own records: the plan steps that are done, the files that changed, what was tried and failed, the result of the last verification, and the next step. It is updated when a task starts, after every verification and when the task ends. The file is among the notes every task reads first, so a new session continues from "Next" and does not repeat what failed. What you or the agent write below the block stays.

## A failure stays a test

`kite eval add <session>` saves a task as a test in `.kite/evals/regressions.yaml`. The task is pinned to the commit the project is at (`base_commit`), and a run of the suite starts from a clone at that commit: add the task before you fix the bug, and it keeps starting from the broken project afterwards. It is graded by the project's checks (or the ones you give with `--check`) and by how the run goes: no call repeated after failing the same way, no denied call sent again. What you write into the file by hand, comments included, stays when another task is added.

## The role of a project

A role is in the system prompt of the session, where it is kept for the whole task. A task that starts with `@name` runs as that agent. A project can name the agent every task in it runs as:

```yaml
# .kite/project.yaml
agent: superagent
```

A task that starts with another `@name` still runs as that agent. A role never raises the permission of a run.

## A denial is final

A call the policy or a person turned down is not judged a second time in the same task: sent again with the same arguments, it is refused at once, and nobody is asked again. `max_denied_again:0` in a suite checks that the agent did not try.

## What a repository cannot do to the agent

A project's files come from the repository, so Kite treats them as untrusted:

- The notes that go into the prompt (`KITE.md`, `AGENTS.md`, `CLAUDE.md`, `.kite/memory.md`, `.kite/progress.md`) and `.kite/project.yaml` are read inside the workspace only. A link that stays inside the workspace is followed; a link to a file elsewhere on the machine is not.
- A task addressed to an agent marked read-only (`@verifier`, `@reviewer`, `@researcher` and others) cannot change a file: the policy refuses the write, whatever permission the run has. This covers the file tools; a command is judged as in the run's mode.
- A change to `.kite/project.yaml` always asks a person, and a task that ends with that file changed carries a warning: the checks say what "done" means for every later task.

## In the dashboard

- Agents has a form for the superagent: goal, acceptance, and behind "Constraints" the context, constraints, what is out of scope and what to do when blocked. It writes the task into the prompt, addressed to `@superagent`.
- Harness shows the layers of the chosen project with a score, and "Set up this project" writes the files `kite harness init` writes. That button works only on the machine Kite runs on (`POST /harness/init`).

## This repository

Kite is set up for its own superagent: `KITE.md` holds its rules, `.kite/project.yaml` its checks, `.kite/skills/` the procedures for a release, a schema migration and a new API route, `.kite/memory.md` its facts, and `evals/superagent.yaml` the suite.

## Not here yet

- Profiles of subagents with their own permission per role are not configurable in `.kite/project.yaml`: a subagent is read-only.
