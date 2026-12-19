// Request and response shapes of the Kite HTTP API.
// Field names match the server's JSON. Timestamps are RFC 3339 strings.

/** Execution mode. Picks how the router chooses models. */
export type Mode = "auto" | "fast" | "smart" | "max" | "cheap" | "local";

/** Permission level, capped by the server's `server.max_permission`. */
export type Permission = "read-only" | "ask" | "workspace-write" | "full";

/** Stored session status. */
export type SessionStatus = "idle" | "running" | "done" | "unverified" | "failed" | "cancelled";

/** Task state machine states. Empty before the first task runs. */
export type TaskState = "" | "compile" | "plan" | "execute" | "verify" | "repair" | "done" | "unverified" | "failed" | "cancelled";

/** Answer to an approval request. `always` grants the same command prefix or tool for the rest of the session. */
export type ApprovalDecision = "allow" | "always" | "deny";

/** Policy gate verdict. */
export type PolicyDecision = "allow" | "deny" | "ask";

/** Kind of action a tool call performs. */
export type ActionKind = "read" | "write" | "exec" | "network" | "plugin" | "meta";

/** A session record. */
export interface Session {
  id: string;
  /** Set on subagent sessions. */
  parent_id?: string;
  title: string;
  workspace: string;
  mode: Mode | string;
  permission: Permission | string;
  status: SessionStatus | string;
  state: TaskState | string;
  /** Compiled task spec (JSON text), once a task ran. */
  spec?: string;
  api_key_id?: string;
  created_at: string;
  updated_at: string;
  cost_usd: number;
}

/** Body of `POST /sessions`. */
export interface CreateSessionRequest {
  /** Absolute path to an existing directory on the server machine. */
  workspace: string;
  /** Start this task right away. */
  task?: string;
  mode?: Mode;
  permission?: Permission;
  /** Model alias to pin (see `models()`). */
  model?: string;
  /** Per-task budget in USD. 0 means the config default. */
  budget_usd?: number;
  no_verify?: boolean;
  /** Wait for the next off-peak price window before running. */
  off_peak?: boolean;
  /** Guardrails for the whole run: no_write:<glob>, only_write:<glob>, no_command:<text>, no_network. */
  invariants?: string[];
}

/** `GET /sessions/{id}`. */
export interface SessionDetail {
  session: Session;
  /** True while a task is running. */
  busy: boolean;
}

/** `POST /sessions/{id}/messages`. */
export interface SendMessageResponse {
  accepted: boolean;
  session_id: string;
}

/** `POST /sessions/{id}/cancel`. */
export interface CancelResponse {
  cancelled: boolean;
}

/** An action the policy gate evaluated. */
export interface Action {
  tool: string;
  kind: ActionKind | string;
  paths?: string[];
  command?: string;
  url?: string;
  plugin?: string;
  plugin_tool?: string;
  plugin_network?: boolean;
  plugin_read_only?: boolean;
  summary: string;
}

/** World-model prediction for a risky action. */
export interface Prediction {
  predicted_outcome: string;
  /** low, medium, high (or unknown). */
  risk: string;
  /** 0..1 */
  confidence: number;
  reversible: boolean;
  safer_alternative?: string;
}

/** A pending approval (`GET /sessions/{id}/approvals`). */
export interface ApprovalRequest {
  id: string;
  session_id: string;
  action: Action;
  reason: string;
  prediction?: Prediction;
  /** Set when the agent asks the user something (`ask_user`); reply with `answer()`. */
  question?: string;
  options?: string[];
  /** Set when the request is about sending a vault secret to `target`. */
  secret?: string;
  target?: string;
}

/** `POST /sessions/{id}/approvals/{approval_id}`. */
export interface ApprovalResponse {
  ok: boolean;
}

/** Usage grouped by a key (model, provider, day, session, or "total"). */
export interface CostRow {
  key: string;
  calls: number;
  prompt_tokens: number;
  cached_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  avg_latency_ms: number;
  p95_latency_ms: number;
}

/** `GET /sessions/{id}/cost`. `total`, `cache_hit_rate` and `formatted` are absent until the session used a model. */
export interface SessionCost {
  session_id: string;
  by_model: CostRow[];
  total?: CostRow;
  cache_hit_rate?: number;
  /** Human-readable total, e.g. "$0.0123". */
  formatted?: string;
}

