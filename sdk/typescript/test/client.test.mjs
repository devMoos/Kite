// Tests the compiled SDK (dist/) against a fake Kite server. Run `npm run build` first.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { once } from "node:events";
import { KiteClient, KiteError, parseSSE } from "../dist/index.js";

const KEY = "kite_test";
const seen = { sessionBodies: [], afters: {}, closed: {}, approvals: [], limits: [] };
let server;
let base;

function sendJSON(res, code, value, headers = {}) {
  res.writeHead(code, { "Content-Type": "application/json", ...headers });
  res.end(JSON.stringify(value));
}

async function readBody(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const s = Buffer.concat(chunks).toString("utf8");
  return s ? JSON.parse(s) : undefined;
}

const ev = (seq, type, data) => JSON.stringify({ seq, type, time: "2026-01-01T00:00:00Z", data });
const tick = () => new Promise((r) => setTimeout(r, 5));

// Writes chunks with small pauses so the client sees them as separate reads.
async function writeChunks(res, chunks) {
  for (const c of chunks) {
    res.write(c);
    await tick();
  }
}

function waitFor(cond, ms = 2000) {
  const start = Date.now();
  return new Promise((resolve, reject) => {
    const check = () => {
      if (cond()) return resolve();
      if (Date.now() - start > ms) return reject(new Error("timed out"));
      setTimeout(check, 5);
    };
    check();
  });
}

async function sse(req, res, id, after) {
  (seen.afters[id] ??= []).push(after);
  req.on("close", () => (seen.closed[id] = (seen.closed[id] ?? 0) + 1));
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
  if (id === "s1") {
    await writeChunks(res, [
      ": ping\n\n",
      `id: 1\nevent: state\ndata: ${ev(1, "state", { from: "", to: "compile", reason: "start", step: 0 })}\n\n`,
      // multi-line data, CRLF line endings
      'id: 2\r\nevent: assistant\r\ndata: {"seq":2,"type":"assistant",\r\n',
      'data: "time":"t","data":{"content":"line1\\nline2","tool_calls":0}}\r\n\r\n',
      // live-only event without id or seq, split mid-field and between CR and LF
      "event: del",
      'ta\ndata: {"type":"delta","session_id":"s1","time":"t","data":{"text":"hi"}}\r',
      "\n\r\n",
      // comment inside a message, then a field without the optional space
      `id: 3\n: keepalive\nevent: approval_request\ndata:${ev(3, "approval_request", {
        id: "apr_1",
        action: { tool: "bash", kind: "exec", command: "rm -rf build", summary: "rm -rf build" },
        reason: "exec needs approval",
      })}\n\n`,
      `id: 4\nevent: done\ndata: ${ev(4, "done", { state: "done", cost_usd: 0.01, steps: 3, repairs: 0, verified: true, error: "", files_changed: 1 })}\n\n`,
    ]);
    return; // keep the stream open, like the real server
  }
  if (id === "s2") {
    if (after === 0) {
      // first connection: two events, then the connection drops
      await writeChunks(res, [
        "retry: 10\n\n",
        `id: 1\nevent: state\ndata: ${ev(1, "state", { from: "", to: "plan", reason: "", step: 1 })}\n\n`,
        `id: 2\nevent: state\ndata: ${ev(2, "state", { from: "plan", to: "execute", reason: "", step: 2 })}\n\n`,
      ]);
      res.end();
      return;
    }
    // resumed connection: a duplicate the client must skip, then the end
    await writeChunks(res, [
      `id: 2\nevent: state\ndata: ${ev(2, "state", { from: "plan", to: "execute", reason: "", step: 2 })}\n\n`,
      `id: 3\nevent: done\ndata: ${ev(3, "done", { state: "done", cost_usd: 0, steps: 2, repairs: 0, verified: true, error: "", files_changed: 0 })}\n\n`,
    ]);
    return;
  }
  if (id === "s3") {
    await writeChunks(res, [`id: 1\nevent: warning\ndata: ${ev(1, "warning", { message: "slow" })}\n\n`]);
    return; // then nothing: the client aborts
  }
}

