# Kite as an "Agent OS": what is built, and what is not

The upgrade document describes Kite as an *Agent OS*: a compiler, runtime and verifier for agents. This page takes each idea in turn and says how far it is implemented, with the code that implements it. "Implemented" means it ships and has tests. "Partial" means a working, simpler version exists. "Not implemented" says why.

| # | Idea | Status | Where |
|---|---|---|---|
| 1 | Intent compiler: NL → formal spec | **Implemented** | `internal/agent/spec.go` |
| 2 | Verified state machine | **Implemented** | `internal/agent/fsm.go` |
| 3 | World-model planning (predict before acting) | **Implemented** (risky actions) | `internal/agent/foresight.go`, `exec.go` |
| 4 | Persistent memory + self-improvement | **Implemented** | `internal/memory`, `internal/store/memory.go`, `verify.go` (`learn`) |
| 5 | Dynamic scheduler | **Implemented** (4 workflows) | `internal/agent/scheduler.go` |
| 6 | Formal verification: structural, semantic, runtime trajectory | **Implemented** for the controller, the spec and the run's trajectory (a Datalog engine); generated code is checked by execution, not proven | `fsm.go`, `spec.go`, `internal/logic`, `trajectory.go` |
| 7 | Context engine (compaction, masking, prefix caching) | **Implemented** | `internal/agent/context.go` |
| 8 | Cache-aware router (prefix cache, request merging, off-peak) | **Implemented** | `internal/router`, `internal/agent/merge.go` |
| 9 | Parallel subagents (isolated contexts, merge step, critical path) | **Implemented**: read-only researchers and writers in isolated workspace copies | `scheduler.go`, `parallel.go` |
| 10 | Speculative decoding | **Delegated** to the inference server | — |
| 11 | Verifier + eval loop | **Implemented** | `verify.go`, `eval.go` (`kite eval`) |
| 12 | Inference-aware orchestrator (token prediction, prefetch, load balancing, p95) | **Implemented** | `router.Health`, `model.go` |
| 13 | Local-first | **Implemented** | `--mode local`, Ollama/vLLM providers |
| 14 | Checkable record of a run, resumable after a crash | **Implemented** | `receipt.go`, `agent.go` (`recover`) |

## Details

**1. Intent compiler.** A fast model turns the task into a JSON `Spec`:
- goal, deliverables, preconditions, postconditions, constraints, invariants, risky actions, acceptance criteria, parallel subtasks, parallel edits, and a critical flag.

If the model's answer is not a usable spec, it is asked once more with the mistake named; after a second failure a heuristic spec is built from the task and the project's verify commands, and a `warning` says so.

Preconditions are checked before any edit (`precheck` event). A failing one stops the run before the first edit: with a person present Kite asks "Stop" or "Continue anyway"; without one, a critical task stops and an ordinary task goes on with the agent told that the premise may be wrong. Invariants (`no_write:<glob>`, `only_write:<glob>`, `no_command:<command>`, a command name such as `rm` or `git push` matched as whole words, `no_network`, which also counts shell commands such as `curl` or `git push`) come from the compiler and from plain phrases in the task ("do not touch the tests"); they are enforced at run time, see item 6.

Postconditions use a small, machine-checkable language: `command:`, `file_exists:`, `file_absent:`, `file_contains:`, `file_not_contains:` and `manual:`. The verifier executes them. Malformed conditions are dropped. `Spec.Formal()` renders the spec as Prolog-style clauses so a person can read it.

**2. Verified state machine.** States are `compile, plan, execute, verify, repair, done, unverified, failed, cancelled`. `done` can only be entered from `verify`, after a verification that checked at least one thing and found no failure. A run that ends without any such check ends `unverified`: `kite run` exits with code 2 for it (0 for `done`, 1 for `failed`), and the dashboard shows "not verified".
- Legal transitions are a single table.
- `ValidateGraph` checks that every state is reachable from `compile`, that a terminal state is reachable from every state, and that every cycle passes through a bounded edge (step and repair counters). The tests run it.
- Every transition writes a checkpoint to SQLite.

This is *structural* verification of the controller. It does not prove the model's actions correct. That is why the pitch phrase "correct by construction" is **not** used in the docs: the controller is verified, the code the model writes is checked by tests and postconditions.