/** Options for `GET /cost`. */
export interface CostOptions {
  /** Window in days (default 30). */
  days?: number;
  /** Only usage of the API key making the request. */
  mine?: boolean;
}

/** `GET /cost`. */
export interface CostReport {
  days: number;
  total: CostRow[];
  model: CostRow[];
  provider: CostRow[];
  day: CostRow[];
  session: CostRow[];
  budget: {
    daily_usd: number;
    per_task_usd: number;
    downgrade_at: number;
    spent_today: number;
  };
}

/** A changed file. */
export interface FileChange {
  path: string;
  added: number;
  removed: number;
  created?: boolean;
  deleted?: boolean;
  diff: string;
}

/** `GET /sessions/{id}/diff`. */
export interface SessionDiff {
  files: FileChange[];
}

/** A permission decision (`GET /audit`, `GET /sessions/{id}/audit`). */
export interface AuditRecord {
  id: number;
  session_id: string;
  time: string;
  tool: string;
  kind: string;
  summary: string;
  decision: string;
  reason: string;
  /** policy, user or auto. */
  decided_by: string;
  outcome: string;
}

export interface PriceWindow {
  start_utc: string;
  end_utc: string;
  input: number;
  cached_input: number;
  output: number;
}

/** Prices in USD per million tokens. */
export interface Price {
  input: number;
  cached_input: number;
  output: number;
  off_peak?: PriceWindow;
}

export interface ModelInfo {
  /** Alias used in config, routes and `CreateSessionRequest.model`. */
  name: string;
  provider: string;
  /** Provider's model id. */
  id: string;
  context_window: number;
  price: Price;
  /** True when credentials for the provider are present. */
  available: boolean;
  tiers: string[] | null;
}

/** `GET /models`. */
export interface ModelsResponse {
  models: ModelInfo[];
  /** Router tier name to ordered model aliases. */
  tiers: Record<string, string[]>;
  default_mode: string;
}

/** An installed MCP plugin manifest. */
export interface PluginManifest {
  name: string;
  version: string;
  description?: string;
  command: string;
  args?: string[];
  env?: Record<string, string>;
  permissions?: string[];
  tools?: string[];
  readonly_tools?: string[];
  resources?: string[];
  enabled: boolean;
  setup?: string;
}

/** `GET /plugins`. */
export interface PluginsResponse {
  installed: PluginManifest[];
  /** Names of plugins available in the built-in catalog. */
  catalog: string[];
}

/** An API key record. Never contains the key itself. */
export interface ApiKey {
  id: string;
  name: string;
  prefix: string;
  created_at: string;
  /** Zero time ("0001-01-01T00:00:00Z") if never used. */
  last_used: string;
  revoked: boolean;
  /** Made over the API: cannot make, list or revoke other keys, nor remove guards. */
  limited?: boolean;
  /** The key that made this one, for a limited key. */
  created_by?: string;
  /** "viewer" reads, "operator" also works with sessions, "admin" or absent does everything. */
  role?: "admin" | "operator" | "viewer";
  /** The tenant the key belongs to; absent for the installation itself. */
  tenant?: string;
}

/** One page of a list. Pass `next` as `before` for the page after it; no `next` means this was the last. */
export interface Page<T> {
  items: T[];
  next?: string;
}

/** `POST /keys`. */
export interface CreateKeyResponse {
  key: ApiKey;
  /** The plaintext key. Shown only once. */
  token: string;
}

/** `POST /keys/{id}/revoke`. */
export interface RevokeKeyResponse {
  revoked: boolean;
}

/** A persistent memory entry (`GET /memory`). */
export interface Memory {
  id: number;
  workspace: string;
  /** episode, fact, decision, bug, preference, skill, lesson. */
  kind: string;
  content: string;
  tags?: string[];
  session_id?: string;
  score: number;
  uses: number;
  created_at: string;
  last_used: string;
}

/** `GET /api/health`. */
export interface HealthResponse {
  ok: boolean;
  version: string;
}

/** `GET /sessions/{id}/trajectory`: the runtime trajectory check. */
export interface TrajectoryReport {
  ok: boolean;
  facts: number;
  rules: number;
  invariants: string[];
  violations: { rule: string; subject: string }[];
  /** The logic program (facts are not included) that was evaluated. */
  program: string;
}