before(async () => {
  server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://localhost");
    const p = url.pathname;
    if (req.method === "GET" && p === "/api/health") return sendJSON(res, 200, { ok: true, version: "test" });
    if (req.headers.authorization !== `Bearer ${KEY}`) return sendJSON(res, 401, { error: "invalid or revoked API key" });
    const body = req.method === "POST" ? await readBody(req) : undefined;
    let m;
    if (req.method === "POST" && p === "/sessions") {
      seen.sessionBodies.push(body);
      if (!body?.workspace) return sendJSON(res, 400, { error: "workspace is required (absolute path to a project directory)" });
      return sendJSON(res, 201, {
        id: "ses_1", title: "", workspace: body.workspace, mode: body.mode ?? "auto", permission: "workspace-write",
        status: "idle", state: "", created_at: "t", updated_at: "t", cost_usd: 0,
      });
    }
    if (req.method === "GET" && p === "/sessions") {
      seen.limits.push(url.searchParams.get("limit"));
      if (url.searchParams.get("before") === "c1") return sendJSON(res, 200, [{ id: "older" }]);
      if (url.searchParams.get("limit") === "1") return sendJSON(res, 200, [{ id: "newer" }], { "Next-Cursor": "c1" });
      return sendJSON(res, 200, []);
    }
    if (req.method === "GET" && (m = p.match(/^\/sessions\/([^/]+)\/events$/))) {
      const id = decodeURIComponent(m[1]);
      if (!["s1", "s2", "s3"].includes(id)) return sendJSON(res, 404, { error: "session not found" });
      const afterN = Number(url.searchParams.get("after") ?? 0);
      if (url.searchParams.get("format") === "json" || !String(req.headers.accept).includes("text/event-stream")) {
        return sendJSON(res, 200, [{ session_id: id, seq: afterN + 1, type: "warning", time: "t", data: { message: "x" } }]);
      }
      return sse(req, res, id, afterN);
    }
    if (req.method === "POST" && p === "/sessions/s1/messages") return sendJSON(res, 409, { error: "session is busy; wait for the current task or cancel it" });
    if (req.method === "POST" && (m = p.match(/^\/sessions\/s1\/approvals\/([^/]+)$/))) {
      if (m[1] !== "apr_1") return sendJSON(res, 404, { error: "no pending approval with that id" });
      seen.approvals.push(body);
      return sendJSON(res, 200, { ok: true });
    }
    if (req.method === "GET" && p === "/cost") return sendJSON(res, 429, { error: "rate limit exceeded" }, { "Retry-After": "10" });
    if (req.method === "GET" && p === "/models") {
      res.writeHead(500, { "Content-Type": "text/plain" });
      return res.end("boom");
    }
    if (req.method === "GET" && p === "/files") {
      return sendJSON(res, 200, { files: [`${url.searchParams.get("workspace")}:${url.searchParams.get("q")}`] });
    }
    if (req.method === "GET" && p === "/audit") {
      if (url.searchParams.get("before") === "7") return sendJSON(res, 200, [{ id: 6 }]);
      return sendJSON(res, 200, [{ id: 7 }], { "Next-Cursor": "7" });
    }
    if (req.method === "POST" && p === "/keys") {
      seen.keyBody = body;
      return sendJSON(res, 201, { key: { id: "key_2", name: body.name, prefix: "kite_ab", created_at: "t", last_used: "t", revoked: false }, token: "kite_secret" });
    }
    return sendJSON(res, 404, { error: "not found" });
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  base = `http://127.0.0.1:${server.address().port}/`; // trailing slash on purpose
});

after(() => {
  server.closeAllConnections();
  server.close();
});

const client = () => new KiteClient({ baseUrl: base, apiKey: KEY });

test("health works without a key", async () => {
  const h = await new KiteClient({ baseUrl: base }).health();
  assert.deepEqual(h, { ok: true, version: "test" });
});

test("createSession sends the body and returns the session", async () => {
  const s = await client().createSession({ workspace: "/w", task: "fix it", mode: "fast" });
  assert.equal(s.id, "ses_1");
  assert.equal(s.workspace, "/w");
  assert.equal(s.mode, "fast");
  assert.deepEqual(seen.sessionBodies.at(-1), { workspace: "/w", task: "fix it", mode: "fast" });
});

test("listSessions passes limit", async () => {
  assert.deepEqual(await client().listSessions({ limit: 5 }), []);
  assert.equal(seen.limits.at(-1), "5");
});

