"use strict";
// Kite dashboard: plain JS, no build step, served by `kite serve`.
// Untrusted text (model output, tool output, file names, task text) is only ever inserted
// with textContent via h(). innerHTML is used solely for the constant SVG icon paths below.

const state = { key: localStorage.getItem("kite_key") || "", es: null, plugins: null, models: null };
const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
const $ = (s, r = document) => r.querySelector(s);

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

// ---------- icons (constant markup) ----------
const ICONS = {
  arrowUp: '<path d="M12 19V5M5.5 11.5 12 5l6.5 6.5"/>',
  folder: '<path d="M3.5 7.5a2 2 0 0 1 2-2h3.6l2 2.2h7.4a2 2 0 0 1 2 2v7.8a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z"/>',
  sliders: '<path d="M4 7h10M18 7h2M4 17h4M12 17h8"/><circle cx="16" cy="7" r="2"/><circle cx="10" cy="17" r="2"/>',
  shield: '<path d="M12 3.5 5 6v5.5c0 4.3 3 7.6 7 9 4-1.4 7-4.7 7-9V6z"/>',
  alert: '<path d="M12 4 2.8 19.5h18.4z"/><path d="M12 10v4.2M12 17.2v.1"/>',
  cpu: '<rect x="6" y="6" width="12" height="12" rx="2.5"/><path d="M9.5 2.5v3M14.5 2.5v3M9.5 18.5v3M14.5 18.5v3M2.5 9.5h3M2.5 14.5h3M18.5 9.5h3M18.5 14.5h3"/>',
  coins: '<ellipse cx="12" cy="7" rx="7" ry="3"/><path d="M5 7v5c0 1.7 3.1 3 7 3s7-1.3 7-3V7M5 12v5c0 1.7 3.1 3 7 3s7-1.3 7-3v-5"/>',
  more: '<circle cx="5.5" cy="12" r="1.2" fill="currentColor"/><circle cx="12" cy="12" r="1.2" fill="currentColor"/><circle cx="18.5" cy="12" r="1.2" fill="currentColor"/>',
  check: '<path d="m5 12.5 4.2 4.2L19 7"/>',
  x: '<path d="M6 6l12 12M18 6 6 18"/>',
  back: '<path d="M15 5.5 8.5 12 15 18.5"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2M12 19.5v2M4.6 4.6 6 6M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4 6 18M18 6l1.4-1.4"/>',
  moon: '<path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5z"/>',
  auto: '<circle cx="12" cy="12" r="8.5"/><path d="M12 3.5v17" /><path d="M12 3.5a8.5 8.5 0 0 1 0 17z" fill="currentColor"/>',
  logout: '<path d="M14 4.5h3.5a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H14M10 16l-4-4 4-4M6 12h10"/>',
  eye: '<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="2.8"/>',
  pencil: '<path d="m15.5 5 3.5 3.5L8.5 19H5v-3.5z"/>',
  terminal: '<path d="m5 7.5 4.5 4.5L5 16.5M12 17h7"/>',
  globe: '<circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17M12 3.5c2.5 2.6 3.5 5.4 3.5 8.5s-1 5.9-3.5 8.5c-2.5-2.6-3.5-5.4-3.5-8.5s1-5.9 3.5-8.5z"/>',
  plug: '<path d="M9 3.5v4M15 3.5v4M6.5 7.5h11v3a5.5 5.5 0 0 1-11 0zM12 16v4.5"/>',
  spark: '<path d="M12 3.5v4M12 16.5v4M3.5 12h4M16.5 12h4M6 6l2.6 2.6M15.4 15.4 18 18M6 18l2.6-2.6M15.4 8.6 18 6"/>',
  brain: '<path d="M9 4.5a3 3 0 0 0-3 3 3 3 0 0 0-1.5 5.3A3 3 0 0 0 7.5 18 2.5 2.5 0 0 0 12 19.5V5.5A2.5 2.5 0 0 0 9 4.5zM15 4.5a3 3 0 0 1 3 3 3 3 0 0 1 1.5 5.3 3 3 0 0 1-3 5.2A2.5 2.5 0 0 1 12 19.5"/>',
  route: '<circle cx="6" cy="18" r="2"/><circle cx="18" cy="6" r="2"/><path d="M8 18h6.5a3.5 3.5 0 0 0 0-7h-5a3.5 3.5 0 0 1 0-7H16"/>',
  layers: '<path d="m12 4 8.5 4.5L12 13 3.5 8.5z"/><path d="m3.5 12.5 8.5 4.5 8.5-4.5"/>',
  users: '<circle cx="9" cy="8.5" r="3.2"/><path d="M3 19c.6-3.2 3-5 6-5s5.4 1.8 6 5"/><path d="M15.5 5.6a3 3 0 0 1 0 5.8M17.5 14.3c1.8.6 3.1 2.2 3.5 4.7"/>',
  copy: '<rect x="8.5" y="8.5" width="11" height="11" rx="2.5"/><path d="M15.5 8.5V6.5a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2"/>',
  open: '<path d="M13.5 5.5h5v5M18.5 5.5l-8 8M16.5 14v4a1.5 1.5 0 0 1-1.5 1.5H7A1.5 1.5 0 0 1 5.5 18v-8A1.5 1.5 0 0 1 7 8.5h4"/>',
  stop: '<rect x="6.5" y="6.5" width="11" height="11" rx="2.5"/>',
  user: '<circle cx="12" cy="8.5" r="3.5"/><path d="M5 19.5c.8-3.6 3.6-5.5 7-5.5s6.2 1.9 7 5.5"/>',
  target: '<circle cx="12" cy="12" r="8.5"/><circle cx="12" cy="12" r="4.5"/><circle cx="12" cy="12" r=".8" fill="currentColor"/>',
};
const SVGNS = "http://www.w3.org/2000/svg";
function icon(name, cls) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("fill", "none");
  s.setAttribute("stroke", "currentColor");
  s.setAttribute("stroke-width", "1.8");
  s.setAttribute("stroke-linecap", "round");
  s.setAttribute("stroke-linejoin", "round");
  s.setAttribute("aria-hidden", "true");
  if (cls) s.setAttribute("class", cls);
  s.innerHTML = ICONS[name] || "";
  return s;
}
function tickSvg() {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 12 12");
  s.setAttribute("fill", "none");
  s.innerHTML = '<path d="M2.6 6.3 4.9 8.6 9.4 3.6" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/>';
  return s;
}

// ---------- helpers ----------
async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { "Authorization": "Bearer " + state.key, "Content-Type": "application/json", ...(opts.headers || {}) },
  });
  if (res.status === 401) { showLogin("That key was rejected. Create one with `kite keys create`."); throw new Error("unauthorized"); }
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
const pct = (v) => Math.round(Number(v || 0) * 100) + "%";
const num = (v) => Math.round(Number(v || 0)).toLocaleString();
const when = (t) => t ? new Date(t).toLocaleString() : "";
const base = (p) => (p || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || p;
function rel(t) {
  if (!t) return "";
  const s = (Date.now() - new Date(t).getTime()) / 1000;
  if (s < 45) return "just now";
  if (s < 3600) return Math.round(s / 60) + "m ago";
  if (s < 86400) return Math.round(s / 3600) + "h ago";
  if (s < 86400 * 7) return Math.round(s / 86400) + "d ago";
  return new Date(t).toLocaleDateString();
}
const tag = (text, cls, dot) => h("span", { class: "tag " + (cls || text) }, dot ? h("span", { class: "dot" }) : null, text);
const view = () => $("#view");
const debounce = (fn, ms) => { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; };
const nextFrame = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));

function toast(msg, bad) {
  const t = h("div", { class: "toast" + (bad ? " bad" : "") }, msg);
  $("#toasts").append(t);
  setTimeout(() => { t.classList.add("out"); setTimeout(() => t.remove(), 260); }, 2600);
}

