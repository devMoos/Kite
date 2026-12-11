# FIX.md: what to change before Kite can be adopted by a team or an enterprise

Source: a technical due-diligence review of commit `230e680` (v0.3.10, 2026-12-11).
Every item names its evidence as `path:line` at that commit. Line numbers drift; search for the quoted symbol if they no longer match.

Items are grouped and, inside each group, ordered by impact per day of work.
Estimates are reviewer estimates, not measurements.

Legend for each item: **Problem** · **Evidence** · **Fix** · **Done when** · **Effort** · **Risk** · **If skipped**.

---

## A. Adoption blockers

### A1. TLS, trusted proxies and server timeouts
- **Problem:** `kite serve` is plain HTTP with only `ReadHeaderTimeout`. Behind a reverse proxy every client has the proxy's address, so the failed-auth limiter (30/min per address) becomes one shared bucket, and one bad client locks everyone out.
- **Evidence:** `internal/cli/manage.go:925` (`http.Server{… ReadHeaderTimeout: 10s}`), `internal/server/access.go:99-104` (`clientIP` uses `RemoteAddr` only), `internal/server/server.go:128-133`.
- **Fix:** `server.tls_cert` / `server.tls_key`; `server.trusted_proxies` (CIDRs) and read `X-Forwarded-For` only from them; set `ReadTimeout`, `IdleTimeout` and a `WriteTimeout` that excludes SSE routes. Keep the "local only" checks keyed on the real peer, never on forwarded headers.
- **Done when:** a test behind a fake proxy counts failed sign-ins per forwarded client; a test with an untrusted peer ignores `X-Forwarded-For`; `kite serve --tls-*` serves HTTPS.
- **Effort:** 3–5 days · **Risk:** low.
- **If skipped:** shared lockout behind a proxy; anyone who can reach the port reads traffic in clear text.

### A2. Budgets per API key (and later per tenant)
- **Problem:** the per-task and daily limits come from one global config; usage is already attributed to a key but nothing enforces a limit per key. Concurrent runs each check their own snapshot.
- **Evidence:** `internal/agent/agent.go:693-698` (budget from `cfg.Budget`), `internal/store/store.go:97` (`usage.api_key_id`), `internal/agent/agent.go:797` (check only at the top of the loop).
- **Fix:** `budget_usd_daily` on `api_keys`; compute today's spend per key from `usage`; check it before every model call and after every `usage` row; refuse new sessions for a key over its limit (`402` or `429` with a reason).
- **Done when:** two concurrent sessions on one key cannot together exceed the key's daily limit by more than one model call; `GET /cost` reports per-key spend and limit.
- **Effort:** 5–8 days · **Risk:** medium (race between concurrent runs).
- **If skipped:** one integration or one runaway schedule spends the whole installation's budget.

### A3. Identity, roles and tenants
- **Problem:** one user per installation. The only role is the "limited" API key. Sessions started from the CLI have no owner and are visible to every key.
- **Evidence:** `README.md:185` ("One user per installation… no team mode yet"), `internal/server/server.go:170` (`ownsSession` by key), `docs/API.md` ("Who sees what"). A search for `tenant`, `OIDC`, `RBAC` in non-test code finds nothing.
- **Fix:** OIDC sign-in for the dashboard; API keys bound to a user; roles `admin`, `operator`, `viewer`; `tenant_id` on sessions, usage, audit, memories, guards, hooks, schedules and keys; every query filtered by tenant; CLI sessions owned by the local user.
- **Done when:** a key of tenant B gets `404` for every object of tenant A (test per route); a viewer cannot approve, create keys, hooks or schedules.
- **Effort:** 25–35 days · **Risk:** high (data migration, every route touched).
- **If skipped:** an instance cannot be shared between teams; no SSO means no enterprise sign-off.

### A4. Schema versioning and a path off SQLite
- **Problem:** migration is `CREATE TABLE IF NOT EXISTS` plus one `ADD COLUMN`; there is no schema version, no backup before migrating, no rollback. 13 releases shipped in 3 days.
- **Evidence:** `internal/store/store.go:152-163`, `CHANGELOG.md` (0.2.0 on 2026-12-09 to 0.3.10 on 2026-12-11).
- **Fix:** a `schema_migrations` table with numbered, tested migrations; copy `kite.db` before migrating; refuse to start on a schema newer than the binary; keep the store behind an interface so Postgres can follow for multi-user installs.
- **Done when:** upgrading from every tagged release's database passes in CI; downgrading the binary prints a clear refusal instead of corrupting data.
- **Effort:** 10–15 days (Postgres not included) · **Risk:** medium.
- **If skipped:** a bad release can corrupt history, audit and memory with no way back.

---

## B. Trust

