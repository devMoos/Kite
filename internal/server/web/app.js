"use strict";
// Kite dashboard: plain JS, no build step, served by `kite serve`.
// All untrusted text (model output, tool output, file names) is inserted with textContent.

const state = { key: localStorage.getItem("kite_key") || "", es: null };

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat()) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { "Authorization": "Bearer " + state.key, "Content-Type": "application/json", ...(opts.headers || {}) },
  });
  if (res.status === 401) { showLogin("Key rejected. Create one with `kite keys create`."); throw new Error("unauthorized"); }
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || res.statusText);
  return body;
}

const usd = (v) => {
  v = Number(v || 0);
  if (v === 0) return "$0.00";
  if (v < 0.01) return "$" + v.toFixed(4);
  if (v < 1) return "$" + v.toFixed(3);
  return "$" + v.toFixed(2);
};
const pct = (v) => (Number(v || 0) * 100).toFixed(0) + "%";
const num = (v) => Number(v || 0).toLocaleString();
const when = (t) => t ? new Date(t).toLocaleString() : "";
const pill = (text, cls) => h("span", { class: "pill " + (cls || text) }, text);
const view = () => document.getElementById("view");

function showLogin(msg) {
  document.getElementById("login").hidden = false;
  document.getElementById("login-error").textContent = msg || "";
  view().replaceChildren();
  document.getElementById("logout").hidden = true;
}

document.getElementById("login-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  state.key = document.getElementById("key-input").value.trim();
  localStorage.setItem("kite_key", state.key);
  document.getElementById("login").hidden = true;
  route();
});
document.getElementById("logout").addEventListener("click", () => {
  localStorage.removeItem("kite_key"); state.key = ""; showLogin();
});

window.addEventListener("hashchange", route);
fetch("/api/health").then(r => r.json()).then(j => { document.getElementById("version").textContent = "v" + j.version; }).catch(() => {});

async function route() {
  if (state.es) { state.es.close(); state.es = null; }
  if (!state.key) return showLogin();
  document.getElementById("login").hidden = true;
  document.getElementById("logout").hidden = false;
  const parts = (location.hash.slice(2) || "sessions").split("/");
  document.querySelectorAll("nav a").forEach(a => a.classList.toggle("active", a.dataset.view === parts[0]));
  const views = { sessions: renderSessions, session: renderSession, new: renderNew, cost: renderCost, audit: renderAudit, models: renderModels, plugins: renderPlugins, keys: renderKeys };
  try {
    await (views[parts[0]] || renderSessions)(parts[1]);
  } catch (err) {
    if (err.message !== "unauthorized") view().replaceChildren(h("div", { class: "card error" }, err.message));
  }
}

// ---------- sessions ----------
async function renderSessions() {
  const list = await api("/sessions?limit=100");
  const rows = list.map(s => h("tr", { class: "click", onclick: () => location.hash = "#/session/" + s.id },
    h("td", {}, h("div", {}, s.title || "(untitled)"), h("div", { class: "muted" }, s.workspace)),
    h("td", {}, pill(s.status)), h("td", {}, s.state), h("td", {}, s.mode), h("td", {}, s.permission),
    h("td", { class: "num" }, usd(s.cost_usd)), h("td", { class: "muted" }, when(s.updated_at))));
  view().replaceChildren(h("div", { class: "card" },
    h("div", { class: "row" }, h("h2", { style: "flex:1" }, "Sessions"), h("button", { onclick: () => location.hash = "#/new" }, "New task")),
    rows.length ? h("table", {}, h("tr", {}, ...["Task", "Status", "State", "Mode", "Permission", "Cost", "Updated"].map((t, i) => h("th", { class: i === 5 ? "num" : "" }, t))), ...rows)
      : document.getElementById("tpl-empty").content.cloneNode(true)));
}