function ticker(el, to, fmt) {
  const from = Number(el.dataset.v || 0);
  el.dataset.v = to;
  if (reduced || from === to) { el.textContent = fmt(to); return; }
  const t0 = performance.now(), d = 750;
  const step = (t) => {
    const p = Math.min(1, (t - t0) / d), e = 1 - Math.pow(1 - p, 3);
    el.textContent = fmt(from + (to - from) * e);
    if (p < 1) requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
}

function fold(content, open) {
  return h("div", { class: "fold" + (open ? "" : " closed") }, h("div", { class: "fold-in" }, content));
}
const setFold = (f, open) => f.classList.toggle("closed", !open);

// ---------- popover menu ----------
let openMenu = null;
function closeMenu() {
  if (!openMenu) return;
  openMenu.remove();
  openMenu = null;
  document.removeEventListener("pointerdown", onDocDown, true);
}
function onDocDown(e) { if (openMenu && !openMenu.contains(e.target)) closeMenu(); }
document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeMenu(); });
function menu(anchor, items, align) {
  closeMenu();
  const m = h("div", { class: "menu", role: "menu" });
  for (const it of items) {
    if (it === "-") { m.append(h("hr")); continue; }
    m.append(h("button", { type: "button", role: "menuitem", class: (it.on ? "on " : "") + (it.red ? "red" : ""), onclick: () => { closeMenu(); it.pick(); } },
      it.icon ? icon(it.icon, "chk") : icon("check", "chk"),
      h("span", {}, it.label, it.desc ? h("span", { class: "d" }, it.desc) : null)));
    if (it.icon) m.lastChild.firstChild.style.opacity = ".7";
  }
  document.body.append(m);
  const r = anchor.getBoundingClientRect();
  const mw = m.offsetWidth, mh = m.offsetHeight;
  let left = align === "right" ? r.right - mw : r.left;
  left = Math.max(8, Math.min(left, innerWidth - mw - 8));
  let top = r.bottom + 6, vert = "top";
  if (top + mh > innerHeight - 8) { top = Math.max(8, r.top - mh - 6); vert = "bottom"; }
  m.style.left = left + "px";
  m.style.top = top + "px";
  m.style.setProperty("--origin", vert + " " + (align === "right" ? "right" : "left"));
  openMenu = m;
  setTimeout(() => document.addEventListener("pointerdown", onDocDown, true));
}

// ---------- shell: login, theme, nav ----------
function showLogin(msg) {
  $("#login").hidden = false;
  $("#login-error").textContent = msg || "";
  view().replaceChildren();
  $("#logout").hidden = true;
  $("#nav").hidden = true;
  setTimeout(() => $("#key-input").focus(), 50);
}
$("#login-form").addEventListener("submit", (e) => {
  e.preventDefault();
  state.key = $("#key-input").value.trim();
  localStorage.setItem("kite_key", state.key);
  $("#login").hidden = true;
  route();
});
$("#logout").append(icon("logout"));
$("#logout").addEventListener("click", () => { localStorage.removeItem("kite_key"); state.key = ""; showLogin(); });

const THEMES = ["system", "light", "dark"];
function paintTheme() {
  const t = localStorage.getItem("kite_theme") || "system";
  if (t === "system") delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
  $("#theme").replaceChildren(icon(t === "light" ? "sun" : t === "dark" ? "moon" : "auto"));
  $("#theme").title = "Theme: " + t;
}
$("#theme").addEventListener("click", () => {
  const t = localStorage.getItem("kite_theme") || "system";
  localStorage.setItem("kite_theme", THEMES[(THEMES.indexOf(t) + 1) % THEMES.length]);
  paintTheme();
});
paintTheme();

function moveIndicator() {
  const nav = $("#nav"), a = nav.querySelector("a.active"), ind = nav.querySelector(".seg-ind");
  if (!a || nav.hidden) { ind.style.width = "0"; return; }
  ind.style.width = a.offsetWidth + "px";
  ind.style.transform = `translateX(${a.offsetLeft}px)`;
}
addEventListener("resize", debounce(moveIndicator, 80));

window.addEventListener("hashchange", route);
fetch("/api/health").then(r => r.json()).then(j => { $("#version").textContent = "v" + j.version; }).catch(() => {});

async function route() {
  closeMenu();
  if (state.es) { state.es.close(); state.es = null; }
  if (!state.key) return showLogin();
  $("#login").hidden = true;
  $("#logout").hidden = false;
  $("#nav").hidden = false;
  const parts = (location.hash.slice(2) || "").split("/");
  const name = parts[0] || "home";
  const navName = name === "session" || name === "sessions" ? "home" : name;
  document.querySelectorAll("#nav a").forEach(a => a.classList.toggle("active", a.dataset.view === navName));
  moveIndicator();
  const views = { home: renderHome, sessions: renderHome, new: renderHome, session: renderSession, cost: renderCost, audit: renderAudit, models: renderModels, plugins: renderPlugins, keys: renderKeys };
  try {
    await (views[name] || renderHome)(parts[1]);
    scrollTo({ top: 0 });
  } catch (err) {
    if (err.message !== "unauthorized") view().replaceChildren(h("div", { class: "card rise" }, h("p", { class: "error-text" }, err.message)));
  }
}

// ---------- prompt box ----------
const MODES = {
  auto: "Picks a model per task",
  fast: "Quickest, cheapest model",
  smart: "Flash by default, Pro when it gets hard",
  max: "Strongest model available",
  cheap: "Lowest tier, hard budget",
  local: "Ollama / vLLM only, nothing leaves the machine",
};
const PERMS = {
  "read-only": { label: "Read-only", desc: "Reads and searches; never edits or runs changing commands" },
  "ask": { label: "Ask first", desc: "Every edit and command waits for your approval" },
  "workspace-write": { label: "Edits workspace", desc: "Edits files inside the project; risky actions ask" },
  "full": { label: "Full access", desc: "No approvals inside the workspace. Denylist still applies." },
};
function loadOpts() {
  const d = { workspace: "", mode: "auto", permission: "workspace-write", model: "", budget: "" };
  try { return { ...d, ...JSON.parse(localStorage.getItem("kite_opts") || "{}") }; } catch { return d; }
}
const saveOpts = (o) => localStorage.setItem("kite_opts", JSON.stringify(o));
function recentWorkspaces(sessions) {
  let saved = [];
  try { saved = JSON.parse(localStorage.getItem("kite_wss") || "[]"); } catch { /* ignore */ }
  const all = [...saved, ...(sessions || []).map(s => s.workspace)].filter(Boolean);
  return [...new Set(all)].slice(0, 12);
}
function rememberWorkspace(ws) {
  const list = recentWorkspaces([]).filter(w => w !== ws);
  localStorage.setItem("kite_wss", JSON.stringify([ws, ...list].slice(0, 12)));
}
const AV_COLORS = ["#2f6bff", "#17a34a", "#d88a00", "#e5484d", "#8e4ec6", "#0091a8", "#c2410c", "#111113"];
const avColor = (s) => AV_COLORS[[...s].reduce((a, c) => a + c.charCodeAt(0), 0) % AV_COLORS.length];

async function loadPlugins() {
  if (!state.plugins) state.plugins = await api("/plugins").catch(() => ({ installed: [], catalog: [] }));
  return state.plugins;
}
async function loadModels() {
  if (!state.models) state.models = await api("/models").catch(() => ({ models: [] }));
  return state.models;
}