test("errors carry status and server message", async () => {
  await assert.rejects(new KiteClient({ baseUrl: base, apiKey: "bad" }).createSession({ workspace: "/w" }), (e) => {
    assert.ok(e instanceof KiteError);
    assert.equal(e.status, 401);
    assert.equal(e.message, "invalid or revoked API key");
    return true;
  });
  await assert.rejects(client().createSession({ workspace: "" }), { name: "KiteError", status: 400, message: /workspace is required/ });
  await assert.rejects(client().sendMessage("s1", "more"), { status: 409, message: /busy/ });
  await assert.rejects(client().cost(), (e) => e instanceof KiteError && e.status === 429 && e.retryAfter === 10);
  await assert.rejects(client().models(), { status: 500, message: "boom" });
  await assert.rejects(client().approve("s1", "apr_nope"), { status: 404 });
});

test("stream parses SSE: multi-line data, comments, ids, CRLF, split chunks", async () => {
  const got = [];
  for await (const e of client().stream("s1")) {
    got.push(e);
    if (e.type === "done") break;
  }
  assert.deepEqual(got.map((e) => e.type), ["state", "assistant", "delta", "approval_request", "done"]);
  assert.deepEqual(got.map((e) => e.seq), [1, 2, undefined, 3, 4]);
  assert.equal(got[1].data.content, "line1\nline2");
  assert.equal(got[2].data.text, "hi");
  assert.equal(got[3].data.action.command, "rm -rf build");
  assert.equal(got[4].data.verified, true);
  assert.deepEqual(seen.afters.s1, [0]);
  // breaking out of the loop closes the connection
  await waitFor(() => seen.closed.s1 === 1);
});

test("approve and deny post the decision", async () => {
  const c = client();
  assert.deepEqual(await c.approve("s1", "apr_1"), { ok: true });
  await c.approve("s1", "apr_1", "always");
  await c.deny("s1", "apr_1");
  assert.deepEqual(seen.approvals.map((b) => b.decision), ["allow", "always", "deny"]);
});

test("stream resumes with after and reconnects after the last seq", async () => {
  const got = [];
  const t0 = Date.now();
  for await (const e of client().stream("s2", { reconnect: true, retryDelayMs: 5000 })) {
    got.push(e.seq);
    if (e.type === "done") break;
  }
  assert.deepEqual(got, [1, 2, 3]); // the duplicate 2 is skipped
  assert.ok(Date.now() - t0 < 2000, "retry: 10 should override the 5 s delay");
  assert.deepEqual(seen.afters.s2, [0, 2]);

  const resumed = [];
  for await (const e of client().stream("s2", { after: 2 })) {
    resumed.push(e.seq);
    if (e.type === "done") break;
  }
  assert.deepEqual(resumed, [3]);
  assert.equal(seen.afters.s2.at(-1), 2);
});

test("stream stops quietly on abort and closes the connection", async () => {
  const ac = new AbortController();
  const got = [];
  for await (const e of client().stream("s3", { signal: ac.signal })) {
    got.push(e.type);
    ac.abort();
  }
  assert.deepEqual(got, ["warning"]);
  await waitFor(() => seen.closed.s3 === 1);
});

test("stream throws KiteError for HTTP errors", async () => {
  await assert.rejects(async () => {
    for await (const _ of client().stream("missing", { reconnect: true })) {
      // unreachable
    }
  }, { name: "KiteError", status: 404, message: "session not found" });
});

test("events, files and keys", async () => {
  const c = client();
  const evs = await c.events("s1", { after: 7 });
  assert.equal(evs[0].seq, 8);
  assert.deepEqual(await c.files("/my app", "main"), ["/my app:main"]);
  const k = await c.createKey("ci");
  assert.equal(k.token, "kite_secret");
  assert.equal(k.key.name, "ci");
  assert.deepEqual(seen.keyBody, { name: "ci" });
  await c.createKey("t", "viewer", "acme");
  assert.deepEqual(seen.keyBody, { name: "t", role: "viewer", tenant: "acme" });
});

test("pages of sessions and audit", async () => {
  const c = client();
  const first = await c.sessionsPage({ limit: 1 });
  assert.deepEqual(first, { items: [{ id: "newer" }], next: "c1" });
  const second = await c.sessionsPage({ limit: 1, before: first.next });
  assert.deepEqual(second, { items: [{ id: "older" }] });
  const ids = [];
  for (let before; ; ) {
    const page = await c.auditPage({ before });
    ids.push(...page.items.map((r) => r.id));
    if (!(before = page.next)) break;
  }
  assert.deepEqual(ids, [7, 6]);
});

