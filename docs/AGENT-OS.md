# Kite as an "Agent OS": what is built, and what is not

The upgrade document describes Kite as an *Agent OS*: a compiler, runtime and verifier for agents. This page takes each idea in turn and says how far it is implemented, with the code that implements it. "Implemented" means it ships and has tests. "Partial" means a working, simpler version exists. "Not implemented" says why.

| # | Idea | Status | Where |
|---|---|---|---|
| 1 | Intent compiler: NL → formal spec | **Implemented** | `internal/agent/spec.go` |
| 2 | Verified state machine | **Implemented** | `internal/agent/fsm.go` |
| 3 | World-model planning (predict before acting) | **Implemented** (risky actions) | `internal/agent/foresight.go`, `exec.go` |
| 4 | Persistent memory + self-improvement | **Implemented** | `internal/memory`, `internal/store/memory.go`, `verify.go` (`learn`) |
| 5 | Dynamic scheduler | **Implemented** (3 workflows) | `internal/agent/scheduler.go` |
| 6 | Formal verification (RefineAct / Prolog KB) | **Partial**: checkable postconditions, no theorem prover | `spec.go`, `verify.go` |
| 7 | Context engine (compaction, masking, prefix caching) | **Implemented** | `internal/agent/context.go` |
| 8 | Cache-aware router | **Implemented** | `internal/router` |
| 9 | Parallel subagents | **Implemented** (read-only research) | `scheduler.go`, `exec.go` |
| 10 | Speculative decoding | **Delegated** to the inference server | — |
| 11 | Verifier + eval loop | **Implemented** (verify/repair); no offline eval suite yet | `verify.go` |
| 12 | Inference-aware orchestrator | **Implemented** | `router.Health`, `model.go` |
| 13 | Local-first | **Implemented** | `--mode local`, Ollama/vLLM providers |

## Details

**1. Intent compiler.** A fast model turns the task into a JSON `Spec`:
- goal, deliverables, preconditions, postconditions, constraints, risky actions, acceptance criteria, parallel subtasks, and a critical flag.

Postconditions use a small, machine-checkable language: `command:`, `file_exists:`, `file_absent:`, `file_contains:`, `file_not_contains:` and `manual:`. The verifier executes them. Malformed conditions are dropped. If the model fails, a heuristic spec is built from the task and the project's verify commands. `Spec.Formal()` renders the spec as Prolog-style clauses so a person can read it.

**2. Verified state machine.** States are `compile, plan, execute, verify, repair, done, failed, cancelled`.
- Legal transitions are a single table.
- `ValidateGraph` checks that every state is reachable from `compile`, that a terminal state is reachable from every state, and that every cycle passes through a bounded edge (step and repair counters). The tests run it.
- Every transition writes a checkpoint to SQLite.

This is *structural* verification of the controller. It does not prove the model's actions correct. That is why the pitch phrase "correct by construction" is **not** used in the docs: the controller is verified, the code the model writes is checked by tests and postconditions.

**3. World model.** Before a risky action, a cheap model predicts the outcome, the risk, its confidence and whether the action is reversible. Risky means exec, write, network or plugin, depending on `--foresight off|risky|all`. The prediction is shown to the user in approvals.
- A confident (≥ 0.6) prediction of a high-risk, irreversible outcome turns *allow* into *ask*.
- Predictions never loosen a policy decision.
- After two consecutive failures, foresight widens from risky actions to all actions.
- Predicted and actual outcomes are logged (`foresight_check`), so prediction quality can be measured later.

**4. Memory.** Memory has kinds episode, fact, decision, bug, preference, skill and lesson, stored per workspace with links between entries.
- Retrieval scores relevance, recency, score and use count, and expands one hop through links.
- After a run with failures or repairs, a reflection step writes lessons and links them to the episode.
- Lessons that were in the prompt of a successful run gain +0.2; in a failed run they lose 0.3.
- `kite feedback` adds a lesson by hand with a high score.
- Project notes (`KITE.md`, `AGENTS.md`, `.kite/memory.md`) are read into the prompt.

**5. Scheduler.** Picks `direct` for questions (no verification), `single` (one agent with verification) or `parallel`. `parallel` is chosen when the compiled spec has two or more independent subtasks: read-only subagents investigate first, then one agent implements. Mode `cheap` never fans out.

**6. Formal verification: what is missing.** The upgrade document mentions a Prolog knowledge base and RefineAct-style proofs. Kite does **not** run a logic engine or prove properties of the generated code. A prover over arbitrary repositories would need a domain model that does not exist for general coding tasks. Instead, Kite makes acceptance **executable**: postconditions and project commands are run, and their results gate the `done` state. A Datalog/Prolog checker for postconditions would fit behind the same `Condition` interface and is a reasonable next step.

**7. Context engine.**
- Old tool outputs beyond the six most recent are masked with a stable placeholder. Because the masking is deterministic, the same history yields byte-identical prompts, which keeps the provider's prefix cache valid.
- At 70% of the smallest context window in play, history is summarised by the fast model and replaced, with the summary persisted.

**8. Cache-aware router.**
- Every usage record stores cached tokens. The cache-hit rate is reported per call, per session and globally.
- The router keeps a session on the model that served its previous call (*cache affinity*) unless that model is unhealthy, slow or not in the chosen tier.
- Off-peak price windows are supported in the price table.

What is not done: batching deferred work into off-peak windows.

**9. Parallel subagents.** Up to four read-only subagents run at once. Each has its own child session and context, a read-only copy of the policy engine, no approvals and a 15-step cap. Read-only tool calls inside one step also run concurrently. Parallel *writers* are not implemented: concurrent edits to one workspace need merge semantics that are out of scope for the MVP.

**10. Speculative decoding.** This is a property of the inference engine. A draft model proposes tokens and the target model verifies them inside the server's forward pass. An API client like Kite cannot do it over an HTTP API. Kite's `local` tier points at vLLM, which supports speculative decoding through its own server flags, so users who run vLLM get it there. Kite does not claim it as its own feature.

**11. Verifier and eval loop.** Verification has three layers:
- postconditions;
- project commands through the policy gate;
- an LLM review of the diff against the spec.

Failures feed a bounded repair loop. An offline eval harness (task suites, pass@k, cost per solved task) is not built yet. The event log and usage tables hold the data it would need.

**12. Inference-aware orchestration.**
- Per-provider circuit breaker: three consecutive failures open it for a minute.
- Retries with backoff for retryable errors, and fallback down the tier's chain.
- p95 time-to-first-token per provider (last 50 samples). Providers over the limit (`agent.slow_ttft_ms`, default 20 s) move behind faster ones.
- p95 latency is also reported in `kite cost` and the dashboard.

**13. Local-first.** Keys, sessions, memory and cost history are stored per user on the machine. `--mode local` restricts routing to Ollama and vLLM, so no request leaves the machine.

## Claims we avoid

- **"Correct by construction."** Only the controller graph is verified. Generated code is verified by execution, which can miss things.
- **"Formally verified agent."** See item 6.
- **Fixed prices or speedups.** Prices come from your config. Speed depends on providers and hardware.