async function renderNew() {
  const models = await api("/models").catch(() => ({ models: [] }));
  const ws = h("input", { required: true, placeholder: "/home/me/projects/app  or  C:\\Users\\me\\app", value: localStorage.getItem("kite_ws") || "" });
  const task = h("textarea", { required: true, placeholder: "Fix the login bug, run the tests and summarise the change." });
  const mode = h("select", {}, ...["auto", "fast", "smart", "max", "cheap", "local"].map(m => h("option", { value: m }, m)));
  const perm = h("select", {}, ...["workspace-write", "ask", "read-only", "full"].map(m => h("option", { value: m }, m)));
  const model = h("select", {}, h("option", { value: "" }, "router decides"), ...models.models.filter(m => m.available).map(m => h("option", { value: m.name }, m.name)));
  const budget = h("input", { type: "number", step: "0.01", min: "0", placeholder: "config default" });
  const err = h("p", { class: "error" });
  const form = h("form", { onsubmit: async (e) => {
    e.preventDefault(); err.textContent = "";
    localStorage.setItem("kite_ws", ws.value);
    try {
      const s = await api("/sessions", { method: "POST", body: JSON.stringify({ workspace: ws.value, task: task.value, mode: mode.value, permission: perm.value, model: model.value, budget_usd: Number(budget.value || 0) }) });
      location.hash = "#/session/" + s.id;
    } catch (ex) { err.textContent = ex.message; }
  } },
    h("label", {}, "Workspace (project directory on this machine)"), ws,
    h("label", {}, "Task"), task,
    h("div", { class: "grid4" },
      h("div", {}, h("label", {}, "Router mode"), mode), h("div", {}, h("label", {}, "Permission"), perm),
      h("div", {}, h("label", {}, "Model"), model), h("div", {}, h("label", {}, "Budget (USD)"), budget)),
    h("div", { class: "row", style: "margin-top:8px" }, h("button", { type: "submit" }, "Run task")), err);
  view().replaceChildren(h("div", { class: "card" }, h("h2", {}, "New task"), form));
}

function renderDiff(text) {
  const pre = h("pre", { class: "diff" });
  for (const line of (text || "").split("\n")) {
    const cls = line.startsWith("+") && !line.startsWith("+++") ? "add" : line.startsWith("-") && !line.startsWith("---") ? "del" : line.startsWith("@@") ? "hunk" : "";
    pre.append(h("span", { class: cls }, line + "\n"));
  }
  return pre;
}