function promptBox({ placeholder, onSubmit, recent = [], compact = false, note }) {
  const o = loadOpts();
  const ta = h("textarea", { rows: 1, placeholder, "aria-label": "Task" });
  const send = h("button", { class: "send", type: "submit", disabled: true, "aria-label": "Run" }, icon("arrowUp"));
  const autosize = () => { ta.style.height = "auto"; ta.style.height = Math.min(ta.scrollHeight, 280) + "px"; };

  // project picker: slides in above the input
  const custom = h("input", { placeholder: "/path/to/project   or   C:\\Users\\me\\project", value: o.workspace });
  const pickerList = h("div", { class: "picker-list" });
  const picker = h("div", { class: "picker" },
    h("div", { class: "picker-custom" }, custom, h("button", { type: "button", class: "btn small primary", onclick: () => choose(custom.value.trim()) }, "Use")),
    h("div", { class: "picker-title" }, recent.length ? "Recent projects" : "Type the absolute path of a project directory on this machine"),
    pickerList);
  const pickerFold = fold(picker, false);
  pickerFold.classList.add("prompt-picker");
  custom.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); choose(custom.value.trim()); } });
  for (const ws of recent) {
    pickerList.append(h("button", { type: "button", class: "picker-item" + (ws === o.workspace ? " sel" : ""), onclick: () => choose(ws) },
      icon("folder"), h("span", { class: "p" }, base(ws), h("small", {}, ws))));
  }
  const togglePicker = (open) => {
    const isOpen = !pickerFold.classList.contains("closed");
    open = open == null ? !isOpen : open;
    setFold(pickerFold, open);
    if (open) setTimeout(() => custom.focus(), 120);
  };
  function choose(ws) {
    if (!ws) return;
    o.workspace = ws;
    saveOpts(o);
    wsLabel.textContent = base(ws);
    wsChip.title = ws;
    pickerList.querySelectorAll(".picker-item").forEach(b => b.classList.toggle("sel", b.querySelector("small").textContent === ws));
    togglePicker(false);
    ta.focus();
  }

  // option chips
  const wsLabel = h("span", { class: "ell" }, o.workspace ? base(o.workspace) : "Choose project");
  const wsChip = h("button", { type: "button", class: "chip", title: o.workspace || "", onclick: () => togglePicker() }, icon("folder"), wsLabel);
  const modeLabel = h("span", {}, o.mode);
  const modeChip = h("button", { type: "button", class: "chip", onclick: () => menu(modeChip, Object.entries(MODES).map(([m, d]) => ({
    label: m, desc: d, on: o.mode === m, pick: () => { o.mode = m; saveOpts(o); modeLabel.textContent = m; },
  }))) }, icon("sliders"), h("span", { class: "k" }, "Mode"), modeLabel);

  const permLabel = h("span", { class: "ell" }, PERMS[o.permission]?.label || o.permission);
  const permMenu = (anchor) => menu(anchor, Object.entries(PERMS).map(([p, d]) => ({
    label: d.label, desc: d.desc, on: o.permission === p, red: p === "full",
    pick: () => { o.permission = p; saveOpts(o); paintPerm(); },
  })));
  const front = h("button", { type: "button", class: "chip face", onclick: (e) => permMenu(e.currentTarget) }, icon("shield"), permLabel);
  const back = h("button", { type: "button", class: "chip face back", onclick: (e) => permMenu(e.currentTarget) }, icon("alert"), "Full access · no approvals");
  const flip = h("span", { class: "flip", title: "Permission" }, h("span", { class: "flip-inner" }, front, back));
  const paintPerm = () => {
    permLabel.textContent = PERMS[o.permission]?.label || o.permission;
    flip.classList.toggle("flipped", o.permission === "full");
  };
  paintPerm();

  const modelLabel = h("span", { class: "ell" }, o.model || "Router");
  const modelChip = h("button", { type: "button", class: "chip", onclick: async () => {
    const ms = await loadModels();
    menu(modelChip, [{ label: "Router decides", desc: "Routes by task, budget and provider health", on: !o.model, pick: () => { o.model = ""; saveOpts(o); modelLabel.textContent = "Router"; } }, "-",
      ...ms.models.filter(m => m.available).map(m => ({ label: m.name, desc: `${m.provider} · $${m.price.input}/$${m.price.output} per 1M`, on: o.model === m.name,
        pick: () => { o.model = m.name; saveOpts(o); modelLabel.textContent = m.name; } }))]);
  } }, icon("cpu"), modelLabel);
  const budgetLabel = h("span", {}, o.budget ? "$" + o.budget : "Default");
  const budgetChip = h("button", { type: "button", class: "chip", onclick: () => menu(budgetChip, ["", "0.10", "0.50", "1", "5"].map(b => ({
    label: b ? "$" + b + " per task" : "Config default", on: o.budget === b, pick: () => { o.budget = b; saveOpts(o); budgetLabel.textContent = b ? "$" + b : "Default"; },
  }))) }, icon("coins"), h("span", { class: "k" }, "Budget"), budgetLabel);

  // connected apps: fold away once you start typing
  const appsInner = h("div", { class: "apps-inner" }, h("span", { class: "muted", style: "font-size:12px" }, "Loading apps…"));
  const apps = fold(appsInner, true);
  apps.classList.add("apps");
  if (!compact) {
    loadPlugins().then(p => {
      const list = p.installed || [];
      appsInner.replaceChildren(h("span", { class: "muted", style: "font-size:12px;margin-right:2px" }, "Apps"),
        ...(list.length ? list.map(m => h("span", { class: "app-chip" + (m.enabled ? "" : " off") },
          h("span", { class: "av", style: `background:${avColor(m.name)}` }, m.name[0].toUpperCase()), m.name))
          : [h("span", { class: "faint", style: "font-size:12px" }, "None connected. Add one with "), h("code", {}, "kite plugin add github")]),
        h("span", { style: "flex:1" }), h("a", { href: "#/plugins", class: "muted", style: "font-size:12px" }, "Manage"));
    });
  }

  const form = h("form", { class: "prompt" });
  const row = h("div", { class: "prompt-row" });
  if (compact) {
    if (note) row.append(h("span", { class: "muted", style: "font-size:12px;padding-left:6px" }, note));
  } else {
    row.append(wsChip, modeChip, flip, modelChip, budgetChip);
  }
  row.append(h("span", { class: "spacer" }), send);
  if (!compact) form.append(pickerFold);
  form.append(ta, row);
  if (!compact) form.append(apps);

  const sync = () => {
    autosize();
    send.disabled = !ta.value.trim();
    if (!compact) setFold(apps, !ta.value.trim());
  };
  ta.addEventListener("input", sync);
  ta.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); form.requestSubmit(); }
  });
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const text = ta.value.trim();
    if (!text) return;
    if (!compact && !o.workspace) { togglePicker(true); toast("Choose a project first"); return; }
    send.disabled = true;
    try {
      await onSubmit(text, o);
      ta.value = "";
      sync();
    } catch (ex) {
      toast(ex.message, true);
      send.disabled = false;
    }
  });
  if (!compact && !o.workspace && recent.length === 0) setTimeout(() => togglePicker(true), 350);
  return { el: form, focus: () => ta.focus() };
}

// ---------- shared widgets ----------
function ring(frac, status) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 30 30");
  s.setAttribute("class", "ring " + (status || ""));
  const C = 2 * Math.PI * 12;
  const bg = document.createElementNS(SVGNS, "circle");
  const fg = document.createElementNS(SVGNS, "circle");
  for (const c of [bg, fg]) { c.setAttribute("cx", "15"); c.setAttribute("cy", "15"); c.setAttribute("r", "12"); }
  bg.setAttribute("class", "bg");
  fg.setAttribute("class", "fg");
  fg.setAttribute("stroke-dasharray", C.toFixed(2));
  fg.setAttribute("stroke-dashoffset", C.toFixed(2));
  s.append(bg, fg);
  s.set = (f, st) => {
    s.setAttribute("class", "ring " + (st || ""));
    fg.setAttribute("stroke-dashoffset", (C * (1 - Math.max(0, Math.min(1, f)))).toFixed(2));
  };
  nextFrame().then(() => s.set(frac, status));
  return s;
}

// Checklist that animates ticks: reuses list items so class changes transition.
function checklist() {
  const ul = h("ul", { class: "checklist" });
  ul.update = (steps, allDone) => {
    steps.forEach((st, i) => {
      let li = ul.children[i];
      if (!li) {
        const box = h("span", { class: "box" });
        box.append(tickSvg());
        li = h("li", { class: "pending", style: `--i:${i}` }, box, h("span", { class: "t" }));
        ul.append(li);
      }
      li.querySelector(".t").textContent = st.title;
      const status = allDone && st.status !== "skipped" ? "done" : (st.status || "pending");
      requestAnimationFrame(() => { li.className = status; });
    });
    while (ul.children.length > steps.length) ul.lastChild.remove();
  };
  return ul;
}
const stepsDone = (steps) => steps.filter(s => s.status === "done" || s.status === "skipped").length;

// Derive a card's checklist from a session's stored events.
function summarize(events) {
  let plan = null, spec = null, done = null, task = "", verify = null;
  for (const e of events) {
    const d = typeof e.data === "string" ? JSON.parse(e.data) : e.data;
    if (e.type === "plan") plan = d.steps;
    else if (e.type === "spec") spec = d.spec;
    else if (e.type === "done") done = d;
    else if (e.type === "session" && !task) task = d.task;
    else if (e.type === "verify") verify = d;
  }
  let steps = plan || [];
  let label = "Plan";
  if (!steps.length && spec && spec.postconditions && spec.postconditions.length) {
    label = "Acceptance checks";
    steps = spec.postconditions.map(c => ({ title: c.description || c.check, status: verify && verify.ok ? "done" : "pending" }));
  }
  return { steps, label, done, task, verify };
}

function statusOf(s) {
  if (s.status === "running") return "running";
  if (s.state === "done" || s.status === "done") return "done";
  if (s.state === "failed" || s.status === "failed") return "failed";
  return s.status || "idle";
}

// ---------- home ----------
async function renderHome() {
  const sessions = (await api("/sessions?limit=60")).filter(s => !s.parent_id);
  const recent = recentWorkspaces(sessions);
  const pb = promptBox({
    placeholder: "Describe a task. Kite plans it, edits, runs the checks and verifies the result…",
    recent,
    onSubmit: async (text, o) => {
      const s = await api("/sessions", { method: "POST", body: JSON.stringify({
        workspace: o.workspace, task: text, mode: o.mode, permission: o.permission, model: o.model, budget_usd: Number(o.budget || 0),
      }) });
      rememberWorkspace(o.workspace);
      location.hash = "#/session/" + s.id;
    },
  });
  const cards = h("div", { class: "cards" }, ...sessions.map((s, i) => sessionCard(s, i)));
  view().replaceChildren(
    h("div", { class: "hero stagger" },
      h("h1", {}, "What should Kite do?"),
      h("p", { class: "lead" }, "Runs on your machine. Keys and history stay local."),
      pb.el),
    h("div", { class: "section-head rise", style: "--i:3" }, h("h2", {}, "Recent tasks"), h("span", { class: "muted" }, sessions.length ? String(sessions.length) : "")),
    sessions.length ? cards : h("div", { class: "card empty rise", style: "--i:4" }, "No tasks yet. Describe one above."));
  pb.focus();
}