test("parseSSE: BOM, CR-only lines, id carry-over, bare field, retry, partial tail", async () => {
  const enc = new TextEncoder();
  const chunks = ["﻿id: 9\rdata: a\r", "data\r\r", "retry: 42\n\n", "event: x\ndata: b\n\n", "data: never dispatched"];
  const body = new ReadableStream({
    start(ctrl) {
      for (const c of chunks) ctrl.enqueue(enc.encode(c));
      ctrl.close();
    },
  });
  const msgs = [];
  const retries = [];
  for await (const m of parseSSE(body, (ms) => retries.push(ms))) msgs.push(m);
  assert.deepEqual(retries, [42]);
  assert.deepEqual(msgs, [
    { event: "message", data: "a\n", id: "9" },
    { event: "x", data: "b", id: "9" },
  ]);
});

test("secrets, guards and answers use the documented routes", async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    seen.push([init.method, new URL(url).pathname + new URL(url).search, init.body ? JSON.parse(init.body) : undefined]);
    return new Response(JSON.stringify({ guards: null, ok: true }), { status: 200, headers: { "content-type": "application/json" } });
  };
  const c = new KiteClient({ baseUrl: "http://kite.test", apiKey: "kite_x", fetch: fetchFn });
  await c.setSecret("github_token", "v");
  await c.deleteSecret("github_token");
  await c.answer("ses_1", "ask_1", "spaces");
  assert.deepEqual(await c.guards("/w"), []);
  await c.whatIf("ses_1", ["no_network"]);
  assert.deepEqual(seen, [
    ["PUT", "/secrets/github_token", { value: "v" }],
    ["DELETE", "/secrets/github_token", undefined],
    ["POST", "/sessions/ses_1/approvals/ask_1", { answer: "spaces" }],
    ["GET", "/guards?workspace=%2Fw", undefined],
    ["POST", "/sessions/ses_1/trajectory", { invariants: ["no_network"] }],
  ]);
});

test("apps, skills and processes use the documented routes", async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    seen.push([init.method, new URL(url).pathname + new URL(url).search, init.body ? JSON.parse(init.body) : undefined]);
    return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "content-type": "application/json" } });
  };
  const c = new KiteClient({ baseUrl: "http://kite.test", apiKey: "kite_x", fetch: fetchFn });
  await c.installPlugin("github");
  await c.setPluginEnabled("github", false);
  await c.testPlugin("github");
  await c.removePlugin("github");
  await c.skills("/w");
  await c.skill("deploy");
  await c.createSkill("deploy", "How we deploy", "/w");
  await c.processes("ses_1");
  await c.stopProcess("ses_1", "p1");
  assert.deepEqual(seen, [
    ["POST", "/plugins", { name: "github" }],
    ["PATCH", "/plugins/github", { enabled: false }],
    ["POST", "/plugins/github/test", undefined],
    ["DELETE", "/plugins/github", undefined],
    ["GET", "/skills?workspace=%2Fw", undefined],
    ["GET", "/skills/deploy", undefined],
    ["POST", "/skills", { name: "deploy", description: "How we deploy", workspace: "/w" }],
    ["GET", "/sessions/ses_1/processes", undefined],
    ["POST", "/sessions/ses_1/processes/p1/stop", undefined],
  ]);
});

test("connections use the documented routes", async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    seen.push([init.method, new URL(url).pathname, init.body ? JSON.parse(init.body) : undefined]);
    return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "content-type": "application/json" } });
  };
  const c = new KiteClient({ baseUrl: "http://kite.test", apiKey: "kite_x", fetch: fetchFn });
  await c.connections();
  await c.connectionProvider("github");
  await c.addConnection({ provider: "github", token: "t", name: "work" });
  await c.testConnection("work");
  await c.removeConnection("work");
  await c.hooks();
  await c.addHook({ name: "gh", kind: "github", workspace: "/w", task: "t" });
  await c.removeHook("gh");
  await c.schedules();
  await c.addSchedule({ name: "nightly", cron: "0 2 * * *", workspace: "/w", task: "t" });
  await c.setScheduleEnabled("nightly", false);
  await c.runSchedule("nightly");
  await c.removeSchedule("nightly");
  await c.proofs("/w");
  await c.decideProof("/w", "lesson:3", "approve", "right");
  assert.deepEqual(seen, [
    ["GET", "/connections", undefined],
    ["GET", "/connections/providers/github", undefined],
    ["POST", "/connections", { provider: "github", token: "t", name: "work" }],
    ["POST", "/connections/work/test", undefined],
    ["DELETE", "/connections/work", undefined],
    ["GET", "/hooks", undefined],
    ["POST", "/hooks", { name: "gh", kind: "github", workspace: "/w", task: "t" }],
    ["DELETE", "/hooks/gh", undefined],
    ["GET", "/schedules", undefined],
    ["POST", "/schedules", { name: "nightly", cron: "0 2 * * *", workspace: "/w", task: "t" }],
    ["PATCH", "/schedules/nightly", { enabled: false }],
    ["POST", "/schedules/nightly/run", undefined],
    ["DELETE", "/schedules/nightly", undefined],
    ["GET", "/proofs", undefined],
    ["POST", "/proofs/decide", { workspace: "/w", name: "lesson:3", decision: "approve", note: "right" }],
  ]);
});