async function renderSession(id) {
  const info = await api("/sessions/" + id);
  const s = info.session;
  const timeline = h("div", { class: "timeline" });
  const live = h("div", { class: "ev assistant live", hidden: true });
  const planBox = h("ol", { class: "plan" });
  const specBox = h("pre", {}, "—");
  const costBox = h("div", { class: "muted" }, "");
  const approvals = h("div", {});
  const changes = h("div", {});
  const statusPill = h("span", {}, pill(s.status));
  const cancelBtn = h("button", { class: "bad small", onclick: () => api("/sessions/" + s.id + "/cancel", { method: "POST" }) }, "Cancel");
  const msg = h("textarea", { placeholder: "Follow-up message…", style: "min-height:60px" });
  const send = h("form", { onsubmit: async (e) => {
    e.preventDefault();
    try { await api("/sessions/" + s.id + "/messages", { method: "POST", body: JSON.stringify({ content: msg.value }) }); msg.value = ""; }
    catch (ex) { alert(ex.message); }
  } }, msg, h("div", { class: "row" }, h("button", { type: "submit" }, "Send"), cancelBtn));

  view().replaceChildren(
    h("div", { class: "card" },
      h("div", { class: "row" }, h("h2", { style: "flex:1" }, s.title || s.id), statusPill),
      h("div", { class: "muted" }, `${s.workspace} · mode ${s.mode} · permission ${s.permission} · ${s.id}`)),
    h("div", { class: "split" },
      h("div", {}, h("div", { class: "card" }, h("h3", {}, "Activity"), approvals, timeline, live), h("div", { class: "card" }, send)),
      h("div", {},
        h("div", { class: "card" }, h("h3", {}, "Cost"), costBox),
        h("div", { class: "card" }, h("h3", {}, "Plan"), planBox),
        h("div", { class: "card" }, h("h3", {}, "Task spec"), specBox),
        h("div", { class: "card" }, h("h3", {}, "Changes"), changes))));

  const refreshCost = async () => {
    const c = await api("/sessions/" + s.id + "/cost").catch(() => null);
    if (!c || !c.total) { costBox.textContent = "no model calls yet"; return; }
    costBox.replaceChildren(
      h("div", { class: "stat" }, h("div", { class: "v" }, usd(c.total.cost_usd)), h("div", { class: "k" }, `${num(c.total.prompt_tokens)} in · ${num(c.total.completion_tokens)} out · cache ${pct(c.cache_hit_rate)}`)),
      h("table", {}, ...c.by_model.map(r => h("tr", {}, h("td", {}, r.key), h("td", { class: "num" }, r.calls + " calls"), h("td", { class: "num" }, usd(r.cost_usd))))));
  };
  const refreshChanges = async () => {
    const d = await api("/sessions/" + s.id + "/diff").catch(() => ({ files: [] }));
    changes.replaceChildren(...(d.files && d.files.length ? d.files.map(f => h("details", {},
      h("summary", {}, `${f.path}  +${f.added} −${f.removed}`), renderDiff(f.diff))) : [h("p", { class: "muted" }, "no file changes")]));
  };
  const showApproval = (data) => {
    const box = h("div", { class: "approval" },
      h("div", {}, h("b", {}, "Approval needed: "), data.action.summary),
      h("div", { class: "muted" }, data.reason),
      data.prediction ? h("div", { class: "muted" }, `World model: ${data.prediction.predicted_outcome} (risk ${data.prediction.risk}, confidence ${data.prediction.confidence})`) : null);
    const answer = async (d) => { await api(`/sessions/${s.id}/approvals/${data.id}`, { method: "POST", body: JSON.stringify({ decision: d }) }).catch(e => alert(e.message)); box.remove(); };
    box.append(h("div", { class: "row" }, h("button", { class: "ok small", onclick: () => answer("allow") }, "Allow once"),
      h("button", { class: "small", onclick: () => answer("always") }, "Always allow"), h("button", { class: "bad small", onclick: () => answer("deny") }, "Deny")));
    box.dataset.id = data.id;
    approvals.append(box);
  };

  const add = (type, data, time) => {
    let body = null, cls = type;
    switch (type) {
      case "delta": live.hidden = false; live.textContent += data.text; timeline.scrollTop = timeline.scrollHeight; return;
      case "reasoning": return;
      case "assistant": live.textContent = ""; live.hidden = true; body = h("div", { class: "live" }, data.content); break;
      case "tool_call": body = h("div", {}, h("b", {}, data.tool), " ", h("code", {}, data.summary)); break;
      case "tool_result": cls += data.ok ? " ok" : " bad"; body = h("details", {}, h("summary", {}, (data.ok ? "✓ " : "✗ ") + data.tool + (data.denied ? " (denied)" : "")), h("pre", {}, data.output)); break;
      case "policy": if (data.decision === "allow" && data.by === "policy") return; body = h("div", {}, pill(data.decision), " ", data.tool, " — ", data.reason); break;
      case "approval_request": showApproval(data); body = h("div", {}, "approval requested: ", data.action.summary); break;
      case "approval": approvals.querySelectorAll(`[data-id="${data.id}"]`).forEach(n => n.remove()); body = h("div", {}, pill(data.decision), " ", data.reason); break;
      case "state": body = h("div", { class: "muted" }, `state ${data.from} → ${data.to}: ${data.reason}`); break;
      case "route": body = h("div", { class: "muted" }, `model ${data.model} (${data.tier}) — ${data.reason}`); break;
      case "fallback": body = h("div", { class: "muted" }, `fallback to ${data.model}: ${data.reason}`); break;
      case "usage": refreshCost(); return;
      case "spec": specBox.textContent = data.formal || JSON.stringify(data.spec, null, 2); body = h("div", { class: "muted" }, `intent compiled (${data.class}): ${data.spec.goal}`); break;
      case "schedule": body = h("div", { class: "muted" }, `scheduler: ${data.workflow} — ${data.reason}`); break;
      case "plan": planBox.replaceChildren(...data.steps.map(st => h("li", { class: st.status }, st.title))); return;
      case "foresight": body = h("div", {}, "world model: ", data.prediction.predicted_outcome, " ", pill("risk " + data.prediction.risk, data.prediction.risk === "high" ? "bad" : "")); break;
      case "verify": body = h("details", { open: !data.ok }, h("summary", {}, pill(data.ok ? "verified" : "verify failed", data.ok ? "ok" : "bad"), " ", data.summary), h("pre", {}, data.report)); break;
      case "file_changed": refreshChanges(); body = h("div", {}, `changed ${data.path} +${data.added} −${data.removed}`); break;
      case "changes": refreshChanges(); return;
      case "subagent": body = h("div", { class: "muted" }, `subagent ${data.event}: ${data.task}`); break;
      case "memory": body = h("div", {}, "learned: ", data.learned.join("; ")); break;
      case "compact": body = h("div", { class: "muted" }, `context compacted ${num(data.tokens_before)} → ${num(data.tokens_after)} tokens`); break;
      case "warning": case "model_error": case "error": cls = "error"; body = h("div", { class: "error" }, data.message || data.error); break;
      case "done": statusPill.replaceChildren(pill(data.state)); body = h("div", {}, h("b", {}, "Finished: "), pill(data.state), ` · ${data.steps} steps · ${usd(data.cost_usd)}`, data.error ? h("div", { class: "error" }, data.error) : null); refreshChanges(); break;
      case "session": statusPill.replaceChildren(pill("running")); return;
      default: return;
    }
    timeline.append(h("div", { class: "ev " + cls }, h("div", { class: "t" }, type + " · " + (time ? new Date(time).toLocaleTimeString() : "")), body));
    timeline.scrollTop = timeline.scrollHeight;
  };

  refreshCost(); refreshChanges();
  api("/sessions/" + s.id + "/approvals").then(list => list.forEach(r => showApproval({ id: r.id, action: r.action, reason: r.reason, prediction: r.prediction }))).catch(() => {});
  const es = new EventSource(`/sessions/${encodeURIComponent(s.id)}/events?token=${encodeURIComponent(state.key)}`);
  state.es = es;
  const types = ["delta", "reasoning", "assistant", "tool_call", "tool_result", "policy", "approval_request", "approval", "state", "route", "fallback", "usage", "spec", "schedule", "plan", "foresight", "verify", "file_changed", "changes", "subagent", "memory", "compact", "warning", "model_error", "error", "done", "session"];
  for (const t of types) es.addEventListener(t, (e) => {
    const ev = JSON.parse(e.data);
    add(ev.type, ev.data, ev.time);
  });
}