function sessionCard(s, i) {
  const st = statusOf(s);
  const r = ring(st === "done" || st === "failed" ? 1 : st === "running" ? .3 : 0, st);
  if (st === "running" && !reduced) r.style.animation = "spin 1.4s linear infinite";
  const bodyInner = h("div", {}, h("p", { class: "muted", style: "margin:0;font-size:12.5px" }, "Loading…"));
  const body = fold(bodyInner, false);
  body.classList.add("scard-body");
  const open = () => { location.hash = "#/session/" + s.id; };
  const moreBtn = h("button", { class: "more", "aria-label": "Task menu", onclick: (e) => {
    e.stopPropagation();
    const items = [
      { label: "Open", icon: "open", pick: open },
      { label: "Copy session ID", icon: "copy", pick: () => navigator.clipboard.writeText(s.id).then(() => toast("Copied " + s.id.slice(0, 12))) },
    ];
    if (st === "running") items.push("-", { label: "Stop run", icon: "stop", red: true, pick: () => api(`/sessions/${s.id}/cancel`, { method: "POST" }).then(() => toast("Stopping…")).catch(ex => toast(ex.message, true)) });
    menu(moreBtn, items, "right");
  } }, icon("more"));
  const card = h("div", { class: "scard rise", style: `--i:${Math.min(i, 8) + 4}` },
    h("div", { class: "scard-head", role: "button", tabindex: "0" },
      r,
      h("div", { style: "min-width:0" },
        h("div", { class: "scard-title" }, s.title || "(untitled)"),
        h("div", { class: "scard-meta" },
          tag(st, st, st === "running"),
          h("span", {}, base(s.workspace)), h("span", { class: "sep" }, "·"),
          h("span", {}, s.mode), h("span", { class: "sep" }, "·"), h("span", {}, rel(s.updated_at)))),
      h("div", { class: "scard-side" }, h("span", { class: "cost" }, usd(s.cost_usd)), moreBtn)),
    body);
  let loaded = false;
  const toggle = async () => {
    const isOpen = card.classList.toggle("open");
    setFold(body, isOpen);
    if (!isOpen || loaded) return;
    loaded = true;
    try {
      const evs = await api(`/sessions/${s.id}/events?format=json`);
      const sum = summarize(evs);
      const allDone = sum.done && sum.done.state === "done";
      const list = checklist();
      const bar = h("i");
      const n = sum.steps.length;
      const counter = h("span", { class: "muted tab", style: "font-size:12px" });
      bodyInner.replaceChildren(
        n ? h("div", {}, h("h3", { style: "margin:2px 0 4px" }, sum.label), list) : h("p", { class: "muted", style: "margin:0 0 6px;font-size:12.5px;border-top:1px solid var(--line);padding-top:10px" }, sum.task || "No plan recorded for this task."),
        n ? h("div", { class: "progress", style: "margin-top:6px" }, bar) : null,
        h("div", { class: "checklist-foot" },
          n ? counter : null,
          sum.verify ? tag(sum.verify.ok ? "verified" : "not verified", sum.verify.ok ? "ok" : "bad") : null,
          h("span", { class: "spacer" }),
          h("button", { class: "btn small primary", onclick: open }, "Open", icon("open"))));
      // render unchecked first so the ticks animate in, one after another
      list.update(sum.steps.map(x => ({ ...x, status: "pending" })));
      await nextFrame();
      list.update(sum.steps, allDone);
      const doneN = allDone ? n : stepsDone(sum.steps);
      counter.textContent = `${doneN}/${n} done`;
      bar.style.width = n ? (doneN / n * 100) + "%" : "0";
      if (n) r.set(st === "failed" ? 1 : doneN / n, st);
    } catch (ex) {
      bodyInner.replaceChildren(h("p", { class: "error-text" }, ex.message));
    }
  };
  const head = card.querySelector(".scard-head");
  head.addEventListener("click", toggle);
  head.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(); } });
  return card;
}

