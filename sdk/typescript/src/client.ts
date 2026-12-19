import { KiteError } from "./error.js";
import type { KiteEvent } from "./events.js";
import { parseSSE, type SSEMessage } from "./sse.js";
import type {
  AddConnectionRequest,
  AddHookRequest,
  AddScheduleRequest,
  Schedule,
  SchedulesResponse,
  Hook,
  HooksResponse,
  AddConnectionResponse,
  ConnectionProviderDetail,
  ConnectionsResponse,
  ConnectionTest,
  Forecast,
  Guard,
  Proof,
  NotificationsResponse,
  Receipt,
  SecretsResponse,
  StatsResponse,
  UpdateInfo,
  WhatIfResponse,
  TrajectoryReport,
  ApiKey,
  Machine,
  MachineAction,
  MachineActionResponse,
  MachinesResponse,
  SignInResponse,
  UsersResponse,
  InviteUserRequest,
  AccountLink,
  LinkInfo,
  Signin,
  ApprovalDecision,
  ApprovalRequest,
  ApprovalResponse,
  AuditRecord,
  CancelResponse,
  CostOptions,
  CostReport,
  CreateKeyResponse,
  CreateSessionRequest,
  HealthResponse,
  Memory,
  ModelsResponse,
  PluginManifest,
  PluginsResponse,
  PluginTest,
  ProcessInfo,
  ProcessesResponse,
  Skill,
  SkillsResponse,
  RevokeKeyResponse,
  SendMessageResponse,
  Page,
  Session,
  SessionCost,
  SessionDetail,
  SessionDiff,
} from "./types.js";

export interface KiteClientOptions {
  /** Server URL, e.g. "http://127.0.0.1:7878". */
  baseUrl: string;
  /** API key ("kite_…"). Sent as `Authorization: Bearer <key>`. */
  apiKey?: string;
  /** Custom fetch. Defaults to the global fetch. */
  fetch?: typeof fetch;
  /** Extra headers sent with every request. */
  headers?: Record<string, string>;
}

export interface StreamOptions {
  /** Replay stored events with a sequence number greater than this, then follow live ones. Default 0 (all). */
  after?: number;
  /** Stops the stream. The iterator then ends without throwing. */
  signal?: AbortSignal;
  /**
   * Reconnect when the connection drops, resuming after the last seen `seq`.
   * HTTP errors (401, 404, ...) are still thrown. Default false.
   */
  reconnect?: boolean;
  /** Delay before reconnecting, in ms. The server's `retry:` field overrides it. Default 1000. */
  retryDelayMs?: number;
}

type Query = Record<string, string | number | boolean | undefined>;

/** Client for the Kite HTTP API (`kite serve`). */
export class KiteClient {
  readonly baseUrl: string;
  readonly apiKey: string | undefined;
  private readonly fetchImpl: typeof fetch;
  private readonly extraHeaders: Record<string, string>;

  constructor(options: KiteClientOptions) {
    if (!options || !options.baseUrl) throw new TypeError("KiteClient: baseUrl is required");
    this.baseUrl = options.baseUrl.replace(/\/+$/, "");
    this.apiKey = options.apiKey;
    const f = options.fetch ?? (typeof globalThis.fetch === "function" ? globalThis.fetch.bind(globalThis) : undefined);
    if (!f) throw new TypeError("KiteClient: no global fetch; pass options.fetch");
    this.fetchImpl = f;
    this.extraHeaders = { ...options.headers };
  }

  // ---------- sessions ----------

  /** `GET /api/health` (no auth needed). */
  health(): Promise<HealthResponse> {
    return this.request("GET", "/api/health");
  }

  /** `GET /sessions`: recent sessions, newest first. */
  listSessions(options: { limit?: number } = {}): Promise<Session[]> {
    return this.request("GET", "/sessions", { query: { limit: options.limit } });
  }

