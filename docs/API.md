# HTTP API

Start the server with `kite serve [--addr 127.0.0.1:7878]`. On first start it creates an API key and prints it once. Manage keys with `kite keys create|list|revoke`.

Every endpoint below needs `Authorization: Bearer <key>`. The only exceptions are `GET /api/health` and the dashboard at `/`. Requests are rate-limited per key (`server.rate_per_minute`, default 120); over the limit you get `429` with `Retry-After`. Errors look like `{"error": "message"}`.

**Versioned paths.** Every route is also served under `/v1` (`/v1/sessions` is `/sessions`). New clients should use `/v1`; the paths without it stay as aliases.

**Retries.** `POST /sessions` takes an `Idempotency-Key` header (up to 200 characters). A second request with the same key, from the same API key, gets the answer of the first one again with the header `Idempotent-Replay: true`, and starts nothing. The key alone identifies the request, so use a new one for every new task. A request that failed is forgotten, so it can be retried. Keys are remembered for 24 hours, in memory: a restart of the server forgets them.

**Who sees what.** A session belongs to the API key that created it. Every `/sessions/{id}…` route answers `404` to any other key, the same as for an id that does not exist. `GET /sessions`, `/notifications`, `/audit`, `/stats` and `/cost` cover the caller's own sessions plus those nobody owns (runs started with `kite run` on the same machine).

**Roles.** A key has a role. `viewer` may only read (`GET`). `operator` may also work with sessions: every route under `/sessions`, and `POST /notifications/read`; putting a session's machine to sleep, resetting it and deleting a session it may do only for its own sessions, another key's needs an admin key (`403`). `admin` may do everything; a key without a role is an admin key, as every key was before roles. Anything else answers `403` and names the role. Set the role with `kite keys create <name> --role viewer`, `kite keys role <id> <role>`, or `"role"` in `POST /keys`. A role does not change which sessions a key sees: that is still decided by who created them (above). Roles are per key; an account that signs in (below) has the role of its own key, and a key can belong to a tenant (below).

**Workspaces.** A workspace passed to the API (`POST /sessions`, `/files`, `/memory`, `/guards`, `/skills`) must be inside one of `server.workspace_roots`. When that list is empty, it is the home directory of the user running the server. Anything else is `400`. Symbolic links are resolved first.

**Failed sign-ins.** Requests without a valid key are counted per client address (30 a minute); past that the address gets `429` for every key that is not good. A valid key or sign-in token is still served from such an address: the lockout is for guessing. A request is counted before its key or password is checked and uncounted when it is good, so requests sent at once are limited like requests sent in a row. Wrong passwords are counted per account and address (ten, then one more every 30 seconds) and per account whatever address they come from (the same). Past either, the address gets `429`, also for the right password, until the count runs down; but an address with no failures of its own is let through an account's limit, so nobody can lock the owner out by failing on purpose. Each lockout is written to the audit log (once in ten minutes per account and reason). An admin ends one at once with `POST /users/{id}/unlock` or `kite users unlock <email>`.

**Tenants.** A key can belong to a tenant, named in `config.yaml` and given directories of its own:

```yaml
tenants:
  acme:
    workspace_roots: [/srv/acme]
```

`kite keys create ci --tenant acme` (or `POST /keys` with `"tenant"`) makes such a key; the tenant of a key cannot be changed. Keys of one tenant share its sessions. For everything else the answer is 404, as if it did not exist: sessions of other tenants and of the installation (those started from the CLI, webhooks and schedules), on every `/sessions/{id}/…` route. The installation's keys do not see into a tenant either. A tenant can start sessions only inside its `workspace_roots`; its runs get none of the installation's apps, connections, vault secrets, schedules or webhooks (model credentials still work). Of the other routes a tenant has `GET /audit`, `/cost`, `/stats`, `/notifications` and `/models`, each limited to its own data; keys, secrets, apps, connections, hooks, schedules, settings, files, folders, skills, memory, proofs and guards answer 404. Roles apply inside a tenant as elsewhere.