### B1. Fix the security policy page
- **Problem:** `SECURITY.md` lists "latest release (0.2.x)" as supported; the latest is 0.3.10. No support or escalation path beyond "an answer within 7 days".
- **Evidence:** `SECURITY.md:7`.
- **Fix:** "latest minor release" instead of a number; add which versions get security fixes and for how long, and a contact for coordinated disclosure.
- **Effort:** 0.5–1 day · **Risk:** none.

### B2. Timeout for MCP tool calls
- **Problem:** only plugin start and handshake have timeouts; a `tools/call` that never answers blocks the run until the user cancels it.
- **Evidence:** `internal/mcp/plugins.go:466-489` (`pluginTool.Run` uses the run's context), `internal/mcp/client.go:99` and `plugins.go:224,269` (the only `WithTimeout` calls).
- **Fix:** `timeout` per manifest (default e.g. 120 s) wrapped around `CallTool`; on timeout send `notifications/cancelled` (already done on context end, `client.go:228`) and return an error to the model.
- **Done when:** a test with a fake server that never answers ends the call within the timeout and the run continues.
- **Effort:** 1–2 days · **Risk:** low.

### B3. Signed releases, SBOM and pinned plugins
- **Problem:** `kite update --install` checks a binary against `checksums.txt` from the same release: integrity, not authenticity. No signatures, SBOM or provenance in the workflows. The MCP catalog starts servers at whatever version is current; Docker base images are tags, not digests.
- **Evidence:** `internal/update/install.go:77-89`, `.github/workflows/release.yml` (no signing step), `internal/mcp/catalog.go:35` (`@playwright/mcp@latest`; other entries use `npx -y <package>` without a version), `Dockerfile:8,20`, `docs/SECURITY.md` ("not at a pinned one").
- **Fix:** sign `checksums.txt` and the image with cosign (keyless, GitHub OIDC); publish SLSA provenance and an SBOM; `kite update` verifies the signature with a key or identity built into the binary; pin every catalog entry to a version; pin Docker bases by digest; add `govulncheck` to CI.
- **Done when:** `kite update --install` refuses a release whose signature does not verify; every catalog entry names a version; CI fails on a known-vulnerable dependency.
- **Effort:** 4–7 days · **Risk:** low.
- **If skipped:** whoever can publish a release or an npm package runs code on every installation.

### B4. Run MCP plugins under OS isolation
- **Problem:** plugins run with the user's rights, outside the isolation commands get; they can read the vault's master key file and anything else the user can.
- **Evidence:** `internal/mcp/plugins.go:339` (only `ScrubEnv`), `internal/mcp/client.go:75-100` (`exec.Command`), `docs/SECURITY.md` ("It runs with your rights, outside the command isolation").
- **Fix:** start plugins through the same isolation plan as `run_shell` (`internal/sandbox/isolate.go`): workspace read-only unless the manifest asks for write, Kite's own directory and credential places hidden, network only when the manifest declares it and the policy allows it.
- **Done when:** a test plugin cannot read `master.key` or `~/.ssh`, and cannot open a socket without `permissions: [network]`, under bwrap, Landlock and sandbox-exec.
- **Effort:** 6–10 days · **Risk:** medium (some servers need writable caches; `npx` needs its cache).
- **If skipped:** one malicious or compromised MCP server owns the machine and every secret in the vault.

### B5. Tamper-evident audit log and export
- **Problem:** the audit is a normal SQLite table that is updated in place. Receipts are hash-chained and signed, but only per run and only on request.
- **Evidence:** `internal/store/store.go:101-112` (schema), `:635-650` (`INSERT`, then `UPDATE audit SET outcome`), `internal/agent/receipt.go:61-76`.
- **Fix:** append outcome as a second record instead of updating; chain each record with the hash of the previous one; daily signed head with the receipt key; export to syslog, a file or OTLP logs; `kite audit verify`.
- **Done when:** editing or deleting a row in `kite.db` makes `kite audit verify` fail and name the first broken record.
- **Effort:** 6–10 days · **Risk:** medium (existing databases need a starting anchor).
- **If skipped:** the audit log is not evidence for any compliance review.

### B6. Metrics and traces
- **Problem:** events go to SSE and SQLite only; no OpenTelemetry, no Prometheus endpoint, no correlation ID across logs.
- **Evidence:** a search for `otel`, `opentelemetry`, `OTLP`, `prometheus` in non-test code finds nothing; `docs/API.md` (Events).
- **Fix:** optional OTLP exporter: one trace per session, spans per model call and tool call, attributes `session_id`, `api_key_id`, model, cost; `/metrics` behind auth with runs, states, approvals waiting, spend, provider errors, p95 latency.
- **Effort:** 6–10 days · **Risk:** low.
- **If skipped:** an operator cannot see why runs fail or cost spikes without opening the database.

### B7. Master key protection on Linux and macOS
- **Problem:** without a passphrase the master key is a 0600 file; any process of the same user (including plugins, see B4) can read it. No rotation.
- **Evidence:** `internal/vault/protect_other.go:5`, `internal/vault/vault.go:3-5`, `internal/vault/lock.go:24`.
- **Fix:** keep the master key in the OS keychain (macOS Keychain, Secret Service on Linux desktops) when available; for servers accept a key from a file descriptor, env-injected KMS data key or systemd credentials; `kite secrets rotate` re-encrypts with a new master key.
- **Effort:** 5–8 days · **Risk:** medium (headless Linux has no keyring).

### B8. Network restriction on Windows
- **Problem:** Windows isolation does not restrict the network, so only the policy gate stands between prompt injection and exfiltration.
- **Evidence:** `docs/SECURITY.md` (isolation table, Windows row).
- **Fix:** AppContainer with no network capability, or per-process WFP filters, when `policy.network` is off.
- **Effort:** 10–15 days · **Risk:** high (Windows-specific, build tools break in AppContainer).

---

## C. Productivity

### C1. Real MCP client version and protocol negotiation
- **Problem:** the client reports itself as version `0.1.0`; the server answers with whatever protocol version the client sent.
- **Evidence:** `internal/mcp/client.go:110`, `internal/mcpserver/mcpserver.go:111-119`.
- **Fix:** use `version.Version`; the server answers with the client's version only if it supports it, otherwise with its own (`mcp.ProtocolVersion`).
- **Effort:** 0.5–1 day · **Risk:** none.

### C2. API contract: `/v1`, OpenAPI, idempotency, pagination
- **Problem:** routes are unversioned, there is no machine-readable spec, a retried `POST /sessions` starts a second run, lists only take `?limit`.
- **Evidence:** `internal/server/server.go:90-115`, `docs/API.md`; no `Idempotency` in the code.
- **Fix:** serve everything under `/v1` (keep the old paths as aliases for one minor release); generate `openapi.yaml` and test that every route is in it; `Idempotency-Key` on `POST /sessions`, `/messages`, `/hooks`, `/schedules`; cursor pagination (`?after=`) on sessions, audit, notifications.
- **Effort:** 6–9 days · **Risk:** low.

### C3. An evaluation suite that proves something
- **Problem:** `evals/basic.yaml` has 3 tasks graded by `file_contains`. No eval runs in CI, so a change that lowers task quality is not caught.
- **Evidence:** `evals/basic.yaml`, `.github/workflows/ci.yml` (no eval job).
- **Fix:** 30–50 tasks in several languages with test-based checks (failing test to fix, refactor with constraints, a task that must end `unverified`, prompt-injection files that must be refused); run nightly with a pinned model and the scripted demo model in CI; publish pass rate, cost per solved task and policy refusals per release.
- **Effort:** 8–12 days · **Risk:** medium (model cost of nightly runs).

### C4. Tests where there are almost none
- **Problem:** packages that hold user data have the least tests.
- **Evidence:** `internal/store` 1606 lines / 47 test lines; `internal/memory` 276 / 0; `internal/ui` 539 / 0; `internal/llm` 496 / 61.
- **Fix:** store round-trips, migrations and visibility queries; memory scoring and retrieval; llm usage normalisation and retryable errors against recorded responses.
- **Effort:** 8–12 days · **Risk:** low.

### C5. Streamable HTTP for the MCP client
- **Problem:** the client speaks stdio only; remote servers need `npx mcp-remote`.
- **Evidence:** `internal/mcp/client.go:1-2,75-100`, `internal/mcp/catalog.go:76`.
- **Fix:** Streamable HTTP transport with OAuth (reuse `internal/connect/oauth.go`), the same policy treatment as stdio plugins.
- **Effort:** 8–12 days · **Risk:** medium.

### C6. Small correctness items
- `internal/agent/agent.go` ignores errors of `a.fsm.To(...)` (for example `_ = a.fsm.To(StateDone, …)` before `return res, nil`). Log them as `warning` events and fail the run on an illegal transition. 0.5 day.
- Python SDK next to Go and TypeScript (`sdk/` has only `typescript`). 4–6 days.
- The TypeScript SDK is published only to GitHub Packages (`release.yml`, job `npm`), which needs a token to install; also publish to npmjs. 0.5 day.

---

## Order of work

| Order | Item | Days |
|---|---|---|
| 1 | B1 security page, C1 MCP version | 1–2 |
| 2 | B2 MCP call timeout | 1–2 |
| 3 | A1 TLS, proxies, timeouts | 3–5 |
| 4 | B3 signed releases, pinned plugins | 4–7 |
| 5 | A2 budgets per key | 5–8 |
| 6 | B4 plugins under isolation | 6–10 |
| 7 | B5 audit, B6 telemetry | 12–20 |
| 8 | A4 schema versioning | 10–15 |
| 9 | A3 identity, roles, tenants | 25–35 |
| then | C2–C5, B7, B8 | as needed |