test("accounts use the documented routes", async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    const u = new URL(url);
    seen.push([init.method, u.pathname + u.search, init.body ? JSON.parse(init.body) : undefined]);
    return new Response(JSON.stringify({ ok: true, token: "kinv_abc", path: "/#invite=kinv_abc", signins: [{ id: "s1", current: true }], users: [], invites: [], tenants: [] }), {
      status: 200,
      headers: { "content-type": "application/json" },
    });
  };
  const c = new KiteClient({ baseUrl: "http://kite.test", apiKey: "k", fetch: fetchFn });
  assert.deepEqual((await c.users()).users, []);
  assert.equal((await c.inviteUser({ email: "bob@example.com", role: "viewer", hours: 24 })).path, "/#invite=kinv_abc");
  await c.inviteUser();
  await c.resetUser("k2");
  await c.setUserRole("k2", "operator");
  await c.removeUser("k2");
  await c.withdrawInvite("i1");
  await c.linkInfo("kinv_a b");
  await c.signUp("kinv_abc", "correct horse battery");
  await c.signUp("kinv_abc", "correct horse battery", "bob@example.com");
  await c.resetPassword("kinv_r", "staple staple staple");
  assert.equal((await c.signins())[0].id, "s1");
  await c.endSignin("s1");
  assert.deepEqual(seen, [
    ["GET", "/users", undefined],
    ["POST", "/users/invite", { email: "bob@example.com", role: "viewer", hours: 24 }],
    ["POST", "/users/invite", {}],
    ["POST", "/users/k2/reset", undefined],
    ["POST", "/users/k2/role", { role: "operator" }],
    ["DELETE", "/users/k2", undefined],
    ["DELETE", "/users/invites/i1", undefined],
    ["GET", "/auth/invite?token=kinv_a+b", undefined],
    ["POST", "/auth/signup", { token: "kinv_abc", password: "correct horse battery" }],
    ["POST", "/auth/signup", { token: "kinv_abc", email: "bob@example.com", password: "correct horse battery" }],
    ["POST", "/auth/reset", { token: "kinv_r", password: "staple staple staple" }],
    ["GET", "/auth/signins", undefined],
    ["DELETE", "/auth/signins/s1", undefined],
  ]);
});

test("sign-in and machines use the documented routes", async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    seen.push([init.method, new URL(url).pathname, init.body ? JSON.parse(init.body) : undefined, init.headers["Authorization"]]);
    return new Response(JSON.stringify({ ok: true, token: "kses_1", state: "asleep" }), { status: 200, headers: { "content-type": "application/json" } });
  };
  const anon = new KiteClient({ baseUrl: "http://kite.test", fetch: fetchFn });
  const signedIn = await anon.signIn("ann@example.com", "correct horse");
  assert.equal(signedIn.token, "kses_1");
  assert.equal(anon.apiKey, undefined);
  const c = new KiteClient({ baseUrl: "http://kite.test", apiKey: signedIn.token, fetch: fetchFn });
  await c.changePassword("correct horse", "battery staple");
  await c.machine("ses_1");
  assert.equal((await c.machineAction("ses_1", "sleep")).state, "asleep");
  await c.machines();
  assert.deepEqual(seen, [
    ["POST", "/auth/password/login", { email: "ann@example.com", password: "correct horse" }, undefined],
    ["POST", "/auth/password/change", { current: "correct horse", new: "battery staple" }, "Bearer kses_1"],
    ["GET", "/sessions/ses_1/machine", undefined, "Bearer kses_1"],
    ["POST", "/sessions/ses_1/machine", { action: "sleep" }, "Bearer kses_1"],
    ["GET", "/machines", undefined, "Bearer kses_1"],
  ]);
});