// ---------- session ----------
const KIND_ICON = { read: "eye", write: "pencil", exec: "terminal", network: "globe", plugin: "plug", meta: "spark" };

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
  let st = info.busy ? "running" : statusOf(s);

  const statusSlot = h("span", {}, tag(st, st, st === "running"));
  const stopBtn = h("button", { class: "btn small danger", hidden: st !== "running", onclick: () => api(`/sessions/${s.id}/cancel`, { method: "POST" }).then(() => toast("Stopping…")).catch(ex => toast(ex.message, true)) }, icon("stop"), "Stop");
  const setStatus = (x) => { st = x; statusSlot.replaceChildren(tag(x, x, x === "running")); stopBtn.hidden = x !== "running"; };

  const feed = h("div", { class: "feed" });
  const approvals = h("div", {});
  let live = null;
  const calls = new Map();

  const plan = checklist();
  const planBar = h("i");
  const planCount = h("span", { class: "muted tab", style: "font-size:12px" }, "");
  const planLabel = h("h3", {}, "Plan");
  const planEmpty = h("p", { class: "muted", style: "margin:0;font-size:12.5px" }, "The plan appears once Kite starts working.");
  let planSteps = [], planFromSpec = false;
  const paintPlan = (allDone) => {
    planEmpty.hidden = planSteps.length > 0;
    plan.update(planSteps, allDone);
    const n = planSteps.length, d = allDone ? n : stepsDone(planSteps);
    planCount.textContent = n ? `${d}/${n}` : "";
    planBar.style.width = n ? (d / n * 100) + "%" : "0";
  };

  const agentsList = h("div", { class: "agents" });
  const agentsCard = h("div", { class: "card", hidden: true }, h("div", { class: "card-head" }, icon("users"), h("h3", {}, "Agents"), h("span", { class: "muted tab", style: "font-size:12px" })), agentsList);
  const agents = new Map();
  const agentCount = () => {
    const all = [...agents.values()], busy = all.filter(a => !a.done).length;
    agentsCard.querySelector(".card-head .tab").textContent = busy ? `${busy} working` : `${all.length} done`;
  };

  const costV = h("div", { class: "v" }, "$0.00");
  const costK = h("div", { class: "k" }, "no model calls yet");
  const cacheV = h("div", { class: "v" }, "0%");
  const costModels = h("div", { style: "margin-top:10px" });
  const specPre = h("pre", { class: "spec-pre" }, "—");
  const specCard = h("div", { class: "card", hidden: true }, h("details", {}, h("summary", { style: "cursor:pointer;list-style:none" }, h("h3", { style: "display:inline" }, "Task spec "), h("span", { class: "faint", style: "font-size:12px" }, "pre/postconditions")), specPre));
  const files = h("div", { class: "files" }, h("p", { class: "muted", style: "margin:0;font-size:12.5px" }, "No file changes."));

  const follow = promptBox({
    compact: true,
    placeholder: "Follow up…",
    note: `${base(s.workspace)} · ${s.mode} · ${PERMS[s.permission]?.label || s.permission}`,
    onSubmit: async (text) => {
      await api(`/sessions/${s.id}/messages`, { method: "POST", body: JSON.stringify({ content: text }) });
      setStatus("running");
    },
  });

  view().replaceChildren(
    h("div", { class: "s-head rise" },
      h("button", { class: "icon-btn back", "aria-label": "Back", onclick: () => { location.hash = "#/"; } }, icon("back")),
      h("div", { style: "flex:1;min-width:0" },
        h("h1", {}, s.title || s.id),
        h("div", { class: "s-meta" },
          h("span", { class: "chip", title: s.workspace }, icon("folder"), h("span", { class: "ell" }, base(s.workspace))),
          h("span", { class: "chip" }, icon("sliders"), s.mode),
          s.permission === "full" ? h("span", { class: "chip", style: "background:var(--red-soft);color:var(--red)" }, icon("alert"), "Full access")
            : h("span", { class: "chip" }, icon("shield"), PERMS[s.permission]?.label || s.permission),
          h("button", { class: "chip", title: "Copy session ID", onclick: () => navigator.clipboard.writeText(s.id).then(() => toast("Copied")) }, icon("copy"), s.id.slice(0, 12)))),
      h("div", { style: "display:flex;gap:8px;align-items:center" }, statusSlot, stopBtn)),
    h("div", { class: "split" },
      h("div", { class: "rise", style: "--i:1" }, approvals, h("div", { class: "card" }, feed), h("div", { class: "follow" }, follow.el)),
      h("div", { class: "side stagger" },
        h("div", { class: "card" }, h("div", { class: "card-head" }, icon("target"), planLabel, planCount), planEmpty, plan, h("div", { class: "progress", style: "margin-top:10px" }, planBar)),
        agentsCard,
        h("div", { class: "card" }, h("div", { class: "card-head" }, icon("coins"), h("h3", {}, "Cost")),
          h("div", { style: "display:flex;gap:24px" }, h("div", { class: "mini-stat" }, costV, costK), h("div", { class: "mini-stat" }, cacheV, h("div", { class: "k" }, "cache hits"))), costModels),
        h("div", { class: "card" }, h("div", { class: "card-head" }, icon("pencil"), h("h3", {}, "Changes")), files),
        specCard)));

  const refreshCost = debounce(async () => {
    const c = await api(`/sessions/${s.id}/cost`).catch(() => null);
    if (!c || !c.total) return;
    ticker(costV, c.total.cost_usd, usd);
    ticker(cacheV, c.cache_hit_rate || 0, pct);
    costK.textContent = `${num(c.total.prompt_tokens)} in · ${num(c.total.completion_tokens)} out`;
    costModels.replaceChildren(h("table", {}, ...(c.by_model || []).map(r => h("tr", {}, h("td", {}, r.key), h("td", { class: "num muted" }, r.calls + "×"), h("td", { class: "num" }, usd(r.cost_usd))))));
  }, 250);
  const refreshChanges = debounce(async () => {
    const d = await api(`/sessions/${s.id}/diff`).catch(() => ({ files: [] }));
    if (!d.files || !d.files.length) return;
    files.replaceChildren(...d.files.map(f => h("details", { class: "file" },
      h("summary", {}, icon("pencil"), h("span", { class: "p" }, f.path), h("span", { class: "add-n" }, "+" + f.added), h("span", { class: "del-n" }, "−" + f.removed)),
      renderDiff(f.diff))));
  }, 300);

  const showApproval = (data) => {
    if (approvals.querySelector(`[data-id="${CSS.escape(data.id)}"]`)) return;
    const p = data.prediction;
    const high = p && p.risk === "high";
    const box = h("div", { class: "approval" + (high ? " high" : "") },
      h("div", { class: "a-title" }, icon("alert"), "Approval needed"),
      h("div", {}, h("code", {}, (data.action && data.action.summary) || "")),
      h("div", { class: "muted", style: "margin-top:6px;font-size:12.5px" }, data.reason),
      p ? h("div", { class: "muted", style: "margin-top:4px;font-size:12.5px" }, "Predicted: ", p.predicted_outcome || p.outcome || "", " ", tag("risk " + p.risk, high ? "bad" : p.risk === "medium" ? "warn" : "ok")) : null);
    const answer = async (d) => {
      try { await api(`/sessions/${s.id}/approvals/${data.id}`, { method: "POST", body: JSON.stringify({ decision: d }) }); box.remove(); }
      catch (ex) { toast(ex.message, true); }
    };
    box.append(h("div", { class: "a-actions" },
      h("button", { class: "btn small primary", onclick: () => answer("allow") }, "Allow once"),
      h("button", { class: "btn small", onclick: () => answer("always") }, "Always allow"),
      h("button", { class: "btn small danger", onclick: () => answer("deny") }, "Deny")));
    box.dataset.id = data.id;
    approvals.append(box);
  };

  const row = (ico, cls, ...body) => {
    const el = h("div", { class: "ev " + (cls || "") }, h("div", { class: "ev-ico" }, icon(ico)), h("div", { class: "ev-main" }, ...body));
    feed.append(el);
    return el;
  };
  const bubble = (text, user) => {
    const el = h("div", { class: "ev", style: "grid-template-columns:1fr" + (user ? ";justify-items:end" : "") }, h("div", { class: "msg" + (user ? " user" : "") }, text));
    feed.append(el);
    return el;
  };
  const stick = () => { if (innerHeight + scrollY > document.body.scrollHeight - 220) scrollTo({ top: document.body.scrollHeight }); };

  const add = (type, data, time) => {
    data = data || {};
    switch (type) {
      case "session": bubble(data.task || "", true); setStatus("running"); break;
      case "delta":
        if (!live) { live = bubble("", false); live.firstChild.classList.add("typing"); }
        live.firstChild.textContent += data.text;
        break;
      case "assistant":
        if (live) { live.remove(); live = null; }
        if (data.content && data.content.trim()) bubble(data.content, false);
        break;
      case "tool_call": {
        const el = row(KIND_ICON[data.kind] || "spark", "", h("b", {}, data.tool), " ", h("code", {}, data.summary || ""));
        if (data.id) calls.set(data.id, el);
        break;
      }
      case "tool_result": {
        const el = calls.get(data.id);
        const det = h("details", {}, h("summary", { class: "sub" }, data.denied ? "denied" : data.ok ? "output" : "failed"), h("pre", {}, data.output || ""));
        if (el) { el.classList.add(data.ok ? "ok" : "bad"); el.querySelector(".ev-main").append(det); }
        else row(data.ok ? "check" : "x", data.ok ? "ok" : "bad", h("b", {}, data.tool), det);
        break;
      }
      case "policy":
        if (data.decision === "allow") break;
        row("shield", data.decision === "deny" ? "bad" : "warn", tag(data.decision), " ", data.tool, h("div", { class: "sub" }, data.reason));
        break;
      case "approval_request": showApproval(data); break;
      case "approval":
        approvals.querySelectorAll(`[data-id="${CSS.escape(data.id)}"]`).forEach(n => n.remove());
        row("shield", data.decision === "deny" ? "bad" : "ok", "You chose ", tag(data.decision), data.reason ? h("div", { class: "sub" }, data.reason) : null);
        break;
      case "state": row("route", "quiet", `${data.from} → ${data.to}`, data.reason ? h("span", { class: "faint" }, " · " + data.reason) : null); break;
      case "route": row("cpu", "quiet", `${data.model} `, h("span", { class: "faint" }, `(${data.tier}) · ${data.reason}`)); break;
      case "fallback": row("cpu", "warn quiet", `fallback to ${data.model}`, h("div", { class: "sub" }, data.reason)); break;
      case "usage": refreshCost(); break;
      case "spec":
        specPre.textContent = data.formal || JSON.stringify(data.spec, null, 2);
        specCard.hidden = false;
        row("target", "blue", "Intent compiled: ", data.spec && data.spec.goal, h("div", { class: "sub" }, `${data.class} · ${(data.spec.postconditions || []).length} postconditions · ${(data.spec.risky_actions || []).length} risky actions`));
        if (!planSteps.length && data.spec.postconditions && data.spec.postconditions.length) {
          planFromSpec = true;
          planLabel.textContent = "Acceptance checks";
          planSteps = data.spec.postconditions.map(c => ({ title: c.description || c.check, status: "pending" }));
          paintPlan();
        }
        break;
      case "schedule": row("layers", "quiet", `Scheduler: ${data.workflow}`, h("span", { class: "faint" }, " · " + data.reason)); break;
      case "plan":
        planFromSpec = false;
        planLabel.textContent = "Plan";
        planSteps = data.steps || [];
        paintPlan();
        break;
      case "foresight": {
        const p = data.prediction || {};
        row("eye", p.risk === "high" ? "bad" : p.risk === "medium" ? "warn" : "", "World model: ", p.predicted_outcome || p.outcome || "", " ", tag("risk " + p.risk, p.risk === "high" ? "bad" : p.risk === "medium" ? "warn" : "ok"), h("div", { class: "sub" }, data.action));
        break;
      }
      case "verify":
        row(data.ok ? "check" : "x", data.ok ? "ok" : "bad", tag(data.ok ? "verified" : "verification failed", data.ok ? "ok" : "bad"), " ", data.summary || "",
          h("details", { open: !data.ok }, h("summary", { class: "sub" }, "report"), h("pre", {}, data.report || "")));
        if (planFromSpec) { planSteps = planSteps.map(x => ({ ...x, status: data.ok ? "done" : "pending" })); paintPlan(); }
        break;
      case "file_changed": row("pencil", "", h("code", {}, data.path), " ", h("span", { class: "add-n" }, "+" + data.added), " ", h("span", { class: "del-n" }, "−" + data.removed)); refreshChanges(); break;
      case "changes": refreshChanges(); break;
      case "subagent": {
        agentsCard.hidden = false;
        let a = agents.get(data.subagent);
        if (!a) {
          const ind = h("span", { class: "spinner" });
          const title = h("b", {}, data.task);
          const sub = h("span", { class: "working" }, "Working…");
          const resPre = h("pre", {});
          const body = fold(h("div", {}, resPre), false);
          const el = h("div", { class: "agent" }, h("div", { class: "agent-row", onclick: () => { if (a.done) setFold(body, body.classList.contains("closed")); } }, ind, h("span", { class: "t" }, title, sub)), body);
          a = { el, ind, sub, resPre, body, done: false };
          agents.set(data.subagent, a);
          agentsList.append(el);
        }
        if (data.event === "tool_call" && data.data) { a.sub.textContent = `${data.data.tool} ${data.data.summary || ""}`; }
        if (data.event === "result") {
          a.done = true;
          const ok = data.ok !== false;
          const doneIco = h("span", { class: "agent-done" + (ok ? "" : " bad") }, icon(ok ? "check" : "x"));
          a.ind.replaceWith(doneIco);
          a.ind = doneIco;
          a.sub.className = "";
          a.sub.textContent = ok ? `Done · ${data.steps || 0} steps · ${usd(data.cost_usd)} · tap to read` : "Failed · tap to read";
          a.resPre.textContent = data.result || "";
        }
        agentCount();
        break;
      }
      case "memory": row("brain", "blue", "Learned: ", (data.learned || []).join(" · ")); break;
      case "compact": row("layers", "quiet", `Context compacted ${num(data.tokens_before)} → ${num(data.tokens_after)} tokens`); break;
      case "warning": case "model_error": case "error": row("alert", type === "warning" ? "warn" : "bad", data.message || data.error || ""); break;
      case "done": {
        if (live) { live.remove(); live = null; }
        const ok = data.state === "done";
        row(ok ? "check" : "x", ok ? "ok" : "bad", h("b", {}, ok ? "Finished" : "Stopped: " + data.state), " ",
          h("span", { class: "muted" }, `${data.steps} steps · ${data.repairs || 0} repairs · ${data.files_changed || 0} files · ${usd(data.cost_usd)}`),
          data.error ? h("div", { class: "sub", style: "color:var(--red)" }, data.error) : null);
        setStatus(data.state === "done" ? "done" : data.state === "cancelled" ? "cancelled" : "failed");
        if (ok && planSteps.length) paintPlan(true); // marking done ticks every step
        refreshChanges();
        refreshCost();
        break;
      }
      default: return;
    }
    if (time && feed.lastChild && !feed.lastChild.querySelector(".time") && feed.lastChild.querySelector(".ev-main")) {
      feed.lastChild.querySelector(".ev-main").prepend(h("span", { class: "time" }, new Date(time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })));
    }
    stick();
  };

  refreshCost();
  refreshChanges();
  api(`/sessions/${s.id}/approvals`).then(list => list.forEach(r => showApproval({ id: r.id, action: r.action, reason: r.reason, prediction: r.prediction }))).catch(() => {});
  const es = new EventSource(`/sessions/${encodeURIComponent(s.id)}/events?token=${encodeURIComponent(state.key)}`);
  state.es = es;
  const types = ["delta", "assistant", "tool_call", "tool_result", "policy", "approval_request", "approval", "state", "route", "fallback", "usage", "spec", "schedule", "plan", "foresight", "verify", "file_changed", "changes", "subagent", "memory", "compact", "warning", "model_error", "error", "done", "session"];
  for (const t of types) es.addEventListener(t, (e) => {
    const ev = JSON.parse(e.data);
    add(ev.type, ev.data, ev.time);
  });
}