**3. World model.** Before a risky action, a cheap model predicts the outcome, the risk, its confidence and whether the action is reversible. Risky means exec, write, network or plugin, depending on `--foresight off|risky|all`. The prediction is shown to the user in approvals.
- A confident (≥ 0.6) prediction of a high-risk, irreversible outcome turns *allow* into *ask*.
- Predictions never loosen a policy decision.
- In a **critical** task (the compiler's flag, or words such as "production" or "hotfix" in the task) a command or plugin call with no usable prediction (the model failed, or answered without a risk level) is not run on its own: *allow* becomes *ask*, and without a person it is refused.
- After two consecutive failures, foresight widens from risky actions to all actions.
- Predicted and actual outcomes are logged (`foresight_check`), so prediction quality can be measured later.

**4. Memory.** Memory has kinds episode, fact, decision, bug, preference, skill and lesson, stored per workspace with links between entries.
- Retrieval scores relevance, recency, score and use count, and expands one hop through links.
- After a run with failures or repairs, a reflection step writes lessons and links them to the episode.
- Lessons that were in the prompt of a successful run gain +0.2; in a failed run they lose 0.3.
- `kite feedback` adds a lesson by hand with a high score.
- Project notes (`KITE.md`, `AGENTS.md`, `.kite/memory.md`) are read into the prompt.

**5. Scheduler.** Picks one of four workflows:
- `direct` for questions (no verification, unless the answer changed files: then they are verified);
- `single`: one agent with verification;
- `parallel`: the spec has two or more independent investigations, so read-only subagents research first and one agent implements;
- `parallel_edit`: the spec has two or more independent edits with separate file sets, so writer subagents implement them at once (item 9).

Mode `cheap` never fans out. `--off-peak` defers the whole run to the discounted price window of the model the router would use for the task.

**6. Formal verification.** Three layers, each a real check:
- **Structural**: `ValidateGraph` proves properties of the controller graph (item 2).
- **Semantic**: the spec is a set of executable predicates. Postconditions gate `done`; preconditions are checked before the first edit.
- **Runtime trajectory**: `internal/logic` is a small Datalog engine (Horn rules, stratified negation, safety checks, built-ins such as `glob` and `lt`). Every event of a run becomes a fact (`call`, `decision`, `executed`, `path`, `transition`, `verify_ok`, ...). Invariants are rules that derive `violation(Rule, Subject)`. Kite's own rules say, for example: no tool ran without a policy decision; nothing ran that the gate did not allow; no write left the workspace outside `full` mode; no protected path was written without approval; the controller took only legal transitions; the run did not finish `done` with edits after the last passing verification, or after a verification that never passed, or without any verification that checked something. The spec's invariants are added as rules.

File changes made by a command count as writes too: the tree is compared before and after every `run_shell`, `run_command`, verify command and hook, and what changed becomes `wrote` facts (`command_changes` event). So `no_write` and `only_write` hold for a `sed -i` as they do for `edit_file`, the changes appear in the diff, and Undo covers them. A command's change to a file an invariant forbids is put back (`command_reverted`), from the snapshot or, for large and binary files, from a copy set aside before the command; under bubblewrap and `sandbox-exec` such paths are read-only for the command in the first place.

The rules are evaluated in three places: **before every side-effecting action** (the action is added hypothetically; if a violation would follow, the action is denied with `by: invariant`, and no approval can override it), **in the verifier**, and **at the end of the run, before the outcome is stored**: a run that claims `done` and breaks a rule is recorded as `failed`. `kite check <session>` and `GET /sessions/{id}/trajectory` rebuild the facts from the stored event log and re-run the proof offline, so a third party can audit a run.

What this is not: a proof that the code the model wrote is correct. That is checked by executing tests and postconditions. The proof covers the *behaviour of the agent*: what it was allowed to do and did.

**7. Context engine.**
- Old tool outputs beyond the six most recent are masked with a stable placeholder. Because the masking is deterministic, the same history yields byte-identical prompts, which keeps the provider's prefix cache valid.
- At 70% of the smallest context window in play, history is summarised by the fast model and replaced, with the summary persisted.

**8. Cache-aware router.**
- Every usage record stores cached tokens. The cache-hit rate is reported per call, per session and globally.
- The router keeps a session on the model that served its previous call (*cache affinity*) unless that model is unhealthy, slow or not in the chosen tier.
- Off-peak price windows are supported in the price table. `kite run --off-peak` (API: `"off_peak": true`) waits for the window of the model the router would pick for the task before starting (`deferred` event). A model without a window does not wait for another model's.
- **Request merging**: identical requests in flight at the same time (same provider, model, messages, tools and parameters) are sent once; the other callers share the response, which is reported as `merged` usage and not billed again. This happens with parallel subagents and with repeated tasks in eval runs.

**9. Parallel subagents.** Two kinds, both with their own child session and context, no approval channel and a step cap:
- **Researchers** (up to four): a read-only copy of the policy engine and read-only tools.
- **Writers**: the compiler's `parallel_edits` give each edit a task, the file globs it owns and the edits it must wait for. Each writer works in **its own copy of the workspace** (VCS data and caches are skipped, dependency directories are linked) and carries an `only_write` invariant for its files, so the trajectory check refuses writes elsewhere. Edits run in dependency **waves**; the number of waves is the critical path. After each wave the **merge step** compares each copy with the snapshot it started from and applies the changed files to the real workspace one at a time **through the policy gate**: each merge is audited, checked against the run's invariants, tracked for diff and undo, and recorded in the trajectory. A file changed by two writers, or changed in the workspace meanwhile, is a **conflict**: it is not applied, and the lead agent gets both diffs to reconcile before verification. A file a writer changed outside the globs it was given (for example through a command) is **refused** at merge and reported to the lead agent.

Read-only tool calls inside one step also run concurrently.

**10. Speculative decoding.** This is a property of the inference engine. A draft model proposes tokens and the target model verifies them inside the server's forward pass. An API client like Kite cannot do it over an HTTP API. Kite's `local` tier points at vLLM, which supports speculative decoding through its own server flags, so users who run vLLM get it there. Kite does not claim it as its own feature.

**11. Verifier and eval loop.** Verification has three layers:
- postconditions;
- project commands through the policy gate;
- an LLM review of the diff against the spec.

Failures feed a bounded repair loop. A failed verification is never waved through: if the model answers "done" again without changing anything, the checks run again and the run ends `failed` when the repair budget is spent.

**Eval loop.** `kite eval suite.yaml` runs a suite of tasks. Each task gets a fresh copy of its starting workspace and is graded by the suite's own checks (file predicates and commands), which the agent never sees, so a pass does not depend on the agent's claim. The report gives pass rate, cost per solved task, time, and the number of "false done" runs (reported done and verified, failed by the grader). Reports are saved and compared with the previous run of the same suite. `evals/basic.yaml` is a small example.

**12. Inference-aware orchestration.**
- Per-provider circuit breaker: three consecutive failures open it for a minute. `kite serve` keeps one breaker and one latency record for all its runs, so a provider that failed in one session is avoided by the next; a `kite run` process has its own.
- Retries with backoff for retryable errors, and fallback down the tier's chain. A provider that refuses the connection is not retried; the call fails over at once.
- **Token prediction**: the prompt size is predicted before each call (a character estimate corrected per model by the ratio seen in real usage reports). A prompt predicted not to fit a model goes to the next candidate without a failed request.
- **Prefetch**: the connection to the provider the main loop will use is opened while the intent compiler and memory lookup run.
- p95 time-to-first-token per provider (last 50 samples). Providers over the limit (`agent.slow_ttft_ms`, default 20 s) move behind faster ones.
- p95 latency is also reported in `kite cost` and the dashboard.

**13. Local-first.** Keys, sessions, memory and cost history are stored per user on the machine. `--mode local` restricts routing to Ollama and vLLM, so no request leaves the machine.

**14. Record and recovery.** `kite receipt <session>` writes a summary of a run: a SHA-256 chain over every stored event plus the trajectory verdict, signed with Ed25519. The private key stays on the machine (`receipt.key` in the Kite directory, mode 0600); the public key travels in the receipt. `kite receipt --verify <file>` works anywhere: it checks that the receipt was not edited, and with `--pubkey <hex>` (from `kite receipt --public-key` on the issuing machine) that it was signed by the installation you expect. Where the run itself is stored it also reports a log that was changed or a run that continued. Without `--pubkey` a valid signature only says the receipt is intact, not whose it is.

Every state transition writes a checkpoint. When a process dies mid-run, `kite resume` (and a follow-up message in the dashboard) reads the last checkpoint: the plan is restored, tool calls left without a result are closed as "interrupted, may or may not have run", and the agent is told which state the run stopped in (`resumed` event). It does not replay the interrupted step.

## Claims we avoid

- **"Correct by construction."** Only the controller graph is verified. Generated code is verified by execution, which can miss things.
- **"Formally verified code."** The agent's behaviour is checked against rules (item 6); the code it writes is tested, not proven.
- **Fixed prices or speedups.** Prices come from your config. Speed depends on providers and hardware.