What tenants do not separate: the model providers and their keys, the global daily budget (a tenant's spend counts toward it), the rate limit per key, and the machine itself: sessions of all tenants run as the same OS user, so the separation between their directories is the workspace check and the sandbox, not the operating system. Remembered facts and guards are stored per workspace path, which is why tenant directories must not overlap.

**Sign-in with an identity provider.** The dashboard can sign people in with OpenID Connect (authorization code flow with PKCE), next to API keys:

```yaml
server:
  oidc:
    issuer: https://accounts.example.com
    client_id: kite-dashboard
    client_secret: oidc_client_secret   # the NAME of a vault secret (kite secrets set oidc_client_secret); leave out for a public client
    redirect_url: https://kite.example.com/auth/oidc/callback
    allowed_domains: [example.com]      # and/or allowed_emails; without either, sign-in stays off
    admins: [boss@example.com]          # admin at first sign-in; everyone else gets role (operator)
    # role: viewer   tenant: acme   session_hours: 12   label: "Sign in with Example"
```

Whoever signs in gets an account: a row in `kite keys list` named `user:<email>`. Their sessions, usage and audit records are theirs, as with a key. `kite keys role <id> <role>` changes what they may do and `kite keys revoke <id>` blocks them; both hold from the next request. An account cannot create or manage keys, whatever its role. The browser holds a sign-in token (`kses_…`) that lives in the server's memory for `session_hours` and ends when the server restarts. Each sign-in, sign-out and refused sign-in of a known address is an audit record (`sign_in`, kind `account`, no session); `GET /audit` returns those to administrators outside tenants.

The ID token is checked before anything in it is believed: RS256 signature against the provider's published keys (2048 bits or more; no other algorithm is accepted), issuer, audience, expiry, the nonce of this sign-in, and `email_verified: true`. A provider that does not send `email_verified` needs `allow_unverified_email: true`, which is only safe where nobody can choose their own address. The callback does not put the sign-in token in the address: it sends the browser to `/#signin-code=kcode_…`, a code good once and for 60 seconds, and the page trades it for the token with `POST /auth/oidc/exchange` `{"code"}` → `{"token"}`. Routes: `GET /auth/oidc` (is it on), `GET /auth/oidc/login`, `GET /auth/oidc/callback`, `POST /auth/oidc/exchange`, `POST /auth/oidc/signout`; none needs a key.

**OpenAPI.** `GET /openapi.json` (no key needed) is an OpenAPI 3.0 description of every route, built from the routes the server registers, with the least role each one needs (`x-kite-role`). Request and answer shapes are given for sessions, approvals, keys and audit; the other routes are listed with their parameters and described on this page.

**Traces.** With a collector in the configuration, every run is sent as an OpenTelemetry trace, from `kite serve` and from `kite run` alike:

```yaml
telemetry:
  traces_to: https://collector.example:4318/v1/traces   # OTLP over HTTP, JSON
  headers:
    Authorization: secret:otel_token                    # read from the vault
  service_name: kite
```

A run is one trace: a root span `kite run` and below it `model <alias>` (tokens, cost, latency), `tool <name>` (ok, denied, exit code), `subagent <role>` and `verify`. Spans carry names, ids, counts, costs and outcomes, and never the task, a prompt, an answer, a command line, a path or tool output. Spans are sent when a run ends and every few seconds; while the collector does not answer, up to 4096 wait and the rest is given up. Plain `http` is accepted for this machine only. Only OTLP/HTTP with JSON is spoken (port 4318 of a collector), not gRPC.

A Go client is in [`pkg/client`](../pkg/client).

## Sessions

### `POST /sessions`

Creates a session and, if `task` is set, starts it right away.

```json
{
  "workspace": "/home/me/app",        // required: absolute path to an existing directory on the server machine
  "task": "fix the failing test",     // optional: start immediately
  "mode": "auto",                     // auto | fast | smart | max | cheap | local
  "permission": "workspace-write",    // read-only | ask | workspace-write | full (capped by server.max_permission → 403)
  "model": "",                        // optional model alias to pin (see GET /models)
  "budget_usd": 0.5,                  // optional per-task budget; 0 = config default
  "no_verify": false,
  "off_peak": false,                  // wait for the next off-peak price window (models with off_peak prices)
  "invariants": ["no_network", "no_write:secrets/**"]  // guardrails for the whole run: no_write:<glob>, only_write:<glob>, no_command:<command>, no_network
}
```

Returns `201` and the session object:

```json
{"id": "ses_…", "title": "…", "workspace": "…", "mode": "auto", "permission": "workspace-write",
 "status": "idle", "state": "", "spec": null, "api_key_id": "key_…", "created_at": "…", "updated_at": "…", "cost_usd": 0}
```

The object is taken before the task starts; follow `GET /sessions/{id}` or the event stream for its progress.

### `GET /sessions?limit=50`
Lists recent sessions, newest change first (`limit` up to 500, default 20). Subagent sessions carry a `parent_id`.

**Pages.** The body is a plain list. When there are more sessions, the answer carries a `Next-Cursor` header: pass its value as `before` to get the next page (`GET /sessions?limit=50&before=<cursor>`). No header means that was the last page. A session that changes between two calls can show up again on a later page; none goes missing. `GET /audit` works the same way (`limit` up to 1000, default 500).

### `GET /sessions/{id}`
Returns `{"session": {…}, "busy": true|false}`. `{id}` can be a unique prefix.

### `GET /sessions/{id}/machine`
Where the session's commands run. On a server with `sandbox.isolation: container`: `{"own": true, "name": "kite-ses_…", "state": "running"|"asleep"|"none", "image", "memory", "cpus", "sleeps_in_seconds"}`. A machine that is asleep wakes with the next command; `none` means no command has run yet. Everywhere else: `{"own": false, "isolation": "auto"}`.

### `POST /sessions/{id}/machine`
Body `{"action": "sleep" | "wake" | "reset"}`. `sleep` stops the machine and keeps what was installed; `wake` starts it again; `reset` removes it, so the next command starts in a fresh one. The workspace is never touched. `409` while a task runs in it (for `sleep` and `reset`), or when there is no machine to wake. Returns `{"ok": true, "state"}` and writes an audit record. A running machine's `GET` also carries `memory_used_bytes`.

### `GET /machines`
`{"own": true, "memory": "2g", "machines": [{"name", "session_id", "title", "workspace", "state", "memory_used_bytes"}]}`: every session's machine, for an admin key.

### `POST /sessions/{id}/messages`
Sends a follow-up message. The session continues with its full history and memory. Body: `{"content": "now add a test for it"}`. Returns `202 {"accepted": true}`, or `409` if a task is already running.

### `POST /sessions/{id}/cancel`
Cancels the running task. Returns `{"cancelled": true|false}`.

### `DELETE /sessions/{id}`

Deletes a session that is not running (`409` while it runs), its sub-sessions, messages, events and checkpoints. Its spending and audit entries stay.

## Events

### `GET /sessions/{id}/events`

- With `Accept: text/event-stream`, this is a **Server-Sent Events** stream. It replays the stored events after `?after=<seq>`, then streams live ones. Every event has an `id:` (its sequence number), an `event:` (its type) and a JSON `data:` field: `{"seq", "type", "time", "data"}`. A `: ping` comment is sent every 15 s.
- Browsers' `EventSource` cannot set headers. `POST /auth/stream-token` returns `{"stream_token": "kst_…", "expires_in": 120}`; pass it as `?stream_token=` to open a stream. It is bound to your key, works on event streams only and expires after two minutes. Passing the key itself as `?token=` still works on stream endpoints; prefer the stream token wherever URLs may be logged. The dashboard uses stream tokens and resumes with `?after=<seq>` when a stream drops.
- With `?format=json` (or no SSE `Accept` header), it returns the stored events as a JSON array.

`delta` and `reasoning` are live-only (not stored) and carry no `seq`.

| Type | Data |
|---|---|
| `session` | `id, workspace, mode, permission, task` (a new task started) |
| `spec` | `spec` (compiled intent, incl. `invariants` and `parallel_edits`), `formal` (Prolog-style rendering with the invariant rules), `class`, `reason` |
| `precheck` | `ok, checks[{name, ok}]`: the spec's preconditions, checked before any edit |
| `schedule` | `workflow` (direct/single/parallel), `reason`, `verify`, `foresight` |
| `state` | FSM transition `from, to, reason, step` |
| `route` | `model, tier, candidates, reason` |
| `fallback`, `model_error` | model failover details |
| `delta`, `reasoning` | streamed text (live only) |
| `assistant` | `content, tool_calls` (count) |
| `tool_call` | `id, tool, kind, summary, args` (redacted), `paths, outside_paths, protected_paths, command, url` |
| `policy` | `id, tool, decision, reason, by` (`policy`, `user`, `grant`, `invariant`), `predicted_harmful` |
| `foresight` | `action, prediction, filtered`: world-model prediction for a risky action |
| `approval_request` | `id, action, reason, prediction`: answer it (see below) |
| `approval` | `id, decision, reason` |
| `tool_result` | `id, tool, ok, output` (redacted), `denied`, `exit` |
| `file_changed` | `path, added, removed, diff`; `by: "command"` when a command, not a file tool, made the change |
| `command_reverted` | `id, paths[], not_reverted[], invariants`: a command changed files an invariant forbids writing; `paths` were put back, `not_reverted` could not be |
| `command_changes` | `id, tool, paths[]`: files a command created, changed or deleted, found by comparing the tree before and after it |
| `plan` | `steps[{id, title, status}]`, `note` |
| `subagent` | `subagent, task, role` (`research` or `writer`), `event` (start, tool_call, done, result), forwarded `data`; results add `result, ok, cost_usd, steps` (writers: `files`) |
| `merge` | `wave, merged[{path, writer, deleted}], conflicts[{path, writers, reason}], refused[{path, writer, reason}]`: parallel writers' files merged into the workspace through the policy gate |
| `usage` | `model, prompt_tokens, cached_tokens, completion_tokens, cache_hit_rate, cost_usd, task_cost_usd, latency_ms, off_peak, estimated`; `merged: true` (cost 0, `merged_prompt_tokens`) when the response was shared with an identical request already in flight |
| `compact` | context compaction stats |
| `verify` | `ok, checked, failed, unreviewed, summary, report, checks[{name, ok}]`. `ok` with `checked: 0` means nothing ran that could have failed; it does not make a run `done`. `unreviewed` means the diff review was due and could not run: `ok` is false and the run ends `unverified` |
| `verify_vacuous` | `reason`: the run is about to end `unverified` because no check ran |
| `trajectory` | `phase` (`verify`, `final`), `ok, facts, rules, invariants, violations[{rule, subject}]`: the runtime trajectory check |
| `changes` | `files`: the run's file changes, sent once before `done` |
| `memory` | `learned` lessons |
| `warning` | `message`: non-fatal problems |
| `plugin` | `name, status` (`starting`, `ready`, `failed`), `tools, error, ms`: an app of this session changed state. Apps start in the background, so these can come before `session` |
| `skill` | `name, source, description`: the agent loaded a skill |
| `tools_found` | `query, tools[]`: app tools made callable by `find_tools` |
| `hook` | `when` (`after_write`), `command, ok, exit, output`; or `skipped, reason` when the gate refused it |
| `deferred` | `until, wait_s, model, reason`: an `off_peak` run waits for the discounted price window of the model it will use |
| `foresight` | `action, prediction, filtered`; or `action, failed` when no usable prediction came back |
| `resumed` | `from_state, steps, plan_steps, open_calls[]`: the session's previous run never finished (the process died) and was picked up from its last checkpoint |
| `done` | `state` (`done`, `unverified`, `failed`, `cancelled`), `claimed` (the state before the final trajectory check; differs from `state` when that check turned a `done` into `failed`), `cost_usd, steps, repairs, verified, unverified, error, files_changed, invariants_hold`; always the last event of a run |

## Approvals

When the policy gate says *ask*, an API session emits `approval_request` and waits.

- `GET /sessions/{id}/approvals` lists the pending requests.
- `POST /sessions/{id}/approvals/{approval_id}` answers one. Body: `{"decision": "allow" | "always" | "deny"}`. `always` grants the same command prefix or tool for the rest of the session.

A request with no answer is denied after 15 minutes.

Two kinds of request carry extra fields:

- A **question** from the agent (`ask_user` tool) has `question` and `options`. Answer it with `{"answer": "text"}`, or `{"decision": "deny"}` to let the agent decide itself.
- A **secret use** has `secret` and `target` (a host, or `shell`): the agent wants to send that vault secret there. It is asked once per secret and target in a run.

## Secrets

Secrets live encrypted on the machine Kite runs on (see [SECRETS.md](SECRETS.md)). **No endpoint returns a value.** Changing them is only accepted from that machine: a loopback connection without proxy headers. Anything else gets `403`.

| Endpoint | Does |
|---|---|
| `GET /secrets` | `protected` (a passphrase is set), `locked`, `local` (this request may change secrets), `secrets[{name, kind, used_by, uses, last_used{tool, target, at, session_id}}]`, `wanted[{name, by}]`: secrets installed apps reference but the vault lacks |
| `PUT /secrets/{name}` | body `{"value": "…"}`: adds or replaces. Local only |
| `DELETE /secrets/{name}` | removes. Local only |
| `POST /secrets/unlock` | body `{"passphrase": "…"}`: opens a passphrase-locked vault until the server stops. Local only; `403` for a wrong passphrase, `423` from the other routes while locked |

## Connections

Service APIs as agent tools (see [CONNECTIONS.md](CONNECTIONS.md)). **No endpoint returns a credential.** Adding, testing and removing are only accepted from the machine Kite runs on (`403` otherwise, `423` while the vault is locked).

| Endpoint | Does |
|---|---|
| `GET /connections` | `local`, `locked`, `connections[{name, provider, title, tools, auth, user, vars, renews, expired, missing, created}]`, `providers[{name, title, docs, auth, help, oauth, scopes, vars, secrets, operations, reads, built_in}]`, `problems` (definitions that failed to load), `directory` (where your own definitions go) |
| `GET /connections/providers/{name}` | `provider`, `base_url`, `operations[{name, description, kind, method, path, params}]`; `kind` is `read`, `change` or `destroy` |
| `POST /connections` | body `{"provider", "name", "vars", "user", "token", "secrets", "skip_test"}`: tries the credentials and saves them; answers `{name, tools}`, or `400` with the service's reason and nothing saved. With `client_id` (and `client_secret`, `scopes`) it starts an OAuth sign-in instead: `202 {sign_in, redirect, name}`; open `sign_in` in a browser on that machine. Local only |
| `POST /connections/{name}/test` | `{ok, checked, ms}` or `{ok: false, checked: true, error}`; `checked` is false when the provider has no test request. Local only |
| `DELETE /connections/{name}` | forgets the connection and its credentials. Local only |
| `GET /oauth/callback` | where the service sends the browser back after a sign-in. Needs no API key: it only accepts a loopback request whose `state` matches a sign-in started in the last ten minutes |

## Webhooks

See [CONNECTIONS.md](CONNECTIONS.md#webhooks).

| Endpoint | Does |
|---|---|
| `GET /hooks` | `local`, `locked`, `kinds`, `hooks[{name, kind, workspace, task, permission, mode, budget_usd, events, created, path, last{at, event, result, session_id, detail}}]`. Never the secret. `result` is `started`, `ignored`, `duplicate`, `refused`, `limited`, `failed` or `ping` |
| `POST /hooks` | body `{"name", "kind", "workspace", "task", "permission", "mode", "budget_usd", "events", "secret"}`: `201 {hook, path, secret}`; `secret` only when Kite made it. `full` permission is refused. Local only |
| `DELETE /hooks/{name}` | removes a hook. Local only |
| `GET /hooks/{name}/secret` | the signing secret of a hook, `{"name", "secret"}`. Local only |
| `POST /hooks/{name}` | the delivery a service sends. Needs no API key but a valid signature: `202 {session_id}`, `200` for a ping, a Slack URL check (`{challenge}`), an event the hook does not list (`ignored`) or a repeated delivery (`duplicate`); `401` for a bad signature or an unknown hook, `429` past 30 runs an hour |

## Schedules

A schedule starts a task on a cron expression while `kite serve` runs. Runs missed while the server was stopped are not made up. The permission is at most `workspace-write` (and never above `server.max_permission`), a run costs at most $1 unless `budget_usd` says otherwise, and a start is skipped while the previous run is still going. The CLI is `kite schedule`.

`cron` takes five fields (`minute hour day-of-month month day-of-week`): `*`, numbers, ranges `1-5`, steps `*/15`, lists `1,15`, and the names `jan` to `dec` and `sun` to `sat`. The shortcuts `@hourly`, `@daily`, `@weekly`, `@monthly` and `@yearly` also work. A leading `CRON_TZ=Europe/Bratislava ` sets the time zone; otherwise the server's local zone is used.

| Endpoint | Does |
|---|---|
| `GET /schedules` | `local`, `schedules[{name, cron, workspace, task, permission, mode, budget_usd, enabled, created_at, last_run, last_session, last_result, last_error, next_run, running}]`. `last_result` is `started`, `skipped` or `failed` |
| `POST /schedules` | body `{"name", "cron", "workspace", "task", "permission", "mode", "budget_usd", "disabled"}`: `201` with the schedule, `409` when the name is taken. `full` permission is refused. Local only |
| `PATCH /schedules/{name}` | body `{"enabled": true\|false}`: the schedule. Local only |
| `POST /schedules/{name}/run` | starts it now: `202 {session_id}`, `409` while the previous run is still going. Local only |
| `DELETE /schedules/{name}` | removes it; its past sessions stay. Local only |

## Project folders

For picking a workspace. Only folders inside `server.workspace_roots` (the home folder by default) are listed or accepted.

| Endpoint | Does |
|---|---|
| `GET /folders?path=` | the folders in `path` (the first root without one): `{path, parent, project, dirs[{name, path, project}], places[{name, path}], can_pick}`. Hidden folders and ones that never hold code (`node_modules`, `AppData`…) are left out; `project` marks a folder with `.git`, `go.mod`, `package.json` and the like |
| `GET /folders/projects` | project folders found under the roots, up to four levels deep and three seconds of looking, most recently changed first: `{projects[{name, path, project, changed}], complete}` |
| `POST /folders/pick?start=` | opens the system's folder dialog on the screen of the computer Kite runs on and answers `{path}` or `{cancelled: true}`; `403` for a folder outside the roots or a request from elsewhere, `501` where there is no dialog |
| `POST /folders/new` | body `{parent, name, git}`: makes the folder `name` inside `parent` (a folder within the roots; empty: the first root) and answers `{path}`. With `git`, an `https://` address without a sign-in, the repository is cloned into it (`name` then defaults to the repository's). `409` when the folder exists, `502` when the clone fails |

## Settings

What the dashboard's Settings page uses. Reading needs a key; every change is local only (from the machine Kite runs on, without proxy headers). Model keys go to the encrypted vault and no response ever contains one.

| Endpoint | Does |
|---|---|
| `GET /setup` | `local`, `locked`, `needs_setup` (no cloud model has a key), `providers[{name, base_url, local, ready, source, models}]` where `source` is `vault`, `env:NAME` or `local`, `settings{default_mode, permission, network, budget_per_task_usd, budget_daily_usd, auto_verify, max_steps, workspace_roots}`, `modes`, `permissions` |
| `PATCH /setup/settings` | any of the `settings` fields except `workspace_roots`; saved to `config.yaml`. `400` for a value the config would refuse |
| `PUT /setup/providers/{name}/key` | body `{"key"}`: stores the provider's API key |
| `DELETE /setup/providers/{name}/key` | removes the stored key; `404` when there is none |
| `POST /setup/providers/{name}/test` | asks the provider for `GET {base_url}/models` with its key: `{ok, error}` |
| `POST /setup/discover` | body `{"base_url", "key"}`: the models an OpenAI-compatible server serves, `{base_url, models, ok, error}`. `base_url` may be a bare address such as `192.168.1.20:11434`; `http://` and `/v1` are added when missing, and the normalized URL is returned |
| `POST /setup/auto` | body `{"key"}`: the one-step setup. Kite matches the key to its provider by its shape (`sk-or-` OpenRouter, `sk-ant-` Anthropic, `gsk_` Groq, `xai-` xAI, `AIza` Gemini, `nvapi-` NVIDIA, `csk-` Cerebras, `fw_` Fireworks, `sk-` OpenAI, DeepSeek, Kimi, Qwen, OpenCode Go or OpenCode Zen, and the formats of Z.ai GLM, Mistral and Together) and sends it only to those providers. The one whose model list opens with it wins; a provider whose list is public, like OpenRouter's, must also accept the key at a check address. Kite stores the key, scans the models, and puts the best fit first in the `strong`, `standard`, `fast` and `long` tiers. `200 {provider, label, found, chat_models, tiers{tier: alias}, catalog}`; `422 {error, unknown}` when no provider accepts the key (`unknown` true: Kite could not place it). With `base_url` and `name` it sets up a provider Kite does not know: the key must open the OpenAI-compatible `{base_url}/models`, and the chat models found there are scanned and set up the same way |
| `GET /setup/local` | the model servers running on this computer: Kite asks the usual ports of Ollama (11434), LM Studio (1234), llama.cpp (8080), vLLM (8000), Jan (1337), GPT4All (4891) and KoboldCpp (5001), and every keyless provider of the configuration, for their model lists. Answers `{servers: [{name, label, base_url, running, models, provider?, set_up}], running}`; servers that do not answer are listed only when they are configured. Local requests only. |
| `POST /setup/local` | body `{"name", "use_first"?}`: sets up a server from that list, with no key. Its models are described and picked as in `/setup/auto`; they lead the `local` tier, and the ordinary tiers too when `use_first` is true or, left out, when no cloud provider has a key. Answers as `/setup/auto`. `GET /setup` then reports `local_ready: true` when a keyless model leads an ordinary tier. |
| `POST /setup/providers/{name}/scan` | lists the provider's models again with its stored key and keeps the result: the catalog |
| `GET /setup/providers/{name}/models` | the last scan: `{provider, label, scanned_at, skipped, models[{id, name, description, tags, context_window, context_known, max_output, input_usd, output_usd, cached_usd, price_known, tools, alias}]}`. `tags` say what a model is for (`coding`, `reasoning`, `strong`, `fast`, `vision`, `long context`, `free`); the description, window and prices come from the provider where it lists them (OpenRouter, Together, Groq, Mistral) and from Kite's knowledge of model families otherwise (`context_known: false`). Embedding, image and audio models are left out and counted in `skipped`. `alias` is set when the model is set up |
| `POST /setup/providers/{name}/models` | body `{"id", "use": true|false, "tier"}`: sets a scanned model up (optionally first in a tier) or removes it from the config and every tier |
| `DELETE /setup/providers/{name}` | removes the provider, its models, their tier places, its key and its scan |
| `POST /setup/providers` | body `{"name", "base_url", "key", "model", "context_window", "input_usd", "output_usd", "use_first"}`: adds an OpenAI-compatible provider with one model (alias = `name`). With `use_first` the model leads the `fast`, `standard`, `strong` and `long` tiers. Without a key the server counts as local (Ollama, vLLM, LM Studio on another computer of yours) and leads the `local` tier. `201`, `409` when the name is taken |
## Apps, skills and background commands

`POST /sessions` returns as soon as the session exists. Its apps start in the background and report through `plugin` events.

Changing apps or creating skills runs commands or writes files on the Kite machine, so those routes are local only (`403` otherwise), like secrets.

| Endpoint | Does |
|---|---|
| `GET /plugins` | `installed[]` (manifests), `catalog[]` (names), `catalog_info[{name, description, setup, permissions, secrets}]`, `local`, `errors[]` (manifests that could not be read or are not valid, left out of `installed`) |
| `POST /plugins` | body `{"name": "github"}`: connects an app from the catalog. Local only |
| `PATCH /plugins/{name}` | body `{"enabled": true \| false}`. Local only |
| `DELETE /plugins/{name}` | removes the app; its secrets stay. Local only |
| `POST /plugins/{name}/test` | starts the app once and stops it: `ok, status, error, ms, tools[]`. Local only |
| `GET /harness?workspace=/path` | `workspace`, `layers[{id, name, purpose, status, found, next}]`, `ready`, `partial`, `missing`: the 17 layers of the agent harness in a project. `status` is `ready`, `partial` or `missing`; `next` is the step that would make a layer stronger |
| `POST /harness/init` | Body `{workspace}`. Writes the files a project needs for the superagent and returns `files[{path, created, what}]`; a file that is there is never changed. Only from the machine Kite runs on |
| `GET /agents` | `agents[{name, title, description, apps, permission}]`: the agents that ship with Kite. A task that starts with `@name` runs under that agent's brief; `apps` are the Composio toolkits it works with, `permission` is a suggestion and never raises the permission of a run |
| `GET /skills?workspace=/path` | `skills[{name, description, source, path}]`, `user_dir`, `project_dir`, `local`. Without `workspace`, only the user's own skills |
| `GET /skills/{name}?workspace=/path` | `skill`, `body` (the full text) |
| `POST /skills` | body `{"name", "description", "workspace"}`: writes a starter `SKILL.md`, in the project when `workspace` is set. Local only |
| `GET /sessions/{id}/processes` | `processes[{id, command, running, exit, seconds}]` started with `start_process`, and `apps[{name, status, tools, error, ms}]`. Empty when the session is not loaded |
| `POST /sessions/{id}/processes/{pid}/stop` | stops one background command |

## Notifications, stats and guards

| Endpoint | Does |
|---|---|
| `GET /notifications?limit=50` | `items[{id, kind, session_id, title, body, url, created_at, read}]` and `unread`. Kinds: `approval`, `done`, `failed`, `violation`, `deferred`, `update` |
| `POST /notifications/read` | body `{"ids": [...]}`; empty marks everything read |
| `GET /notifications/events` | server-sent events, one `notification` per new item (`?token=` accepted) |
| `GET /update?refresh=1` | `current`, `latest`, `available`, `url`, `checked_at`. Checks the GitHub release at most once a day; off with `updates.check: false` |
| `GET /stats?days=30` | `stats`: runs, done, unverified, failed, verified rate, repairs, files changed, blocked actions, approvals, cost, cache hit rate, median duration, `by_day[]` |
| `GET /forecast?workspace=/path&mode=smart` | what similar finished runs cost and took: `basis`, `samples`, `cost_usd`, `cost_high_usd`, `seconds`, `seconds_high`, `done_rate` |
| `GET /guards?workspace=/path` | invariants every new run in that project gets |
| `POST /guards` | body `{"workspace", "invariant", "source"}` |
| `DELETE /guards` | body `{"workspace", "invariant"}` |
| `POST /sessions/{id}/trajectory` | what-if: body `{"invariants": [...]}`; replays the finished run against extra rules and returns `would_block[]` |
| `POST /sessions/{id}/revert` | undoes the file changes of the session's last task: `{"reverted": n}` |
| `GET /sessions/{id}/receipt` | a hash-chained summary of the run (`head`, `events`, `invariants_hold`, `violations`) with `alg` (`ed25519`), `public_key`, `key_id` and `signature`. `kite receipt --verify <file>` checks the signature on any machine and, where the run is stored, the log; `--pubkey` pins the signer |

## Results and accounting

| Endpoint | Returns |
|---|---|
| `GET /sessions/{id}/cost` | `total`, `by_model`, `cache_hit_rate` for the session |
| `GET /sessions/{id}/diff` | `files[{path, added, removed, created, diff}]` |
| `GET /sessions/{id}/audit` | the session's permission decisions |
| `GET /sessions/{id}/trajectory` | re-checks the run's invariants from the stored event log: `ok, facts, rules, invariants, violations, program` (same as `kite check`) |
| `GET /cost?days=30` | usage grouped by `total`, `model`, `provider`, `day` and `session` (calls, tokens, cached tokens, p95 latency, cost), plus `budget`: `daily_usd`, `per_task_usd`, `downgrade_at`, `spent_today`, and `keys`: for each active key the caller may see, `id`, `name`, `spent_today` and `budget_usd_daily` |
| `GET /audit?limit=&before=` | permission decisions across sessions, newest first, in pages (see Sessions) |
| `GET /metrics` | the Prometheus text format: `kite_info`, `kite_sessions{status}`, `kite_runs_active`, `kite_approvals_waiting`, `kite_spend_usd_today`, `kite_budget_usd_daily`, `kite_model_calls_total{model}`, `kite_model_cost_usd_total{model}`, `kite_model_tokens_total{model,kind}`, `kite_model_latency_p95_ms{model}` (last 24 hours), `kite_provider_healthy{provider}`, `kite_audit_decisions_total{decision}`. Needs a key like every route (in Prometheus: `authorization: {credentials: kite_…}`); a limited key gets `403` |
| `GET /models` | models with provider, id, context window, prices, tiers, `available` (key present) |
| `GET /plugins` | installed MCP plugins and the catalog |
| `GET /keys` | API keys (name, prefix, created, last used, revoked, `limited`, `created_by`); never the key itself. A limited key sees only itself |
| `POST /keys` | body `{"name": "ci"}`: creates a key, returns `{"key": {…}, "token": "kite_…"}`. The token is shown only once. A key made this way is **limited**: it works for sessions and everything else, but `POST /keys`, revoking and `DELETE /guards` answer `403` for it. Keys made with `kite keys create` are not limited |
| `POST /keys/{id}/budget` | body `{"budget_usd_daily": 5}`: the most the runs of that key may spend in one day; `0` removes the limit. Not for limited keys. A key over its limit gets `402` from `POST /sessions`, and its running sessions stop before their next model call |
| `POST /keys/{id}/revoke` | revokes a key by id or prefix (`409` for the key making the request). Stream tokens the key asked for stop working with it |
| `GET /memory?workspace=/path` | persistent memory entries for a project |
| `GET /proofs?workspace=/path` | `enabled`, `proofs[{name, kind, ref, state, used, what, gone, changed, decision, human, note, explain, pairs, improvements, regressions, unstable, tasks, failures, cost_usd, model, updated_at}]`: the lessons and skills put forward for proof and where each stands ([PROOF.md](PROOF.md)). The workspace is named by its clean path: one with `..` in it is `400` |
| `GET /users` | accounts that sign in with a password (`id`, `email`, `role`, `signins`, `last_used`, `you`), the `invites` not used yet, and the `tenants` an invitation can name. Admin |
| `POST /users/invite` | body `{"email"?, "role"?: "operator", "hours"?: 72, "tenant"?}`: an invitation. Answers `token` (shown once) and `path`, the part after the server's address that opens it (`/#invite=kinv_…`). Admin |
| `POST /users/{id}/reset` | a link that sets a new password for the account, good for a day; a newer one replaces the older. Admin |
| `POST /users/{id}/role` | body `{"role"}`. `409` for the last admin account. Admin |
| `DELETE /users/{id}` | remove the account and end its sign-ins. `409` for your own account and for the last admin. Admin |
| `DELETE /users/invites/{id}` | withdraw an invitation or a reset link. Admin |
| `POST /auth/invite` `{"token": ...}` | open, counted per address: what a link is for (`kind`: `invite` or `reset`, `email`, `role`, `expires_at`, `min_password`), `404` once it is used, withdrawn or has run out |
| `GET /auth/invite?token=` | deprecated: the same, with the token in the address, where logs and history keep it. Answers with `Deprecation: true`; removed in the next version (then `405`) |
| `POST /auth/signup` | open: body `{"token", "email"?, "password"}` makes the account of an invitation and signs it in (`token`, `email`, `role`). The invitation's own address wins over the body's |
| `POST /auth/reset` | open: body `{"token", "password"}` sets the password of a reset link's account, ends its sign-ins and signs it in (`token`, `email`, `role`, `hours`). Signing in with a password answers the same fields |
| `GET /auth/signins` | with a sign-in's token: where the account is signed in (`id`, `device`, `ip`, `created_at`, `current`) |
| `DELETE /auth/signins/{id}` | with a sign-in's token: sign one of the account's devices out |
| `GET /auth/password` | open: whether accounts with a password exist, and `min_password` |
| `POST /auth/password/login` | open, counted like wrong keys and per account: body `{"email", "password"}`, answers `token` (`kses_…`), `email`, `role`, `hours`. `401` for a wrong email or password, `429` while locked out |
| `POST /auth/password/change` | with a sign-in's token: body `{"current", "new"}`. The account's other sign-ins end |
| `POST /proofs/decide` | body `{"workspace", "name": "lesson:12", "decision": "approve"\|"reject"\|"retire", "note"}`: the artifact after a person's decision, `400` when its state does not allow it. Admin key |
| `GET /files?workspace=/path&q=text` | up to 20 file paths in the project that match `q`, for `@` mentions in the dashboard. Names only, never contents; hidden files and dependency folders are skipped |
| `GET /api/health` | `{"ok": true, "version": "…"}` (no auth) |

## Example

```bash
KEY=kite_…
curl -s -X POST localhost:7878/sessions -H "Authorization: Bearer $KEY" \
  -d '{"workspace":"/home/me/app","task":"add a /health endpoint with a test"}'
curl -N localhost:7878/sessions/ses_…/events -H "Authorization: Bearer $KEY" -H "Accept: text/event-stream"
```