// ---------- charts ----------
const SERIES = ["var(--ink)", "#2f6bff", "#17a34a", "#d88a00", "#8e4ec6", "#0091a8", "#e5484d", "#c2410c"];

function donut(parts, centerTop, centerBottom) {
  const total = parts.reduce((a, p) => a + p.value, 0) || 1;
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 120 120");
  s.setAttribute("class", "donut");
  const R = 48, C = 2 * Math.PI * R;
  const bg = document.createElementNS(SVGNS, "circle");
  for (const [k, v] of [["cx", 60], ["cy", 60], ["r", R], ["class", "donut-bg"]]) bg.setAttribute(k, v);
  s.append(bg);
  let acc = 0;
  parts.forEach((p, i) => {
    const frac = p.value / total;
    const c = document.createElementNS(SVGNS, "circle");
    for (const [k, v] of [["cx", 60], ["cy", 60], ["r", R], ["class", "donut-seg"]]) c.setAttribute(k, v);
    c.style.stroke = p.color;
    const len = Math.max(0, frac * C - (parts.length > 1 ? 2 : 0));
    c.setAttribute("stroke-dasharray", `0 ${C}`);
    c.setAttribute("stroke-dashoffset", String(-acc * C));
    c.style.transitionDelay = (i * 90) + "ms";
    nextFrame().then(() => c.setAttribute("stroke-dasharray", `${len} ${C - len}`));
    acc += frac;
    s.append(c);
  });
  const wrap = h("div", { class: "donut-wrap" }, s, h("div", { class: "donut-center" }, h("div", { class: "v" }, centerTop), h("div", { class: "k" }, centerBottom)));
  return wrap;
}

function gauge(frac, warnAt) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 200 112");
  s.setAttribute("class", "gauge");
  const path = "M 16 100 A 84 84 0 0 1 184 100";
  const L = Math.PI * 84;
  const bg = document.createElementNS(SVGNS, "path");
  bg.setAttribute("d", path); bg.setAttribute("class", "gauge-bg");
  const fg = document.createElementNS(SVGNS, "path");
  fg.setAttribute("d", path); fg.setAttribute("class", "gauge-fg");
  const f = Math.max(0, Math.min(1, frac));
  fg.style.stroke = frac >= 1 ? "var(--red)" : frac >= warnAt ? "var(--amber)" : "var(--green)";
  fg.setAttribute("stroke-dasharray", `0 ${L}`);
  if (f === 0) fg.style.opacity = "0";
  nextFrame().then(() => fg.setAttribute("stroke-dasharray", `${f * L} ${L}`));
  // tick at the downgrade threshold
  const a = Math.PI * (1 - warnAt);
  const tick = document.createElementNS(SVGNS, "line");
  tick.setAttribute("x1", String(100 + 72 * Math.cos(a))); tick.setAttribute("y1", String(100 - 72 * Math.sin(a)));
  tick.setAttribute("x2", String(100 + 96 * Math.cos(a))); tick.setAttribute("y2", String(100 - 96 * Math.sin(a)));
  tick.setAttribute("class", "gauge-tick");
  s.append(bg, fg, tick);
  return s;
}

function barList(rows, fmt) {
  const max = Math.max(1e-9, ...rows.map(r => r.value));
  return h("div", { class: "barlist" }, ...rows.map((r, i) => h("div", { class: "barlist-row", style: `--i:${i}` },
    h("div", { class: "barlist-top" }, r.href ? h("a", { href: r.href, class: "ell" }, r.label) : h("span", { class: "ell" }, r.label), h("span", { class: "tab" }, fmt(r.value))),
    h("div", { class: "barlist-track" }, h("i", { style: `width:${(r.value / max * 100).toFixed(1)}%;animation-delay:${i * 60}ms` })))));
}