  /** `GET /sessions`, one page: pass the `next` of a page as `before` to get the one after it. */
  sessionsPage(options: { limit?: number; before?: string } = {}): Promise<Page<Session>> {
    return this.page("/sessions", options);
  }

  /** `GET /sessions/{id}`. `id` can be a unique prefix. */
  getSession(id: string): Promise<SessionDetail> {
    return this.request("GET", `/sessions/${seg(id)}`);
  }

  /** `POST /sessions`: creates a session and starts `task` if set. */
  createSession(req: CreateSessionRequest): Promise<Session> {
    return this.request("POST", "/sessions", { body: req });
  }

  /** `POST /sessions/{id}/messages`: sends a follow-up. Throws KiteError 409 if a task is running. */
  sendMessage(id: string, content: string): Promise<SendMessageResponse> {
    return this.request("POST", `/sessions/${seg(id)}/messages`, { body: { content } });
  }

  /** `POST /sessions/{id}/cancel`: cancels the running task. */
  cancel(id: string): Promise<CancelResponse> {
    return this.request("POST", `/sessions/${seg(id)}/cancel`);
  }

  /** `GET /sessions/{id}/diff`: the latest set of changed files. */
  diff(id: string): Promise<SessionDiff> {
    return this.request("GET", `/sessions/${seg(id)}/diff`);
  }

  // ---------- events ----------

  /** `GET /sessions/{id}/events?format=json`: stored events after `after` (live-only events are not included). */
  events(id: string, options: { after?: number } = {}): Promise<KiteEvent[]> {
    return this.request("GET", `/sessions/${seg(id)}/events`, { query: { format: "json", after: options.after } });
  }

  /**
   * Follows a session's events over Server-Sent Events: stored events after
   * `after` first, then live ones. The server keeps the stream open, so stop with
   * `break` (which closes the connection) or an AbortSignal.
   *
   *     for await (const e of kite.stream(id)) {
   *       if (e.type === "done") break;
   *     }
   */
  async *stream(id: string, options: StreamOptions = {}): AsyncGenerator<KiteEvent, void, undefined> {
    const outer = options.signal;
    let after = options.after ?? 0;
    let delay = options.retryDelayMs ?? 1000;
    for (;;) {
      if (outer?.aborted) return;
      const ac = new AbortController();
      const onAbort = () => ac.abort(outer?.reason);
      outer?.addEventListener("abort", onAbort, { once: true });
      try {
        let res: Response;
        try {
          res = await this.fetchImpl(this.url(`/sessions/${seg(id)}/events`, { after }), {
            method: "GET",
            headers: this.headers({ Accept: "text/event-stream" }),
            signal: ac.signal,
          });
        } catch (err) {
          if (outer?.aborted) return;
          if (!options.reconnect) throw err;
          await sleep(delay, outer);
          continue;
        }
        if (!res.ok) throw await KiteError.fromResponse(res);
        if (!res.body) throw new KiteError(res.status, "event stream has no body");
        try {
          for await (const msg of parseSSE(res.body, (ms) => (delay = ms))) {
            const ev = toEvent(msg);
            if (!ev) continue;
            const seq = typeof ev.seq === "number" ? ev.seq : 0;
            if (seq > 0) {
              if (seq <= after) continue; // already seen (resume)
              after = seq;
            }
            yield ev;
          }
        } catch (err) {
          if (outer?.aborted) return;
          if (!options.reconnect) throw err;
        }
        if (!options.reconnect || outer?.aborted) return;
        await sleep(delay, outer);
      } finally {
        outer?.removeEventListener("abort", onAbort);
        ac.abort(); // close the connection when the consumer stops early
      }
    }
  }

  // ---------- approvals ----------

  /** `GET /sessions/{id}/approvals`: pending approval requests. */
  listApprovals(id: string): Promise<ApprovalRequest[]> {
    return this.request("GET", `/sessions/${seg(id)}/approvals`);
  }

