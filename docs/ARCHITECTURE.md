# Architecture

Kite is one Go binary (`cmd/kite`) with no cgo. It builds for Linux, Windows and macOS. Every component is a package under `internal/`. The public Go SDK is `pkg/client`.

```
            CLI (internal/cli)        HTTP API + dashboard (internal/server)
                    \                     /
                     \                   /
                  Agent orchestrator (internal/agent)
     ┌───────────┬──────────┬───────────┬───────────┬────────────┐
 intent       verified    scheduler   context     verifier    memory
 compiler     state       + parallel  engine      + repair    (internal/memory)
 (spec.go)    machine     subagents   (mask,      (verify.go)
              (fsm.go)    (scheduler  compact)
                           .go)
     └───────────┴──────────┴───────────┴───────────┴────────────┘
          │                    │                         │
   Model router          Tool runtime              Policy engine
 (internal/router)     (internal/tools,          (internal/policy)
   + cost engine         internal/mcp)          + sandbox executor
 (internal/cost)                                (internal/sandbox)
          │                    │                         │
  OpenAI-compatible     files, shell, git,       audit log, approvals,
  streaming client      fetch, MCP plugins       vault (internal/vault)
  (internal/llm)
                     Store: SQLite (internal/store)
```

## Life of a task

1. **Session.** `agent.New` creates a session row, opens the workspace and builds the tool registry. That means built-ins plus MCP plugin tools, filtered by permission. It also starts the redactor with every secret from the vault. `agent.Resume` reloads the messages instead.
2. **Classify.** `router.Classify` labels the task as chat, code, complex or research, and flags critical (production) work.
3. **Compile intent.** `compileSpec` asks a fast model for a JSON spec with:
   - goal and deliverables;
   - preconditions and postconditions;
   - constraints, risky actions and acceptance criteria;
   - independent parallel subtasks.

   Postconditions are written in a small check language: `command:`, `file_exists:`, `file_absent:`, `file_contains:path::text`, `file_not_contains:` and `manual:`. `sanitizeConditions` drops anything malformed. If the model fails, `heuristicSpec` produces a spec from the task and the project's verify commands. The spec is stored on the session and rendered as Prolog-style clauses (`Spec.Formal`).
4. **Schedule.** `SchedulePlan` picks a workflow:
   - **direct**: a question; no verification, unless the answer changed files, which are then verified.
   - **single**: one agent; verification on.
   - **parallel**: two or more independent subtasks. Read-only subagents run first, each with its own context and child session, at most four at once. Their findings seed the main agent.
5. **State machine.** The run is a finite-state machine: `compile → plan → execute ⇄ verify → repair → done | unverified | failed | cancelled`. The only edge into `done` leaves `verify`, and it is taken only when at least one check ran and none failed. A run that ends with nothing checked (a question, a project with no tests and no postconditions, verification switched off) ends `unverified`. `ValidateGraph` refuses a transition table with any other edge into `done`. The trajectory check at the end of the run decides the stored outcome: a `done` that broke an invariant is stored and reported as `failed`.
   - `Transitions` is the only source of legal moves.
   - `ValidateGraph` checks that every state is reachable, every path terminates and every cycle is bounded. The tests run it.
   - The bounds are `MaxSteps` and `MaxRepairs`. Every transition writes a checkpoint.
6. **Execute loop.** In each step:
   - The context engine masks old tool output deterministically, so the prompt prefix stays cache-stable. It compacts history at 70% of the smallest context window in play.
   - The router picks the model. It applies cache affinity, provider health, p95 latency and budget downgrade.
   - The model streams text and tool calls.
   - Tool calls run in parallel when all are read-only, otherwise in order.
7. **Every tool call** goes through `execOne`:
   - JSON-schema check, then `Action` (what the call does: kind, paths, command, URL, plugin).
   - `policy.Engine.Evaluate` returns allow, ask or deny.
   - **World-model foresight** predicts the outcome of risky actions. A confident high-risk, irreversible prediction turns `allow` into `ask`; it can never loosen a decision.
   - Approval goes through the terminal or the API. Then an audit record, execution, secret redaction and events.
8. **Verify.** When the model reports completion, `verify` runs:
   - every postcondition;
   - the project's verify commands (these also pass the policy gate);
   - an LLM review of the diff against the spec.

   On failure the report becomes the next user message, the FSM moves to `repair`, and the loop continues until `MaxRepairs`. A review that could not run is neither a pass nor a failure: the run ends `unverified`.