// ---------- cost ----------
async function renderCost() {
  const [c, sessions] = await Promise.all([api("/cost?days=30"), api("/sessions?limit=200").catch(() => [])]);
  const t = c.total[0] || {};
  const hit = t.prompt_tokens ? t.cached_tokens / t.prompt_tokens : 0;
  const secs = (v) => v ? (v / 1000).toFixed(1) + "s" : "—";
  const stat = (v, fmt, k, dark) => { const el = h("div", { class: "v" }, fmt(0)); ticker(el, v, fmt); return h("div", { class: "stat" + (dark ? " dark" : "") }, el, h("div", { class: "k" }, k)); };
  const titles = new Map(sessions.map(s => [s.id, s.title || s.id]));
  const budget = c.budget || {};

  // spend by model (donut)
  const models = [...c.model].sort((a, b) => b.cost_usd - a.cost_usd);
  const useTokens = models.every(m => !m.cost_usd);
  const parts = models.slice(0, 7).map((m, i) => ({ label: m.key, value: useTokens ? m.prompt_tokens + m.completion_tokens : m.cost_usd, color: SERIES[i % SERIES.length] }));
  const partTotal = parts.reduce((a, p) => a + p.value, 0);
  const modelCard = h("div", { class: "card cp" },
    h("div", { class: "cp-head" }, h("h3", {}, useTokens ? "Tokens by model" : "Spend by model"), h("span", { class: "faint" }, "30 days")),
    parts.length ? h("div", { class: "cp-donut" },
      donut(parts, useTokens ? num(partTotal) : usd(partTotal), useTokens ? "tokens" : "spent"),
      h("div", { class: "legend" }, ...parts.map(p => h("div", { class: "legend-row" },
        h("span", { class: "sw", style: `background:${p.color}` }), h("span", { class: "ell" }, p.label),
        h("span", { class: "tab muted" }, partTotal ? Math.round(p.value / partTotal * 100) + "%" : "—")))))
      : h("p", { class: "empty" }, "No usage yet."));

  // spend by task
  const sessCost = c.session.some(r => r.cost_usd > 0);
  const sVal = (r) => sessCost ? (r.cost_usd || 0) : (r.prompt_tokens + r.completion_tokens);
  const bySession = [...c.session].sort((a, b) => sVal(b) - sVal(a)).slice(0, 5);
  const taskCard = h("div", { class: "card cp" },
    h("div", { class: "cp-head" }, h("h3", {}, sessCost ? "Spend by task" : "Tokens by task"), h("span", { class: "faint" }, "top " + bySession.length)),
    bySession.length ? barList(bySession.map(r => ({ label: titles.get(r.key) || r.key, value: sVal(r), href: "#/session/" + r.key })), sessCost ? usd : num) : h("p", { class: "empty" }, "No tasks yet."));

  // budget gauge
  const daily = budget.daily_usd || 0, spent = budget.spent_today || 0, warnAt = budget.downgrade_at || 0.8;
  const frac = daily ? spent / daily : 0;
  const pctEl = h("div", { class: "v" }, "0%");
  ticker(pctEl, frac, pct);
  const budgetCard = h("div", { class: "card cp" },
    h("div", { class: "cp-head" }, h("h3", {}, "Daily budget"), h("span", { class: "faint" }, "today")),
    daily ? h("div", { class: "gauge-wrap" }, gauge(frac, warnAt), h("div", { class: "gauge-center" }, pctEl, h("div", { class: "k" }, `${usd(spent)} of ${usd(daily)}`)))
      : h("p", { class: "empty" }, "No daily budget set."),
    h("div", { class: "cp-foot" },
      h("span", {}, h("span", { class: "sw", style: "background:var(--amber)" }), `router downgrades at ${Math.round(warnAt * 100)}%`),
      h("span", { class: "muted" }, `${usd(budget.per_task_usd || 0)} per task`)));

  // daily bars
  const byDay = new Map(c.day.map(d => [d.key, d]));
  const days = [];
  for (let i = 29; i >= 0; i--) {
    const d = new Date(Date.now() - i * 86400000);
    const key = d.toISOString().slice(0, 10);
    days.push({ key, cost: (byDay.get(key) || {}).cost_usd || 0, calls: (byDay.get(key) || {}).calls || 0 });
  }
  const max = Math.max(1e-9, ...days.map(d => d.cost));
  const anyCost = days.some(d => d.cost > 0);
  const maxCalls = Math.max(1, ...days.map(d => d.calls));
  let tip = null;
  const bars = h("div", { class: "bars" }, ...days.map((d, i) => {
    const v = anyCost ? d.cost / max : d.calls / maxCalls;
    const b = h("div", { class: "b" + (v ? "" : " zero"), style: `height:${Math.max(3, v * 100)}%;animation-delay:${i * 18}ms` });
    b.addEventListener("pointerenter", () => {
      tip = h("div", { class: "tip" }, `${d.key} · ${usd(d.cost)} · ${d.calls} calls`);
      document.body.append(tip);
      const r = b.getBoundingClientRect();
      tip.style.left = Math.min(innerWidth - tip.offsetWidth - 8, Math.max(8, r.left + r.width / 2 - tip.offsetWidth / 2)) + "px";
      tip.style.top = (r.top - 34) + "px";
    });
    b.addEventListener("pointerleave", () => { if (tip) tip.remove(); tip = null; });
    return b;
  }));

  const table = (rows, label) => rows.length ? h("div", { class: "table-wrap" }, h("table", {},
    h("tr", {}, h("th", {}, label), h("th", { class: "num" }, "Calls"), h("th", { class: "num" }, "Tokens in"), h("th", { class: "num" }, "Cache hit"), h("th", { class: "num" }, "Tokens out"), h("th", { class: "num" }, "p95"), h("th", { class: "num" }, "Cost")),
    ...rows.map(r => h("tr", {}, h("td", {}, r.key), h("td", { class: "num" }, num(r.calls)), h("td", { class: "num" }, num(r.prompt_tokens)),
      h("td", { class: "num" }, pct(r.prompt_tokens ? r.cached_tokens / r.prompt_tokens : 0)), h("td", { class: "num" }, num(r.completion_tokens)),
      h("td", { class: "num muted" }, secs(r.p95_latency_ms)), h("td", { class: "num" }, usd(r.cost_usd))))))
    : h("p", { class: "empty" }, "No usage yet.");

  view().replaceChildren(
    h("div", { class: "page-hero rise" },
      h("span", { class: "eyebrow" }, "Cost control"),
      h("h1", {}, "Every token, accounted for."),
      h("p", { class: "muted" }, "Spend per model, per task and per day, priced from your local config. Cached input is billed at the provider's cache rate, so a high hit rate is money saved.")),
    h("div", { class: "grid3 stagger" }, modelCard, taskCard, budgetCard),
    h("div", { class: "band rise", style: "--i:4" },
      h("div", { class: "band-head" }, h("h2", {}, "Last 30 days"), h("p", {}, "Cheap models first, escalation only when a task needs it, and the router stays on the model that holds the cache.")),
      h("div", { class: "stats" },
        stat(t.cost_usd || 0, usd, "spent", true),
        stat(t.calls || 0, num, "model calls", true),
        stat(hit, pct, "prompt cache hit rate", true),
        h("div", { class: "stat dark" }, h("div", { class: "v" }, secs(t.p95_latency_ms)), h("div", { class: "k" }, "p95 latency"))),
      h("div", { class: "band-chart" }, h("div", { class: "band-sub" }, anyCost ? "Daily spend" : "Daily model calls"), bars,
        h("div", { class: "bars-x" }, h("span", {}, days[0].key), h("span", {}, days[days.length - 1].key)))),
    h("div", { class: "card rise", style: "--i:5;margin-top:14px" }, h("div", { class: "card-head" }, h("h3", {}, "By model")), table(c.model, "Model")),
    h("div", { class: "card rise", style: "--i:6" }, h("div", { class: "card-head" }, h("h3", {}, "By provider")), table(c.provider, "Provider")));
}

// ---------- simple list pages ----------
function pageHero(eyebrow, title, lead) {
  return h("div", { class: "page-hero rise" }, h("span", { class: "eyebrow" }, eyebrow), h("h1", {}, title), lead ? h("p", { class: "muted" }, ...[].concat(lead)) : null);
}
function tableOf(headers, rows, numCols = []) {
  return h("div", { class: "table-wrap" }, h("table", {},
    h("tr", {}, ...headers.map((t, i) => h("th", { class: numCols.includes(i) ? "num" : "" }, t))),
    ...rows));
}
function filterBar(options, current, onPick) {
  const bar = h("div", { class: "filter" });
  for (const [value, label] of options) {
    bar.append(h("button", { type: "button", class: value === current ? "on" : "", onclick: (e) => {
      bar.querySelectorAll("button").forEach(b => b.classList.remove("on"));
      e.currentTarget.classList.add("on");
      onPick(value);
    } }, label));
  }
  return bar;
}

// ---------- permissions ----------
async function renderAudit() {
  const recs = await api("/audit");
  // a decision a person answered was an "ask" at first, whatever the answer was
  const askedFirst = (r) => r.decision === "ask" || r.decided_by === "user" || r.decided_by === "api";
  const kind = (r) => r.decision === "deny" && !askedFirst(r) ? "deny" : askedFirst(r) ? "ask" : r.decision;
  const count = (d) => recs.filter(r => kind(r) === d).length;
  const byUser = recs.filter(r => r.decided_by === "user" || r.decided_by === "api").length;
  const stat = (v, k, cls) => { const el = h("div", { class: "v" + (cls ? " " + cls : "") }, "0"); ticker(el, v, num); return h("div", { class: "stat dark" }, el, h("div", { class: "k" }, k)); };
  const tools = {};
  for (const r of recs) tools[r.tool] = (tools[r.tool] || 0) + 1;
  const topTools = Object.entries(tools).sort((a, b) => b[1] - a[1]).slice(0, 5);

  const body = h("div", {});
  const paint = (f) => {
    const list = f === "all" ? recs : recs.filter(r => kind(r) === f);
    body.replaceChildren(list.length ? tableOf(["When", "Task", "Tool", "Action", "Decision", "By", "Reason", "Outcome"],
      list.map(r => h("tr", { class: "click", onclick: () => { location.hash = "#/session/" + r.session_id; } },
        h("td", { class: "muted", style: "white-space:nowrap" }, rel(r.time)), h("td", { class: "muted" }, r.session_id.slice(0, 10)),
        h("td", {}, r.tool), h("td", {}, h("code", {}, r.summary)), h("td", {}, tag(r.decision)), h("td", { class: "muted" }, r.decided_by),
        h("td", { class: "muted" }, r.reason), h("td", { class: "muted" }, r.outcome))))
      : h("p", { class: "empty" }, "Nothing here."));
  };
  paint("all");

  view().replaceChildren(
    pageHero("Policy gate", "Every action, checked before it runs.", "Kite turns each tool call into a structured action and decides it on the host, outside the model: workspace jail, protected paths, command and network rules. This is the full record."),
    h("div", { class: "band rise", style: "--i:1" },
      h("div", { class: "stats" },
        stat(recs.length, "decisions"),
        stat(count("allow"), "allowed by policy or grant", "g"),
        stat(count("ask"), "asked you first", "a"),
        stat(count("deny"), "denied by policy", "r")),
      h("div", { class: "band-grid" },
        h("div", {}, h("div", { class: "band-sub" }, "Most gated tools"),
          topTools.length ? h("div", { class: "barlist dark" }, ...topTools.map(([tool, n], i) => h("div", { class: "barlist-row", style: `--i:${i}` },
            h("div", { class: "barlist-top" }, h("span", {}, tool), h("span", { class: "tab" }, String(n))),
            h("div", { class: "barlist-track" }, h("i", { style: `width:${(n / topTools[0][1] * 100).toFixed(1)}%;animation-delay:${i * 60}ms` })))))
            : h("p", { class: "band-sub" }, "No decisions yet.")),
        h("div", {}, h("div", { class: "band-sub" }, "Guarantees"),
          h("ul", { class: "ticks" },
            h("li", {}, "The model cannot change its own permissions"),
            h("li", {}, "Deny rules apply in every mode, including full"),
            h("li", {}, "World-model predictions can only tighten a decision"),
            h("li", {}, "Secrets are redacted before the model, the UI or the disk sees them"),
            h("li", {}, `${byUser} decisions were made by a person`))))),
    h("div", { class: "card rise", style: "--i:2;margin-top:14px" },
      h("div", { class: "card-head" }, h("h3", {}, "Decisions"),
        filterBar([["all", "All"], ["ask", "Asked"], ["deny", "Denied"], ["allow", "Allowed"]], "all", paint)),
      body));
}