  /** Answers an approval request. `"always"` grants the same command prefix or tool for the rest of the session. */
  approve(id: string, approvalId: string, decision: ApprovalDecision = "allow"): Promise<ApprovalResponse> {
    return this.request("POST", `/sessions/${seg(id)}/approvals/${seg(approvalId)}`, { body: { decision } });
  }

  /** Answers a question the agent asked with `ask_user`. */
  answer(id: string, approvalId: string, text: string): Promise<ApprovalResponse> {
    return this.request("POST", `/sessions/${seg(id)}/approvals/${seg(approvalId)}`, { body: { answer: text } });
  }

  /** Denies an approval request. */
  deny(id: string, approvalId: string): Promise<ApprovalResponse> {
    return this.approve(id, approvalId, "deny");
  }

  // ---------- notifications, stats, guards ----------

  /** `GET /notifications`: what needs attention, newest first. */
  notifications(options: { limit?: number } = {}): Promise<NotificationsResponse> {
    return this.request("GET", "/notifications", { query: { limit: options.limit } });
  }

  /** Marks notifications read; no ids marks all. */
  markNotificationsRead(ids: string[] = []): Promise<{ ok: boolean }> {
    return this.request("POST", "/notifications/read", { body: { ids } });
  }

  /** `GET /update`: whether a newer Kite release exists. */
  update(options: { refresh?: boolean } = {}): Promise<UpdateInfo> {
    return this.request("GET", "/update", { query: { refresh: options.refresh ? 1 : undefined } });
  }

  /** `GET /stats`: task outcomes over the last `days`. */
  stats(options: { days?: number } = {}): Promise<StatsResponse> {
    return this.request("GET", "/stats", { query: { days: options.days } });
  }

  /** `GET /forecast`: what similar finished runs cost and took. */
  forecast(workspace: string, mode?: string): Promise<Forecast> {
    return this.request("GET", "/forecast", { query: { workspace, mode } });
  }

  /** `GET /connections`: connected services and the catalog. Never a credential. */
  connections(): Promise<ConnectionsResponse> {
    return this.request("GET", "/connections");
  }

  /** `GET /connections/providers/{name}`: a provider's operations. */
  connectionProvider(name: string): Promise<ConnectionProviderDetail> {
    return this.request("GET", `/connections/providers/${encodeURIComponent(name)}`);
  }

  /** `POST /connections`: connect a service. Only accepted from the Kite machine itself. */
  addConnection(req: AddConnectionRequest): Promise<AddConnectionResponse> {
    return this.request("POST", "/connections", { body: req });
  }

  /** `POST /connections/{name}/test`: try the stored credentials. Local only. */
  testConnection(name: string): Promise<ConnectionTest> {
    return this.request("POST", `/connections/${encodeURIComponent(name)}/test`);
  }