// ---------- cost ----------
async function renderCost() {
  const c = await api("/cost?days=30");
  const t = c.total[0] || {};
  const hit = t.prompt_tokens ? t.cached_tokens / t.prompt_tokens : 0;
  const table = (rows, label) => rows.length ? h("table", {},
    h("tr", {}, h("th", {}, label), h("th", { class: "num" }, "Calls"), h("th", { class: "num" }, "Tokens in"), h("th", { class: "num" }, "Cache hit"), h("th", { class: "num" }, "Tokens out"), h("th", { class: "num" }, "p95 latency"), h("th", { class: "num" }, "Cost")),
    ...rows.map(r => h("tr", {}, h("td", {}, r.key), h("td", { class: "num" }, num(r.calls)), h("td", { class: "num" }, num(r.prompt_tokens)),
      h("td", { class: "num" }, pct(r.prompt_tokens ? r.cached_tokens / r.prompt_tokens : 0)), h("td", { class: "num" }, num(r.completion_tokens)),
      h("td", { class: "num" }, r.p95_latency_ms ? (r.p95_latency_ms / 1000).toFixed(1) + "s" : "—"), h("td", { class: "num" }, usd(r.cost_usd)))))
    : h("p", { class: "muted" }, "No usage yet.");
  const maxDay = Math.max(0.000001, ...c.day.map(d => d.cost_usd));
  view().replaceChildren(
    h("div", { class: "grid4" },
      h("div", { class: "stat" }, h("div", { class: "v" }, usd(t.cost_usd)), h("div", { class: "k" }, "spent, last 30 days")),
      h("div", { class: "stat" }, h("div", { class: "v" }, num(t.calls)), h("div", { class: "k" }, "model calls")),
      h("div", { class: "stat" }, h("div", { class: "v" }, pct(hit)), h("div", { class: "k" }, "prompt cache hit rate")),
      h("div", { class: "stat" }, h("div", { class: "v" }, t.p95_latency_ms ? (t.p95_latency_ms / 1000).toFixed(1) + "s" : "—"), h("div", { class: "k" }, "p95 latency"))),
    h("div", { class: "card", style: "margin-top:16px" }, h("h3", {}, "By model"), table(c.model, "Model")),
    h("div", { class: "card" }, h("h3", {}, "By provider"), table(c.provider, "Provider")),
    h("div", { class: "card" }, h("h3", {}, "By day"), c.day.length ? h("table", {}, ...c.day.map(d => h("tr", {}, h("td", { style: "width:110px" }, d.key),
      h("td", {}, h("div", { class: "bar" }, h("div", { style: `width:${(d.cost_usd / maxDay * 100).toFixed(1)}%` }))), h("td", { class: "num", style: "width:90px" }, usd(d.cost_usd))))) : h("p", { class: "muted" }, "No usage yet.")));
}