// ---------- models ----------
async function renderModels() {
  const m = await api("/models");
  state.models = m;
  const byName = new Map(m.models.map(x => [x.name, x]));
  const tierOrder = ["fast", "standard", "strong", "long", "local"];
  const tierDesc = { fast: "Questions and cheap steps", standard: "Everyday coding", strong: "Complex, critical or failing tasks", long: "Long-context research", local: "Ollama / vLLM, nothing leaves the machine" };
  // tier chains in their configured fallback order
  const tiers = m.tiers || {};
  if (!m.tiers) for (const x of m.models) for (const t of x.tiers || []) (tiers[t] = tiers[t] || []).push(x.name);
  const ready = m.models.filter(x => x.available).length;
  const tierCards = tierOrder.filter(t => tiers[t]).map((t, i) => h("div", { class: "card tier", style: `--i:${i}` },
    h("div", { class: "cp-head" }, h("h3", {}, t), h("span", { class: "faint" }, tierDesc[t] || "")),
    h("ol", { class: "chain" }, ...tiers[t].map(n => {
      const x = byName.get(n);
      return h("li", { class: x && x.available ? "" : "off" }, h("span", { class: "dot" }), h("span", { class: "ell" }, n),
        h("span", { class: "tab muted" }, x ? `$${x.price.input} / $${x.price.output}` : ""));
    }))));
  view().replaceChildren(
    pageHero("Router", "One runtime, any model.", [`${ready} of ${m.models.length} models ready. Default mode: `, h("b", {}, m.default_mode), ". Each tier is a fallback chain, tried top to bottom; slow or failing providers move to the back."]),
    h("div", { class: "grid3 stagger" }, ...tierCards),
    h("div", { class: "card rise", style: "--i:6;margin-top:14px" }, h("div", { class: "card-head" }, h("h3", {}, "All models"), h("span", { class: "faint" }, "USD per 1M tokens, from config.yaml — keep prices current")),
      tableOf(["Alias", "Provider", "Model", "Context", "Input", "Cached", "Output", "Tiers", ""],
        m.models.map(r => h("tr", {}, h("td", {}, h("b", {}, r.name)), h("td", { class: "muted" }, r.provider), h("td", {}, h("code", {}, r.id)), h("td", { class: "num" }, num(r.context_window)),
          h("td", { class: "num" }, "$" + r.price.input), h("td", { class: "num" }, "$" + r.price.cached_input), h("td", { class: "num" }, "$" + r.price.output),
          h("td", { class: "muted" }, (r.tiers || []).join(", ")), h("td", {}, r.available ? tag("ready", "ok") : tag("no key", "warn")))),
        [3, 4, 5, 6])));
}

// ---------- apps ----------
async function renderPlugins() {
  const p = await api("/plugins");
  state.plugins = p;
  view().replaceChildren(
    pageHero("MCP", "Connect the tools your agents need.", ["Plugins run as separate processes with the permissions their manifest declares, behind the same policy gate. Install with ", h("code", {}, "kite plugin add <name>"), "."]),
    h("div", { class: "card rise", style: "--i:1" },
      h("div", { class: "card-head" }, h("h3", {}, "Connected"), h("span", { class: "faint" }, String(p.installed.length))),
      p.installed.length ? h("div", { class: "agents" }, ...p.installed.map((m, i) => h("div", { class: "agent", style: `--i:${i}` },
        h("div", { class: "agent-row", style: "cursor:default" },
          h("span", { class: "app-av", style: `background:${avColor(m.name)}` }, m.name[0].toUpperCase()),
          h("span", { class: "t" }, h("b", {}, m.name), h("span", {}, m.description || [m.command, ...(m.args || [])].join(" "))),
          h("span", { class: "muted", style: "font-size:12px" }, (m.permissions || []).join(", ") || "no extra permissions"),
          m.enabled ? tag("on", "ok") : tag("off")))))
        : h("p", { class: "empty" }, "No apps connected yet.")),
    h("div", { class: "card rise", style: "--i:2" },
      h("div", { class: "card-head" }, h("h3", {}, "Catalog"), h("span", { class: "faint" }, "click to copy the install command")),
      h("div", { class: "catalog" }, ...p.catalog.map(n => h("button", { class: "cat", title: "kite plugin add " + n,
        onclick: () => navigator.clipboard.writeText("kite plugin add " + n).then(() => toast("Copied: kite plugin add " + n)) },
        h("span", { class: "app-av", style: `background:${avColor(n)}` }, n[0].toUpperCase()), h("span", {}, n), h("code", {}, "kite plugin add " + n))))));
}

// ---------- keys ----------
async function renderKeys() {
  const ks = await api("/keys");
  const name = h("input", { placeholder: "Key name, e.g. ci or laptop", maxlength: "60" });
  const reveal = h("div", {});
  const create = h("form", { class: "inline-form", onsubmit: async (e) => {
    e.preventDefault();
    if (!name.value.trim()) return;
    try {
      const r = await api("/keys", { method: "POST", body: JSON.stringify({ name: name.value.trim() }) });
      const code = h("code", {}, r.token);
      reveal.replaceChildren(h("div", { class: "token-box" },
        h("div", {}, h("b", {}, "Copy this key now. "), h("span", { class: "muted" }, "Only its hash is stored; it will not be shown again.")),
        h("div", { class: "token-row" }, code, h("button", { type: "button", class: "btn small primary", onclick: () => navigator.clipboard.writeText(r.token).then(() => toast("Key copied")) }, icon("copy"), "Copy"))));
      name.value = "";
      paintList(await api("/keys"));
    } catch (ex) { toast(ex.message, true); }
  } }, name, h("button", { type: "submit", class: "btn primary" }, "Create key"));
  const list = h("div", {});
  const paintList = (keys) => list.replaceChildren(tableOf(["Name", "Prefix", "Created", "Last used", "", ""],
    keys.map(k => {
      const btn = k.revoked ? null : h("button", { class: "btn small danger", onclick: (e) => menu(e.currentTarget, [
        { label: "Revoke " + k.name, desc: "Clients using this key stop working immediately", red: true, icon: "x",
          pick: () => api(`/keys/${encodeURIComponent(k.id)}/revoke`, { method: "POST" }).then(async () => { toast("Revoked " + k.name); paintList(await api("/keys")); }).catch(ex => toast(ex.message, true)) }], "right") }, "Revoke");
      return h("tr", {}, h("td", {}, h("b", {}, k.name)), h("td", {}, h("code", {}, k.prefix + "…")), h("td", { class: "muted" }, rel(k.created_at)),
        h("td", { class: "muted" }, k.last_used && !k.last_used.startsWith("0001") ? rel(k.last_used) : "never"),
        h("td", {}, k.revoked ? tag("revoked", "bad") : tag("active", "ok")), h("td", { class: "num" }, btn));
    })));
  paintList(ks);
  view().replaceChildren(
    pageHero("Access", "API keys", ["Keys for the HTTP API, the SDK and this dashboard. Only SHA-256 hashes are stored. From a terminal: ", h("code", {}, "kite keys create <name>"), "."]),
    h("div", { class: "card rise", style: "--i:1" }, create, reveal),
    h("div", { class: "card rise", style: "--i:2" }, list));
}

route();