  /** `DELETE /connections/{name}`. Local only. */
  removeConnection(name: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/connections/${encodeURIComponent(name)}`);
  }

  /** `GET /hooks`: webhooks that start tasks. */
  hooks(): Promise<HooksResponse> {
    return this.request("GET", "/hooks");
  }

  /** `POST /hooks`. Local only. `secret` is returned once when Kite made it. */
  addHook(req: AddHookRequest): Promise<{ hook: Hook; path: string; secret?: string }> {
    return this.request("POST", "/hooks", { body: req });
  }

  /** `DELETE /hooks/{name}`. Local only. */
  removeHook(name: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/hooks/${encodeURIComponent(name)}`);
  }

  /** `GET /schedules`: tasks Kite starts on a cron schedule while `kite serve` runs. */
  schedules(): Promise<SchedulesResponse> {
    return this.request("GET", "/schedules");
  }

  /** `POST /schedules`. Local only. Permission is at most `workspace-write`. */
  addSchedule(req: AddScheduleRequest): Promise<Schedule> {
    return this.request("POST", "/schedules", { body: req });
  }

  /** `PATCH /schedules/{name}`. Local only. */
  setScheduleEnabled(name: string, enabled: boolean): Promise<Schedule> {
    return this.request("PATCH", `/schedules/${encodeURIComponent(name)}`, { body: { enabled } });
  }

  /** `POST /schedules/{name}/run`: start it now. Local only. */
  runSchedule(name: string): Promise<{ session_id: string }> {
    return this.request("POST", `/schedules/${encodeURIComponent(name)}/run`);
  }

  /** `DELETE /schedules/{name}`. Local only. */
  removeSchedule(name: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/schedules/${encodeURIComponent(name)}`);
  }
  /** Invariants every new run in `workspace` gets. */
  async guards(workspace: string): Promise<Guard[]> {
    const r = await this.request<{ guards: Guard[] | null }>("GET", "/guards", { query: { workspace } });
    return r.guards ?? [];
  }

  async addGuard(workspace: string, invariant: string, source?: string): Promise<Guard[]> {
    const r = await this.request<{ guards: Guard[] | null }>("POST", "/guards", { body: { workspace, invariant, source } });
    return r.guards ?? [];
  }

  async removeGuard(workspace: string, invariant: string): Promise<Guard[]> {
    const r = await this.request<{ guards: Guard[] | null }>("DELETE", "/guards", { body: { workspace, invariant } });
    return r.guards ?? [];
  }

  /** `GET /proofs`: learned lessons and skills put forward for proof in `workspace`, and where each stands. */
  async proofs(workspace: string): Promise<{ enabled: boolean; proofs: Proof[] }> {
    const r = await this.request<{ enabled: boolean; proofs: Proof[] | null }>("GET", "/proofs", { query: { workspace } });
    return { enabled: r.enabled, proofs: r.proofs ?? [] };
  }

  /** `POST /proofs/decide`: a person's decision about a learned artifact such as `lesson:12`. Needs an admin key. */
  decideProof(workspace: string, name: string, decision: "approve" | "reject" | "retire", note?: string): Promise<Proof> {
    return this.request("POST", "/proofs/decide", { body: { workspace, name, decision, note } });
  }

  /** Replays a finished run against extra invariants: what would they have blocked? */
  whatIf(id: string, invariants: string[]): Promise<WhatIfResponse> {
    return this.request("POST", `/sessions/${seg(id)}/trajectory`, { body: { invariants } });
  }

  /** Undoes the file changes of the session's last task. */
  revert(id: string): Promise<{ reverted: number }> {
    return this.request("POST", `/sessions/${seg(id)}/revert`);
  }

  /** A hash-chained summary of the run. */
  receipt(id: string): Promise<Receipt> {
    return this.request("GET", `/sessions/${seg(id)}/receipt`);
  }

  // ---------- secrets ----------

  /** Names and usage of the vault's secrets. No call returns a value. */
  secrets(): Promise<SecretsResponse> {
    return this.request("GET", "/secrets");
  }

  /** Adds or replaces a secret. Only accepted from the machine Kite runs on. */
  setSecret(name: string, value: string): Promise<{ ok: boolean; name: string }> {
    return this.request("PUT", `/secrets/${seg(name)}`, { body: { value } });
  }

  /** Deletes a secret. Only accepted from the machine Kite runs on. */
  deleteSecret(name: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/secrets/${seg(name)}`);
  }

  /** Opens a passphrase-locked vault until the server stops. Local only. */
  unlockSecrets(passphrase: string): Promise<{ ok: boolean; locked: boolean }> {
    return this.request("POST", "/secrets/unlock", { body: { passphrase } });
  }

  // ---------- accounting ----------

  /** `GET /sessions/{id}/cost`. */
  sessionCost(id: string): Promise<SessionCost> {
    return this.request("GET", `/sessions/${seg(id)}/cost`);
  }

  /** `GET /cost`: usage across sessions, grouped, plus the budget. */
  cost(options: CostOptions = {}): Promise<CostReport> {
    return this.request("GET", "/cost", { query: { days: options.days, mine: options.mine ? 1 : undefined } });
  }

  /** `GET /sessions/{id}/audit`: the session's permission decisions. */
  sessionAudit(id: string): Promise<AuditRecord[]> {
    return this.request("GET", `/sessions/${seg(id)}/audit`);
  }

  /** `GET /sessions/{id}/trajectory`: re-check the run's invariants from its event log. */
  trajectory(id: string): Promise<TrajectoryReport> {
    return this.request("GET", `/sessions/${seg(id)}/trajectory`);
  }

  /** `GET /audit`: recent permission decisions across sessions. */
  audit(): Promise<AuditRecord[]> {
    return this.request("GET", "/audit");
  }

  /** `GET /audit`, one page, newest first: pass the `next` of a page as `before` to get the one after it. */
  auditPage(options: { limit?: number; before?: string } = {}): Promise<Page<AuditRecord>> {
    return this.page("/audit", options);
  }

  // ---------- server ----------

  /** `GET /models`. */
  models(): Promise<ModelsResponse> {
    return this.request("GET", "/models");
  }

  /** `GET /plugins`: installed MCP plugins and the catalog. */
  plugins(): Promise<PluginsResponse> {
    return this.request("GET", "/plugins");
  }

  /** Connects an app from the built-in catalog. Only accepted from the machine Kite runs on. */
  installPlugin(name: string): Promise<PluginManifest> {
    return this.request("POST", "/plugins", { body: { name } });
  }

  /** Turns an installed app on or off for new tasks. Local only. */
  setPluginEnabled(name: string, enabled: boolean): Promise<PluginManifest> {
    return this.request("PATCH", `/plugins/${seg(name)}`, { body: { enabled } });
  }

  /** Removes an installed app. Its secrets stay in the vault. Local only. */
  removePlugin(name: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/plugins/${seg(name)}`);
  }

  /** Starts the app once, lists its tools and stops it. Local only. */
  testPlugin(name: string): Promise<PluginTest> {
    return this.request("POST", `/plugins/${seg(name)}/test`);
  }

  // ---------- skills ----------

  /** Skills of a project (and the user's own). Without a workspace, only the user's. */
  skills(workspace?: string): Promise<SkillsResponse> {
    return this.request("GET", "/skills", { query: workspace ? { workspace } : undefined });
  }

  /** One skill with its full text. */
  skill(name: string, workspace?: string): Promise<{ skill: Skill; body: string }> {
    return this.request("GET", `/skills/${seg(name)}`, { query: workspace ? { workspace } : undefined });
  }

  /** Writes a starter SKILL.md, in the project when a workspace is given. Local only. */
  createSkill(name: string, description?: string, workspace?: string): Promise<{ path: string }> {
    return this.request("POST", "/skills", { body: { name, description: description ?? "", workspace: workspace ?? "" } });
  }

  // ---------- background processes ----------

  /** Background commands and app states of a live session. */
  processes(id: string): Promise<ProcessesResponse> {
    return this.request("GET", `/sessions/${seg(id)}/processes`);
  }

  /** Stops one background command. */
  stopProcess(id: string, processId: string): Promise<{ ok: boolean; processes: ProcessInfo[] }> {
    return this.request("POST", `/sessions/${seg(id)}/processes/${seg(processId)}/stop`);
  }

  /** `GET /keys`. */
  listKeys(): Promise<ApiKey[]> {
    return this.request("GET", "/keys");
  }

  /** `POST /keys`: the returned `token` is shown only once. `role` is "admin" (default), "operator" or "viewer". */
  createKey(name: string, role?: "admin" | "operator" | "viewer", tenant?: string): Promise<CreateKeyResponse> {
    const body: Record<string, string> = { name };
    if (role) body["role"] = role;
    if (tenant) body["tenant"] = tenant;
    return this.request("POST", "/keys", { body });
  }

  /** `POST /keys/{id}/revoke`: by id or prefix. Throws KiteError 409 for the key making the request. */
  revokeKey(idOrPrefix: string): Promise<RevokeKeyResponse> {
    return this.request("POST", `/keys/${seg(idOrPrefix)}/revoke`);
  }

  // ---------- sign-in with a password ----------

  /**
   * `POST /auth/password/login`: signs in to an account made with `kite users add`. No key is needed.
   * The `token` is used like an API key (`new KiteClient({ baseUrl, apiKey: token })`); this client's own key is not changed.
   * Throws KiteError 401 for a wrong email or password, 429 after too many failed tries.
   */
  signIn(email: string, password: string): Promise<SignInResponse> {
    return this.request("POST", "/auth/password/login", { body: { email, password } });
  }

  /** `POST /auth/password/change`: a new password for the signed-in account. `apiKey` must be the token of `signIn`. The account's other sign-ins end. */
  changePassword(current: string, next: string): Promise<{ ok: boolean }> {
    return this.request("POST", "/auth/password/change", { body: { current, new: next } });
  }

  // ---------- accounts ----------

  /** `GET /users`: accounts that sign in with a password, the links still open, and the tenants an invitation can name. Needs an admin of the whole installation. */
  users(): Promise<UsersResponse> {
    return this.request("GET", "/users");
  }

  /** `POST /users/invite`: an invitation. Nobody can register without one. The `token` is shown this once; send the server's address followed by `path`. */
  inviteUser(req: InviteUserRequest = {}): Promise<AccountLink> {
    return this.request("POST", "/users/invite", { body: req });
  }

  /** `POST /users/{id}/reset`: a link that sets a new password for the account, good for a day. A newer one replaces the older. */
  resetUser(id: string): Promise<AccountLink> {
    return this.request("POST", `/users/${seg(id)}/reset`);
  }

  /** `POST /users/{id}/role`. Throws KiteError 409 for the last admin account. */
  setUserRole(id: string, role: "admin" | "operator" | "viewer"): Promise<{ ok: boolean }> {
    return this.request("POST", `/users/${seg(id)}/role`, { body: { role } });
  }

  /** `DELETE /users/{id}`: removes the account and ends its sign-ins. Throws KiteError 409 for your own account and for the last admin. */
  removeUser(id: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/users/${seg(id)}`);
  }

  /** `DELETE /users/invites/{id}`: makes an invitation or reset link useless. */
  withdrawInvite(id: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/users/invites/${seg(id)}`);
  }

  /** `POST /auth/invite`: what the token of an invitation or reset link is for. No key is needed. Throws KiteError 404 once the link is used, withdrawn or has run out. */
  linkInfo(token: string): Promise<LinkInfo> {
    return this.request("POST", "/auth/invite", { body: { token } });
  }

  /** `POST /auth/signup`: makes the account of an invitation and signs it in. No key is needed. `email` is used only when the invitation names none. */
  signUp(token: string, password: string, email?: string): Promise<SignInResponse> {
    return this.request("POST", "/auth/signup", { body: email ? { token, email, password } : { token, password } });
  }

  /** `POST /auth/reset`: sets a new password with the token of a reset link and signs in. No key is needed. The account's earlier sign-ins end. */
  resetPassword(token: string, password: string): Promise<SignInResponse> {
    return this.request("POST", "/auth/reset", { body: { token, password } });
  }

  /** `GET /auth/signins`: the devices the signed-in account is signed in on. `apiKey` must be the token of `signIn`. */
  async signins(): Promise<Signin[]> {
    return (await this.request<{ signins: Signin[] }>("GET", "/auth/signins")).signins;
  }

  /** `DELETE /auth/signins/{id}`: signs one of the account's devices out. */
  endSignin(id: string): Promise<{ ok: boolean }> {
    return this.request("DELETE", `/auth/signins/${seg(id)}`);
  }

  // ---------- machines ----------

  /** `GET /sessions/{id}/machine`: where the session's commands run. */
  machine(id: string): Promise<Machine> {
    return this.request("GET", `/sessions/${seg(id)}/machine`);
  }

  /** `POST /sessions/{id}/machine`: sleep, wake or reset the session's machine. Throws KiteError 409 while a task runs in it, or when there is no machine. */
  machineAction(id: string, action: MachineAction): Promise<MachineActionResponse> {
    return this.request("POST", `/sessions/${seg(id)}/machine`, { body: { action } });
  }

  /** `GET /machines`: every session's machine. Needs an admin key. */
  machines(): Promise<MachinesResponse> {
    return this.request("GET", "/machines");
  }

  /** `GET /memory`: persistent memory entries for a project. */
  memory(workspace: string): Promise<Memory[]> {
    return this.request("GET", "/memory", { query: { workspace } });
  }

  /** `GET /files`: up to 20 project file paths matching `q` (names only). */
  async files(workspace: string, q?: string): Promise<string[]> {
    const out = await this.request<{ files: string[] }>("GET", "/files", { query: { workspace, q } });
    return out.files;
  }

  // ---------- plumbing ----------

  private url(path: string, query?: Query): string {
    let u = this.baseUrl + path;
    if (query) {
      const p = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) if (v !== undefined) p.set(k, String(v));
      const s = p.toString();
      if (s) u += "?" + s;
    }
    return u;
  }

  private headers(extra: Record<string, string>): Record<string, string> {
    const h: Record<string, string> = { ...this.extraHeaders, ...extra };
    if (this.apiKey) h["Authorization"] = `Bearer ${this.apiKey}`;
    return h;
  }

  private async page<T>(path: string, options: { limit?: number; before?: string }): Promise<Page<T>> {
    const res = await this.fetchImpl(this.url(path, { limit: options.limit, before: options.before }), {
      method: "GET",
      headers: this.headers({ Accept: "application/json" }),
    });
    if (!res.ok) throw await KiteError.fromResponse(res);
    const text = await res.text();
    let items: T[];
    try {
      items = JSON.parse(text) as T[];
    } catch {
      throw new KiteError(res.status, `invalid JSON in response to GET ${path}`, { body: text });
    }
    const out: Page<T> = { items };
    const next = res.headers.get("Next-Cursor");
    if (next) out.next = next;
    return out;
  }

  private async request<T>(method: string, path: string, opts: { query?: Query; body?: unknown } = {}): Promise<T> {
    const extra: Record<string, string> = { Accept: "application/json" };
    if (opts.body !== undefined) extra["Content-Type"] = "application/json";
    const init: RequestInit = { method, headers: this.headers(extra) };
    if (opts.body !== undefined) init.body = JSON.stringify(opts.body);
    const res = await this.fetchImpl(this.url(path, opts.query), init);
    if (!res.ok) throw await KiteError.fromResponse(res);
    const text = await res.text();
    if (!text) return undefined as T;
    try {
      return JSON.parse(text) as T;
    } catch {
      throw new KiteError(res.status, `invalid JSON in response to ${method} ${path}`, { body: text });
    }
  }
}

function seg(s: string): string {
  return encodeURIComponent(s);
}

function toEvent(msg: SSEMessage): KiteEvent | undefined {
  let v: unknown;
  try {
    v = JSON.parse(msg.data);
  } catch {
    return undefined; // not a Kite event
  }
  if (!v || typeof v !== "object") return undefined;
  const ev = v as Record<string, unknown>;
  if (typeof ev["type"] !== "string") ev["type"] = msg.event;
  return ev as unknown as KiteEvent;
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal?.aborted) return resolve();
    const done = () => {
      clearTimeout(t);
      signal?.removeEventListener("abort", done);
      resolve();
    };
    const t = setTimeout(done, ms);
    signal?.addEventListener("abort", done, { once: true });
  });
}