// ---------- notifications, stats, guards, secrets ----------

export interface Notification {
  id: string;
  kind: "approval" | "done" | "failed" | "violation" | "deferred" | "update" | (string & {});
  session_id?: string;
  title: string;
  body?: string;
  url?: string;
  created_at: string;
  read: boolean;
}

export interface NotificationsResponse {
  items: Notification[];
  unread: number;
}

export interface UpdateInfo {
  current: string;
  latest?: string;
  available: boolean;
  url?: string;
  checked_at?: string;
  [key: string]: unknown;
}

export interface Stats {
  days: number;
  runs: number;
  done: number;
  failed: number;
  cancelled: number;
  /** Runs that ended with nothing checked. */
  unverified: number;
  verified: number;
  verified_rate: number;
  repairs: number;
  files_changed: number;
  actions: number;
  blocked: number;
  blocked_by_invariant: number;
  approvals: number;
  cost_usd: number;
  tokens: number;
  cache_hit_rate: number;
  model_calls: number;
  median_seconds: number;
  cost_per_done_usd: number;
  by_day: Array<Record<string, unknown>>;
}

export interface StatsResponse {
  stats: Stats;
  merged_requests: number;
}

export interface Forecast {
  basis: "workspace" | "mode" | "all" | "none";
  samples: number;
  cost_usd: number;
  cost_high_usd: number;
  seconds: number;
  seconds_high: number;
  done_rate: number;
}

export interface Guard {
  workspace: string;
  invariant: string;
  source?: string;
  created_at?: string;
}

/** Where a learned lesson or skill stands: proven on a task suite, decided by a person, or neither yet. */
export interface Proof {
  /** `lesson:12` or `skill:release`. */
  name: string;
  kind: "lesson" | "skill";
  ref: string;
  state: "candidate" | "admitted" | "rejected" | "revalidating" | "retired" | "superseded";
  /** Whether runs are given it now. */
  used: boolean;
  what: string;
  gone?: boolean;
  changed?: boolean;
  /** Decision of the test, when one was run. */
  decision?: string;
  /** `approved` or `rejected`, when a person decided. */
  human?: string;
  note?: string;
  explain?: string;
  pairs: number;
  improvements: number;
  regressions: string[];
  /** Tasks that did not give the same result twice and were left out. */
  unstable: string[];
  tasks: number;
  /** Runs in a row that were given it and failed. */
  failures: number;
  cost_usd: number;
  model?: string;
  updated_at: string;
}

export interface WhatIfResponse {
  invariants: string[];
  would_block: Array<Record<string, unknown>>;
  facts: number;
  rules: number;
}

export interface Receipt {
  session_id: string;
  title: string;
  workspace: string;
  status: string;
  events: number;
  head: string;
  invariants_hold: boolean;
  facts: number;
  rules: number;
  invariants: string[];
  violations: Array<Record<string, unknown>>;
  issued_at: string;
  kite: string;
  /** Signature scheme: "ed25519". */
  alg?: string;
  /** The signer's public key, hex. Compare it with the key you expect. */
  public_key?: string;
  /** Short fingerprint of the public key. */
  key_id?: string;
  /** Ed25519 signature over the other fields, hex; `kite receipt --verify` checks it on any machine. */
  signature?: string;
}

export interface SecretInfo {
  name: string;
  kind: "secret" | "provider";
  used_by: string[];
  uses: number;
  last_used?: { name: string; session_id?: string; tool: string; target: string; at: string };
}

/** `GET /secrets`. Values are never part of any response. */
export interface SecretsResponse {
  protected: boolean;
  locked: boolean;
  /** Whether this client may add, replace or delete secrets (it runs on the Kite machine). */
  local: boolean;
  secrets: SecretInfo[];
  wanted: Array<{ name: string; by: string[] }>;
}

/** State of one app in a session, or the outcome of `POST /plugins/{name}/test`. */
export interface AppStatus {
  name: string;
  status: "starting" | "ready" | "failed";
  tools: number;
  error?: string;
  ms: number;
}

/** `POST /plugins/{name}/test`. */
export interface PluginTest {
  name: string;
  ok: boolean;
  status: "ready" | "failed";
  error?: string;
  ms: number;
  /** Tool names as the agent sees them (`mcp__<app>__<tool>`). */
  tools: string[];
}

