# Invention disclosure

**Title:** System and Method for Intent-Compiled, Formally Verified, Self-Improving Agent Orchestration with Predictive Execution and Host-Side Policy Enforcement

**Embodiment:** Kite (this repository), version 0.1.0-dev.

> **Not legal advice.** This is a technical disclosure written to help a patent attorney, investors or reviewers understand what the system does and where each element is implemented. Whether any element is novel or patentable is a legal question. It needs a prior-art search and professional counsel. Many individual elements (policy gates, model routing, retrieval memory, test-based verification) exist in other agent systems. Any claim would most plausibly rest on the **specific combination and interaction** described in section 4. Before filing, keep in mind that publishing this repository may start statutory bar periods in some jurisdictions.

## 1. Short description

A computer system receives a task in natural language and does the following:
1. **Compiles** it into a structured specification with machine-checkable postconditions.
2. **Schedules** an execution workflow: one agent, parallel read-only researchers first, or parallel writers in isolated workspace copies whose results are merged through the policy gate.
3. **Executes** it under a finite-state controller whose transition graph is validated for reachability, termination and bounded cycles.
4. **Gates** every tool action with a host-side policy engine that the model cannot influence. A predictive world-model step can tighten, but never loosen, the gate's decision.
5. **Verifies** completion by executing the specification's postconditions and project checks. Throughout the run it also checks the agent's own trajectory against logical invariants, before each action and again at the end.
6. **Repairs** within a bounded loop when verification fails.
7. **Learns** procedural lessons whose retrieval weight is reinforced or decayed by the outcome of later runs.

Model calls are routed across interchangeable providers by task class, failure history, budget, provider health, latency and prompt-cache affinity.

## 2. Problem

Autonomous coding agents built on large language models:
- report success without having achieved it;
- take destructive or exfiltrating actions when manipulated or mistaken;
- re-learn the same lessons on every run;
- spend far more than needed by using frontier models for every step and by destroying provider prompt caches.

Existing harnesses mostly address one of these problems at a time. Usually that means sandboxing, or test running, or model routing.

## 3. Elements and where they are implemented