9. **Learn.** After the run, a reflection call turns failures and repairs into lessons. These go into procedural memory with links to the episode. Lessons that were in the prompt of a successful run are reinforced (+0.2); lessons from a failed run are weakened (−0.3). The next run's prompt contains the best-scoring lessons, preferences, relevant facts and recent runs.

## Packages

| Package | Responsibility |
|---|---|
| `config` | Per-user config dir, `config.yaml` defaults (providers, models, prices, tiers, policy, budget), project file `.kite/project.yaml` (untrusted: it cannot raise permissions), verify-command detection |
| `vault` | AES-256-GCM secret store. The master key is DPAPI-wrapped on Windows and 0600 on Unix. Also the output redactor and the provider-key lookup (env, then vault) |
| `llm` | OpenAI-compatible streaming client: tool-call assembly, usage normalisation (DeepSeek `prompt_cache_hit_tokens`, OpenAI `cached_tokens`), retryable errors |
| `router` | Task classifier, tiers, fallback chains, circuit breaker, latency tracking (p95 TTFT), cache affinity, budget downgrade |
| `cost` | Token pricing with cached-input rates and off-peak windows; per-task and daily budgets |
| `policy` | Shell tokenizer and the policy engine (see SECURITY.md) |
| `sandbox` | Workspace jail with symlink resolution, command executor (timeouts, output caps, process-group kill, env scrubbing, OS isolation: bubblewrap or Landlock, sandbox-exec, or a Windows job object with a low-integrity token) |
| `tools` | Built-in tools and the change tracker (diff and undo) |
| `mcp` | MCP stdio client, plugin manifests, catalog, plugin tools (`mcp__<plugin>__<tool>`) |
| `connect` | Service APIs as tools: provider definitions (YAML, built-in and user), connections with tokens in a space of the vault, OAuth sign-in and renewal, paging, retries, one tool per operation (`api__<connection>__<operation>`) |
| `store` | SQLite schema: sessions, messages, events, usage, audit, checkpoints, memories, memory links, API keys |
| `memory` | Episodic/semantic/procedural memory with scored retrieval and one-hop graph expansion |
| `diff` | Unified diffs (LCS) |
| `agent` | The orchestrator described above |
| `server` | REST + SSE API, API-key auth, rate limiter, remote approvals, embedded dashboard |
| `agents` | The agents that ship with Kite (`@reviewer`, `@security`, ...): named roles with their own instructions |
| `skills` | Reusable instructions the agent reads on demand, from the project and the user's directory |
| `hooks` | Webhooks: a signed delivery from a service starts a run with the hook's project, task and permission |
| `schedule` | Cron expressions and the times they name, for scheduled runs |
| `logic` | A small Datalog engine (stratified negation, built-ins) that checks a run's invariants over its trajectory |
| `proof` | Whether a learned lesson or a skill may be used: a sequential test on a task suite, canonical JSON (RFC 8785) and hashes |
| `harness` | Which layers that make an agent reliable are in place in a project (`kite harness`) |
| `auditexport` | The audit chain with a signed head, written to a file or sent to a directory, an https address or syslog |
| `otlp` | Traces of runs for an OpenTelemetry collector |
| `mcpserver` | Kite as an MCP server (`kite mcp`): MCP clients hand it tasks over stdio |
| `bots` | Telegram, Discord and Slack bots on one core: tasks, approvals and answers from a chat |
| `ws` | A small WebSocket client and server (RFC 6455) for the bots' event streams, through `HTTPS_PROXY` |
| `update` | Whether a newer release exists, and `kite update --install` with a signed `checksums.txt` |
| `version` | Build information, set with `-ldflags` |
| `ui`, `cli` | Terminal renderer, approvals, commands, REPL |

## Cost and speed design

- **Prefix caching.** Providers such as DeepSeek bill cached input at a fraction of the normal rate. Kite keeps the system prompt and history stable (masking is deterministic) and keeps the session on the same model. Every usage event reports the cache-hit rate; per-session and global rates appear in `kite cost` and the dashboard.
- **Cheap first.** Most steps run on Flash. Escalation happens only on complexity, failure or criticality, and the budget pulls the other way.
- **Parallel where safe.** Read-only tool calls and research subagents run concurrently. Writes stay ordered.
- **Inference-aware.** The router tracks failures (circuit breaker) and p95 time-to-first-token per provider. Slow or failing providers move to the back of the chain instead of stalling the run.