/** A background command started with the `start_process` tool. */
export interface ProcessInfo {
  id: string;
  command: string;
  running: boolean;
  exit: number;
  seconds: number;
}

/** `GET /sessions/{id}/processes`. */
export interface ProcessesResponse {
  processes: ProcessInfo[];
  apps: AppStatus[];
}

export interface Skill {
  name: string;
  description: string;
  source: "project" | "user";
  /** Path of the SKILL.md file on the Kite machine. */
  path: string;
}

/** `GET /skills`. */
export interface SkillsResponse {
  skills: Skill[];
  user_dir: string;
  project_dir?: string;
  local: boolean;
}

/** A connected service account. No credential is ever part of it. */
export interface Connection {
  name: string;
  provider: string;
  title: string;
  /** How many tools the agent gets from it. */
  tools: number;
  auth: "token" | "user" | "oauth";
  user?: string;
  vars?: Record<string, string>;
  renews: boolean;
  expired: boolean;
  /** The provider definition is gone. */
  missing: boolean;
  created?: string;
}

export interface ConnectionProvider {
  name: string;
  title: string;
  docs?: string;
  auth: string;
  help?: string;
  oauth?: "browser" | "client_credentials";
  scopes?: string[];
  vars: { name: string; description?: string; default?: string }[];
  /** Further secret values the service needs next to the token. */
  secrets: { name: string; description?: string }[];
  operations: number;
  reads: number;
  built_in: boolean;
}

/** `GET /connections`. */
export interface ConnectionsResponse {
  local: boolean;
  locked: boolean;
  connections: Connection[];
  providers: ConnectionProvider[];
  problems: string[];
  directory: string;
}

export interface ConnectionOperation {
  name: string;
  description: string;
  kind: "read" | "change" | "destroy";
  method: string;
  path: string;
  params: { name: string; type: string; required: boolean; description?: string }[];
}

/** `GET /connections/providers/{name}`. */
export interface ConnectionProviderDetail {
  provider: ConnectionProvider;
  base_url: string;
  operations: ConnectionOperation[];
}

/** Body of `POST /connections`. Accepted only from the Kite machine itself. */
export interface AddConnectionRequest {
  provider: string;
  name?: string;
  vars?: Record<string, string>;
  user?: string;
  token?: string;
  secrets?: Record<string, string>;
  /** With a client ID the answer carries `sign_in` instead of a finished connection. */
  client_id?: string;
  client_secret?: string;
  scopes?: string[];
  skip_test?: boolean;
}

export interface AddConnectionResponse {
  name: string;
  tools?: number;
  /** Open this address in a browser on the Kite machine to finish an OAuth sign-in. */
  sign_in?: string;
  redirect?: string;
}

export interface ConnectionTest {
  ok: boolean;
  /** False when the provider has no test request. */
  checked: boolean;
  ms?: number;
  error?: string;
}

/** A webhook as `GET /hooks` lists it. Never its secret. */
export interface Hook {
  name: string;
  kind: "github" | "slack" | "stripe" | "generic";
  workspace: string;
  task: string;
  permission: "read-only" | "workspace-write";
  mode?: string;
  budget_usd?: number;
  events: string[];
  created: string;
  /** Where the service sends deliveries: `POST {server}{path}`. */
  path: string;
  last?: { at: string; event?: string; result: string; session_id?: string; detail?: string };
}

/** `GET /hooks`. */
export interface HooksResponse {
  local: boolean;
  locked: boolean;
  kinds: string[];
  hooks: Hook[];
}

/** Body of `POST /hooks`. Accepted only from the Kite machine itself. */
export interface AddHookRequest {
  name: string;
  kind?: "github" | "slack" | "stripe" | "generic";
  workspace: string;
  task: string;
  permission?: "read-only" | "workspace-write";
  mode?: string;
  budget_usd?: number;
  events?: string[];
  /** Leave out to have Kite make one; it is returned once. */
  secret?: string;
}

/** A scheduled task as `GET /schedules` lists it. */
export interface Schedule {
  name: string;
  /** Five cron fields or @hourly, @daily, @weekly, @monthly, @yearly; may start with `CRON_TZ=Zone`. */
  cron: string;
  workspace: string;
  task: string;
  permission: "read-only" | "workspace-write";
  mode?: string;
  /** Per run; 0 means the default of $1. */
  budget_usd: number;
  enabled: boolean;
  created_at: string;
  last_run?: string;
  last_session?: string;
  /** `started`, `skipped` (the previous run was still going) or `failed` (see `last_error`). */
  last_result?: "started" | "skipped" | "failed" | "";
  last_error?: string;
  /** Absent when disabled or when the expression names no coming time. */
  next_run?: string;
  /** Whether its last run is still going. */
  running: boolean;
}