// ---------- audit ----------
async function renderAudit() {
  const recs = await api("/audit");
  view().replaceChildren(h("div", { class: "card" }, h("h2", {}, "Permission log"),
    h("p", { class: "muted" }, "Every tool call passes the host-side policy gate. This is the full record of decisions."),
    recs.length ? h("table", {}, h("tr", {}, ...["Time", "Session", "Tool", "Action", "Decision", "By", "Reason", "Outcome"].map(t => h("th", {}, t))),
      ...recs.map(r => h("tr", {}, h("td", { class: "muted" }, when(r.time)), h("td", {}, h("a", { href: "#/session/" + r.session_id }, r.session_id.slice(0, 12))),
        h("td", {}, r.tool), h("td", {}, h("code", {}, r.summary)), h("td", {}, pill(r.decision)), h("td", {}, r.decided_by), h("td", { class: "muted" }, r.reason), h("td", { class: "muted" }, r.outcome))))
      : h("p", { class: "muted" }, "No decisions recorded yet.")));
}

// ---------- models ----------
async function renderModels() {
  const m = await api("/models");
  view().replaceChildren(h("div", { class: "card" }, h("h2", {}, "Models"),
    h("p", { class: "muted" }, `Default router mode: ${m.default_mode}. Prices are USD per 1M tokens from your config.yaml — providers change prices, keep them current.`),
    h("table", {}, h("tr", {}, ...["Alias", "Provider", "Model id", "Context", "Input", "Cached", "Output", "Tiers", "Key"].map(t => h("th", {}, t))),
      ...m.models.map(r => h("tr", {}, h("td", {}, r.name), h("td", {}, r.provider), h("td", {}, h("code", {}, r.id)), h("td", { class: "num" }, num(r.context_window)),
        h("td", { class: "num" }, "$" + r.price.input), h("td", { class: "num" }, "$" + r.price.cached_input), h("td", { class: "num" }, "$" + r.price.output),
        h("td", {}, (r.tiers || []).join(", ")), h("td", {}, r.available ? pill("ready", "ok") : pill("no key", "warn")))))));
}

// ---------- plugins ----------
async function renderPlugins() {
  const p = await api("/plugins");
  view().replaceChildren(h("div", { class: "card" }, h("h2", {}, "Plugins (MCP)"),
    h("p", { class: "muted" }, "Install from the CLI: ", h("code", {}, "kite plugin add <name>"), ". Catalog: ", p.catalog.join(", ")),
    p.installed.length ? h("table", {}, h("tr", {}, ...["Name", "Command", "Permissions", "Read-only tools", "Enabled"].map(t => h("th", {}, t))),
      ...p.installed.map(m => h("tr", {}, h("td", {}, m.name, h("div", { class: "muted" }, m.description || "")), h("td", {}, h("code", {}, [m.command, ...(m.args || [])].join(" "))),
        h("td", {}, (m.permissions || []).join(", ") || "none"), h("td", { class: "muted" }, (m.readonly_tools || []).join(", ") || "none"), h("td", {}, m.enabled ? pill("on", "ok") : pill("off")))))
      : h("p", { class: "muted" }, "No plugins installed.")));
}

// ---------- keys ----------
async function renderKeys() {
  const ks = await api("/keys");
  view().replaceChildren(h("div", { class: "card" }, h("h2", {}, "API keys"),
    h("p", { class: "muted" }, "Create: ", h("code", {}, "kite keys create <name>"), " · Revoke: ", h("code", {}, "kite keys revoke <id>"), ". Only hashes are stored."),
    h("table", {}, h("tr", {}, ...["Name", "Prefix", "Created", "Last used", "Status"].map(t => h("th", {}, t))),
      ...ks.map(k => h("tr", {}, h("td", {}, k.name), h("td", {}, h("code", {}, k.prefix + "…")), h("td", { class: "muted" }, when(k.created_at)),
        h("td", { class: "muted" }, k.last_used && !k.last_used.startsWith("0001") ? when(k.last_used) : "never"), h("td", {}, k.revoked ? pill("revoked", "bad") : pill("active", "ok")))))));
}

route();