| # | Element | What it does | Code |
|---|---|---|---|
| E1 | **Intent compiler** | NL task → `Spec`: goal, deliverables, pre/postconditions, constraints, risky actions, acceptance criteria, invariants, parallel subtasks, parallel edits, criticality. Preconditions are checked before the first edit. Postconditions use an executable predicate language (`command:`, `file_exists:`, `file_contains:p::t`, …). Malformed predicates are removed. A deterministic fallback spec is used when the model fails. The spec is also rendered as Horn-clause-like text. | `internal/agent/spec.go`: `compileSpec`, `sanitizeConditions`, `heuristicSpec`, `Condition.Predicate/Formal`, `checkCondition` |
| E2 | **Verified state machine** | The run is an FSM (`compile→plan→execute⇄verify→repair→done/failed/cancelled`) defined by one transition table. `ValidateGraph` proves that all states are reachable, a terminal state is reachable from every state, and every cycle contains a counter-bounded edge. Each transition is checkpointed. | `internal/agent/fsm.go`, `fsm_test.go` |
| E3 | **Host-side policy gate** | Every tool call becomes a typed `Action` (kind, paths, command, URL, plugin), which a deterministic engine outside the model evaluates. The engine applies a workspace jail with symlink resolution, protected paths, and a tokenised shell analysis with order-independent deny rules and allow/ask/network prefixes. Constructs it cannot analyse are escalated. Grants can only turn *ask* into *allow*. Every decision is audited. | `internal/policy/policy.go`, `shell.go`; `internal/agent/exec.go` (`execOne`); `internal/store` (audit) |
| E4 | **Predictive execution (world model)** | Before a risky action, a model predicts the outcome, risk, confidence and reversibility. A confident high-risk irreversible prediction converts *allow* into *ask*. The prediction can only tighten the policy result, never loosen it. Its scope widens from risky to all actions after consecutive failures. Predicted and actual outcomes are logged. | `internal/agent/foresight.go`, `exec.go` |
| E5 | **Dynamic scheduler + parallel sub-agents** | Chooses direct, single, parallel (research) or parallel-edit workflows from the compiled spec. Research sub-agents run concurrently in isolated child sessions with a read-only copy of the policy engine. Writer sub-agents each work in an isolated copy of the workspace under an `only_write` invariant for their files, in dependency waves; a merge step applies their files to the real workspace one by one through the policy gate (E3) and the trajectory check (E11), and hands overlapping files to the lead agent as conflicts. | `internal/agent/scheduler.go`, `parallel.go` |
| E6 | **Execution-based verifier + bounded repair** | Completion requires the postconditions, the project verify commands (themselves gated by E3) and an LLM review of the diff against the spec to pass. The failure report becomes the next instruction, and the FSM enters `repair`, bounded by `MaxRepairs`. | `internal/agent/verify.go`, `agent.go` |
| E7 | **Outcome-weighted procedural memory** | Typed memories with links. Reflection after a struggling run produces lessons linked to the episode. Lessons present in a later run's prompt are reinforced (+0.2) when it succeeds and decayed (−0.3) when it fails. Retrieval combines relevance, recency, score, use and a one-hop graph expansion. | `internal/memory/memory.go`, `internal/store/memory.go`, `verify.go` (`learn`) |
| E11 | **Runtime trajectory verification** | Every event of a run is turned into a fact; system invariants and the spec's invariants are Datalog rules deriving `violation(Rule, Subject)`. The rules are evaluated before each side-effecting action with that action added hypothetically (a derived violation denies it, and no approval overrides it), in the verifier, at the end of the run, and offline from the stored event log (`kite check`). | `internal/logic`, `internal/agent/trajectory.go`, `exec.go` (`gate`) |
| E12 | **Eval loop** | Task suites run in fresh workspace copies and are graded by checks the agent never sees; reports pass rate, cost per solved task, time and false-done count, and compares with the previous run. | `internal/agent/eval.go`, `internal/cli/eval.go` |
| E8 | **Cache- and inference-aware routing** | Tiered fallback chains selected by task class, failure count, criticality and budget pressure. A per-provider circuit breaker and a p95 time-to-first-token demotion apply. **Cache affinity** keeps a session on the model holding its prompt prefix. Context masking is deterministic, which keeps that prefix byte-stable. Cache hits are accounted per call. Identical in-flight requests are merged into one. Runs can be deferred to an off-peak price window. Prompt size is predicted (and calibrated per model) before each call; the provider connection is prefetched. | `internal/router/router.go`, `internal/agent/model.go`, `merge.go`, `context.go`, `internal/cost` |
| E9 | **Model-agnostic execution layer** | One OpenAI-compatible streaming client for DeepSeek, Qwen, GLM, Kimi, OpenRouter, Ollama and vLLM. It normalises usage and cache fields across providers. MCP plugins with manifest-declared permissions are exposed through the same gate. | `internal/llm`, `internal/mcp` |
| E10 | **Local secret custody** | Per-user AES-GCM vault (DPAPI-wrapped key on Windows). Secrets are scrubbed from child environments and redacted from all model-visible and persisted output. | `internal/vault`, `internal/sandbox/exec.go` |

## 4. The combination

The elements interact as follows. This interaction is the most plausible basis for claims.

1. **E1 → E6.** The compiler's output is *executable*. The same postconditions that describe the intent decide whether the FSM (E2) may enter `done`. The intent therefore controls termination, not just the prompt.
2. **E1 → E5.** The compiled parallel subtasks determine whether and how the scheduler fans out.
3. **E3 + E4.** A deterministic gate decides first. The probabilistic predictor may only move the decision toward human review. This ordering keeps the safety property ("the model cannot widen its own permissions") true even when the predictor is wrong.
4. **E6 → E7 → next run.** Verification outcomes are the training signal for memory weights. Memory that preceded success is promoted and memory that preceded failure is demoted, with no model fine-tuning.
5. **E8 + context engine.** Routing and context management are designed together. Deterministic masking keeps the prompt prefix stable, and cache affinity keeps the session where that prefix is cached. Together they lower cost without lowering the model tier.
6. **E5 + E3 + E11.** Parallel researchers get a read-only copy of the policy engine. Parallel writers never touch the real workspace: their work reaches it only through the merge step, file by file, under the same gate and invariants as any other write. Concurrency therefore does not multiply write risk.
7. **E1 → E11.** Constraints stated in the task ("do not touch the tests") are compiled into rules that are enforced before each action, not only described in the prompt.
8. **E11 → audit.** Because the facts come from the event log, a finished run can be re-verified later by someone who does not trust the process that produced it.