/** `GET /schedules`. */
export interface SchedulesResponse {
  schedules: Schedule[];
  /** Whether this client may change schedules (it is on the Kite machine). */
  local: boolean;
}

/** Body of `POST /schedules`. Accepted only from the Kite machine itself. */
export interface AddScheduleRequest {
  name: string;
  cron: string;
  workspace: string;
  task: string;
  permission?: "read-only" | "workspace-write";
  mode?: string;
  budget_usd?: number;
  disabled?: boolean;
}

/** Answer to `POST /auth/password/login`. */
export interface SignInResponse {
  /** Used like an API key for later requests ("kses_…"). */
  token: string;
  email: string;
  /** What the account may do: admin, operator or viewer. */
  role?: string;
  /** How long the sign-in lasts. */
  hours: number;
}

/** An account that signs in with a password. */
export interface User {
  id: string;
  email: string;
  role: "admin" | "operator" | "viewer";
  tenant?: string;
  created_at: string;
  last_used?: string;
  /** How many devices the account is signed in on. */
  signins: number;
  /** The account the request was made with. */
  you: boolean;
}

/** An invitation or reset link that was not used yet. The link itself is known only to whoever made it. */
export interface Invite {
  id: string;
  kind: "invite" | "reset";
  email?: string;
  role?: string;
  tenant?: string;
  created_by?: string;
  created_at: string;
  expires_at: string;
}

/** `GET /users`. */
export interface UsersResponse {
  users: User[];
  invites: Invite[];
  /** The tenants an invitation can name. */
  tenants: string[];
}

/** Body of `POST /users/invite`. Without `email` the invited person chooses their own. */
export interface InviteUserRequest {
  email?: string;
  /** Default `operator`. */
  role?: "admin" | "operator" | "viewer";
  tenant?: string;
  /** How long the invitation is good for; default 72. */
  hours?: number;
}

/** A fresh invitation or reset link. `token` is shown this once. */
export interface AccountLink {
  id: string;
  kind: "invite" | "reset";
  email?: string;
  role?: string;
  token: string;
  /** What follows the server's address in the link, e.g. `/#invite=kinv_…`. */
  path: string;
  expires_at: string;
}

/** `POST /auth/invite`: what a link is for. */
export interface LinkInfo {
  kind: "invite" | "reset";
  email?: string;
  role?: string;
  expires_at: string;
  /** The shortest password the server accepts. */
  min_password?: number;
}

/** One device an account is signed in on. */
export interface Signin {
  id: string;
  device?: string;
  ip?: string;
  created_at: string;
  expires_at: string;
  /** The sign-in the request was made with. */
  current: boolean;
}

/** `GET /sessions/{id}/machine`: where a session's commands run. */
export interface Machine {
  /** False on a server whose sessions have no machine of their own; then only `isolation` is set. */
  own: boolean;
  isolation: string;
  name?: string;
  /** `none`: no command has run yet. A machine that is asleep wakes with the next command. */
  state?: "running" | "asleep" | "none";
  image?: string;
  memory?: string;
  cpus?: string;
  /** Sent for a running machine. */
  sleeps_in_seconds?: number;
  /** Sent for a running machine. */
  memory_used_bytes?: number;
}

/** `sleep` stops the machine and keeps what was installed; `wake` starts it again; `reset` removes it. */
export type MachineAction = "sleep" | "wake" | "reset";

/** Answer to `POST /sessions/{id}/machine`. */
export interface MachineActionResponse {
  ok: boolean;
  state: "running" | "asleep" | "none";
}

/** One entry of `GET /machines`. */
export interface SessionMachine {
  name: string;
  session_id: string;
  title: string;
  workspace: string;
  state: "running" | "asleep";
  memory_used_bytes?: number;
}

/** `GET /machines`. */
export interface MachinesResponse {
  own: boolean;
  /** The memory limit of one machine. */
  memory?: string;
  machines: SessionMachine[];
}