## 5. Example flow

The user's task is "Create hello.txt containing a greeting and verify it".
1. E1 emits `postcondition file_contains:hello.txt::Hello Kite`.
2. E2 enters `plan`, then `execute`.
3. The model tries to write `../escape.txt`. E3 denies the write (outside the workspace) and audits the denial.
4. The model claims to be done. E6 runs the postcondition, which fails, and E2 enters `repair`.
5. The model writes `hello.txt`. E6 passes and E2 reaches `done`.
6. E7 reflects and stores the lesson "Write the file before claiming completion".
7. On the next run in the same workspace, the lesson appears in the prompt.

The whole flow is the end-to-end test `TestEndToEndRepairLoop` in `internal/agent/agent_test.go`. The same test checks the audit record, the checkpoints and cache-hit accounting.

## 6. Honest gaps (relevant to claim scope)

- **"Formally verified"** applies to the controller graph (E2) and to the agent's trajectory against its rules (E11), not to generated code, which is checked by execution. The rule language is Datalog with stratified negation, not full Prolog. See `docs/AGENT-OS.md` §6.
- **World-model accuracy is not measured yet.** Outcomes are logged, but there is no calibration loop.
- **Parallel writers merge by whole file.** Two writers changing the same file is a conflict for the lead agent; there is no line-level three-way merge.
- **Tested against a scripted model.** The end-to-end tests and the eval example use a fake OpenAI-compatible provider. Pass rates with real models have not been measured yet.
- **Speculative decoding is not part of the invention.** It belongs to inference servers such as vLLM.
- **Isolation.** OS-level isolation is optional and Linux-only (bubblewrap). Elsewhere E3 is the only boundary.

## 7. Possible claim directions (for counsel to evaluate)

1. A method in which a natural-language task is compiled into executable postconditions, and a finite-state controller may enter its terminal success state only after those postconditions are executed and pass. A failure report re-enters a counter-bounded repair state.
2. A method in which a deterministic, host-side policy evaluation of a structured action is followed by a model-based outcome prediction. The prediction can only escalate the decision toward human approval.
3. A method in which retrieval weights of procedural memories are updated according to the verified outcome of runs in which those memories were presented.
4. A method in which model routing for a multi-turn agent session prefers the model holding the session's cached prompt prefix, subject to health, latency and budget constraints. The context is transformed deterministically so the prefix stays stable.
5. A method in which each agent event is recorded as a logical fact, invariants are rules over those facts, and a proposed action is executed only if adding it hypothetically derives no violation; the same rules re-verify the stored run offline.
6. A method in which parallel writer agents work in isolated workspace copies restricted to declared file sets, and their results enter the shared workspace only through a per-file merge evaluated by the same policy gate and invariants.
7. A system combining 1–6.

## 8. One-liner

> Kite compiles intent into checkable specifications, executes it under a validated state machine and a host-side policy gate, predicts risky actions before taking them, verifies results by execution, and learns which lessons actually help.

## Addendum: blind secret use

**Problem.** An agent that calls an API needs the credential, but a model that has seen a credential can repeat it anywhere: in a file, a commit, a request to another host, or its answer.

**Mechanism.** The model refers to a secret by name with a placeholder in tool arguments. The runtime resolves it after the policy gate, immediately before execution, and only for a (secret, target) pair a person approved in this run. The resolved arguments never enter the conversation, the event log or the audit log; the stored tool call keeps the placeholder. Shell commands receive the value through the process environment. Tool output passes a redactor that knows the value and its common encodings. A leak guard refuses any side-effecting call whose arguments contain a vault value in the clear.

**Where.** `internal/agent/secrets.go` (`prepareSecrets`, `leakCheck`), `internal/agent/exec.go` (`execOne`), `internal/vault` (`Redactor`, `lock.go`), `internal/store/extras.go` (`secret_uses`), `internal/server/extras.go` (loopback-only routes). Test: `TestBlindSecretUseLeakGuardAndAskUser`.
