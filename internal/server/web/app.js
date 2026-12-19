"use strict";
// Kite dashboard: plain JS, no build step, served by `kite serve`.
// Untrusted text (model output, tool output, file names, task text) is only ever inserted
// with textContent via h(). innerHTML is used solely for the constant SVG icon paths below.

// a sign-in with the identity provider comes back with a one-time code in
// the fragment; the token itself is fetched with a POST, never put in the address
const signinCode = location.hash.startsWith("#signin-code=") ? location.hash.slice(13) : "";
if (signinCode) history.replaceState(null, "", location.pathname);
// an invitation or a reset link: its token leaves the address bar at once
let pendingLink = null;
{
  const m = location.hash.match(/^#(?:invite|reset)=(kinv_[0-9a-f]+)$/);
  if (m) { pendingLink = m[1]; history.replaceState(null, "", location.pathname); }
}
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

// ---------- icons and logos (constant markup from kit.js) ----------
const SVGNS = "http://www.w3.org/2000/svg";
function icon(name, cls) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("fill", "none");
  s.setAttribute("stroke", "currentColor");
  s.setAttribute("stroke-width", "1.75");
  s.setAttribute("stroke-linecap", "round");
  s.setAttribute("stroke-linejoin", "round");
  s.setAttribute("aria-hidden", "true");
  s.setAttribute("class", cls ? "ico " + cls : "ico");
  s.innerHTML = ICONS[name] || "";
  // every stroke is one unit long, so the icon can draw itself in
  for (const c of s.children) c.setAttribute("pathLength", "1");
  return s;
}
// a few more Lucide icons (ISC) used by the composer
Object.assign(ICONS, {
  play: '<path d="M6 3.5v17l14-8.5Z"/>',
  file: '<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/>',
  bot: '<path d="M12 8V4H8"/><rect width="16" height="12" x="4" y="8" rx="2"/><path d="M2 14h2"/><path d="M20 14h2"/><path d="M15 13v2"/><path d="M9 13v2"/>',
});
// Real brand logos (see kit.js); falls back to a lettered tile when none is bundled.
const PROVIDER_LOGO = { deepseek: "deepseek", qwen: "qwen", glm: "glm", kimi: "kimi", openrouter: "openrouter", ollama: "ollama", vllm: "vllm", openai: "openai", anthropic: "anthropic", gemini: "gemini", mistral: "mistral", nvidia: "nvidia", lmstudio: "lmstudio", opencode: "opencode", "opencode-go": "opencode" };
// a model served by a router or a local server still shows whose model it is
const FAMILY_LOGO = [[/claude/i, "anthropic"], [/gpt|openai/i, "openai"], [/gemini|gemma/i, "gemini"], [/llama/i, "meta"], [/mistral|codestral|devstral|ministral|magistral/i, "mistral"], [/deepseek/i, "deepseek"], [/qwen/i, "qwen"], [/glm/i, "glm"], [/kimi|moonshot/i, "kimi"], [/nvidia|nemotron/i, "nvidia"]];
const familyLogo = (id) => { const f = FAMILY_LOGO.find(([re]) => re.test(id || "")); return f ? f[1] : ""; };
// what a pasted key looks like, before Kite asks the provider
const KEY_SHAPES = [["sk-or-", "openrouter", "OpenRouter"], ["sk-ant-", "anthropic", "Anthropic"], ["sk-proj-", "openai", "OpenAI"], ["AIza", "gemini", "Google Gemini"], ["nvapi-", "nvidia", "NVIDIA"], ["gsk_", "groq", "Groq"], ["xai-", "xai", "xAI"], ["csk-", "cerebras", "Cerebras"], ["fw_", "fireworks", "Fireworks"]];
const keyShape = (v) => KEY_SHAPES.find(([p]) => v.startsWith(p));
// the MCP project's own reference servers carry its logo
const PLUGIN_ICON = { webhook: "activity" };
for (const n of ["filesystem", "fetch", "memory", "thinking", "time"]) LOGOS[n] = LOGOS[n] || LOGOS.mcp;
// logos drawn in a dark brand colour, lightened in the dark theme so they stay visible
const DARK_INK = new Set(["sqlite", "postgres", "composio"]);
function logo(name, size = 18) {
  const el = h("span", { class: "logo" + (DARK_INK.has(name) ? " dark-ink" : ""), style: `width:${size}px;height:${size}px` });
  if (LOGOS[name]) el.innerHTML = LOGOS[name];
  else if (PLUGIN_ICON[name]) { el.classList.add("logo-icon"); el.append(icon(PLUGIN_ICON[name])); }
  else { el.classList.add("logo-letter"); el.textContent = (name || "?")[0].toUpperCase(); }
  return el;
}
const providerOf = (alias) => {
  const m = state.models && state.models.models.find(x => x.name === alias);
  return m ? m.provider : (alias || "").split("-")[0];
};
const modelLogo = (alias, size) => {
  const m = state.models && state.models.models.find(x => x.name === alias);
  const p = providerOf(alias);
  return logo(PROVIDER_LOGO[p] || familyLogo(m ? m.id : alias) || p, size);
};
const logoRow = (names) => h("span", { class: "logo-row" }, ...names.map(n => h("span", { class: "app-dot" }, logo(n, 14))));
// The model servers running on this computer, asked again at most every 20 s.
let localScan = { at: 0, p: null };
function scanLocal(force) {
  if (force || !localScan.p || Date.now() - localScan.at > 20000) {
    localScan = { at: Date.now(), p: api("/setup/local").catch(() => ({ servers: [], running: 0 })) };
  }
  return localScan.p;
}
const serverLogo = (name, size) => logo(PROVIDER_LOGO[name] || name, size);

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
  if (res.status === 401) {
    // a sign-in that has ended is forgotten, so the page asks once and not at every request
    const account = state.key.startsWith("kses_");
    if (account) { localStorage.removeItem("kite_key"); state.key = ""; }
    showLogin(account ? "Your sign-in has ended. Sign in again." : "That key was rejected. Create one with `kite keys create`.");
    throw new Error("unauthorized");
  }
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || res.statusText);
  return body;
}
// EventSource cannot send an Authorization header. The stream is opened with
// a short-lived token made for streams, so the API key never appears in a
// URL (and so not in server logs or browser history). The token expires, so
// a dropped stream asks for a new one and resumes after the last event seen.
function openStream(path, attach) {
  let es = null, closed = false, last = 0, timer = null;
  const again = (ms) => { if (!closed) timer = setTimeout(connect, ms); };
  const connect = async () => {
    if (closed) return;
    let tok;
    try { tok = (await api("/auth/stream-token", { method: "POST" })).stream_token; } catch (ex) { if (ex.message !== "unauthorized") again(4000); return; }
    if (closed) return;
    es = new EventSource(`${path}?stream_token=${encodeURIComponent(tok)}` + (last ? `&after=${last}` : ""));
    attach(es, (e) => { const id = Number(e.lastEventId); if (id > last) last = id; });
    es.onerror = () => { es.close(); again(3000); };
  };
  connect();
  return { close() { closed = true; clearTimeout(timer); if (es) es.close(); } };
}
const usd = (v) => {
  v = Number(v || 0);
  if (v === 0) return "$0.00";
  if (v < 0.01) return "$" + v.toFixed(4);
  if (v < 1) return "$" + v.toFixed(3);
  return "$" + v.toFixed(2);
};
const pct = (v) => Math.round(Number(v || 0) * 100) + "%";
// The page is in English, so dates and numbers are too, whatever the system
// language; only the 12 or 24 hour clock follows the system.
const HOURS = new Intl.DateTimeFormat([], { hour: "numeric" }).resolvedOptions().hourCycle || "h23";
const clock = (t) => new Date(t).toLocaleTimeString("en", { hour: "2-digit", minute: "2-digit", hourCycle: HOURS });
const day = (t) => new Date(t).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric" });
const num = (v) => Math.round(Number(v || 0)).toLocaleString("en-US");
const when = (t) => t ? day(t) + ", " + clock(t) : "";
const fmtDur = (ms) => { const x = Math.max(0, Math.round(ms / 1000)); return x < 60 ? x + "s" : x < 3600 ? `${Math.floor(x / 60)}m ${x % 60}s` : `${Math.floor(x / 3600)}h ${Math.floor(x % 3600 / 60)}m`; };
const base = (p) => (p || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || p;
function rel(t) {
  if (!t) return "";
  const s = (Date.now() - new Date(t).getTime()) / 1000;
  if (s < 45) return "just now";
  if (s < 3600) return Math.round(s / 60) + "m ago";
  if (s < 86400) return Math.round(s / 3600) + "h ago";
  if (s < 86400 * 7) return Math.round(s / 86400) + "d ago";
  return day(t);
}
const tag = (text, cls, dot) => h("span", { class: "tag " + (cls || text), "data-tip-key": text }, dot ? h("span", { class: "dot" }) : null, text);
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
  const m = openMenu;
  openMenu = null;
  document.removeEventListener("pointerdown", onDocDown, true);
  if (reduced) { m.remove(); return; }
  // it leaves the way it came, and takes no more clicks meanwhile
  m.classList.add("out");
  setTimeout(() => m.remove(), 140);
}
function onDocDown(e) { if (openMenu && !openMenu.contains(e.target)) closeMenu(); }
document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeMenu(); });
function menu(anchor, items, align, title) {
  closeMenu();
  const m = h("div", { class: "menu", role: "menu" });
  if (title) m.append(h("div", { class: "menu-title" }, title));
  for (const it of items) {
    if (it === "-") { m.append(h("hr")); continue; }
    m.append(h("button", { type: "button", role: "menuitem", class: (it.on ? "on " : "") + (it.red ? "red" : ""), onclick: () => { closeMenu(); it.pick(); } },
      it.icon ? icon(it.icon, "lead") : null,
      it.logo || null,
      h("span", { class: "menu-t" }, it.label, it.desc ? h("span", { class: "d" }, it.desc) : null),
      it.on ? icon("check", "menu-sel") : null));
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
// Pages that share a sidebar entry, shown as tabs above the page.
const NAV_OF = { harness: "agents", session: "home", sessions: "home", new: "home", cost: "stats", plugins: "connections", models: "settings", keys: "settings", secrets: "settings", skills: "settings", proof: "settings", people: "settings" };
const SUBNAV = {
  connections: [["connections", "Services"], ["plugins", "MCP apps"]],
  settings: [["settings", "General"], ["models", "Models"], ["secrets", "Secrets"], ["skills", "Skills"], ["proof", "Learned"], ["people", "People"], ["keys", "Access keys"]],
};
const SUBNAV_TITLE = { connections: "Integrations", settings: "Settings" };
function paintSubnav(name) {
  const tabs = SUBNAV[NAV_OF[name] || name];
  const bar = $("#subnav");
  bar.hidden = !tabs;
  if (!tabs) return bar.replaceChildren();
  bar.replaceChildren(h("h1", { class: "subnav-title" }, SUBNAV_TITLE[NAV_OF[name] || name]),
    h("div", { class: "subnav-tabs" }, ...tabs.map(([v, label]) => h("a", { href: "#/" + v, class: v === name ? "on" : "", "aria-current": v === name ? "page" : null }, label))));
}
// ---------- signing in ----------
// One card, several views: sign in with an account, connect with an API
// key, create the account of an invitation, set a new password with a reset
// link. Accounts are handed out (an admin invites, in Settings > People or
// with `kite users invite`), so there is no form that registers on its own.
Object.assign(ICONS, {
  eye: '<path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/>',
  eyeOff: '<path d="M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"/><path d="M14.084 14.158a3 3 0 0 1-4.242-4.242"/><path d="M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"/><path d="m2 2 20 20"/>',
  users: '<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/>',
  link: '<path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/>',
  monitor: '<rect width="20" height="14" x="2" y="3" rx="2"/><path d="M8 21h8"/><path d="M12 17v4"/>',
  phone: '<rect width="14" height="20" x="5" y="2" rx="2"/><path d="M12 18h.01"/>',
});
const login = { view: "", accounts: false, minPass: 10, sso: null, link: pendingLink, info: null };
const LINK_RE = /kinv_[0-9a-f]{16,}/;
function signedIn(token, email) {
  state.key = token; localStorage.setItem("kite_key", token);
  if (email) localStorage.setItem("kite_email", email);
  login.link = null; login.info = null;
  $("#login").hidden = true;
  route();
}
// post sends a form of the sign-in card and returns the answer, or throws
// what the server said.
async function loginPost(path, body) {
  const res = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const j = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(j.error || "That did not work. Try again.");
  return j;
}
// A password field with a button that shows what was typed, and a note when
// Caps Lock is on.
function passField(id, label, auto) {
  const input = h("input", { id, type: "password", autocomplete: auto, required: true });
  const eye = h("button", { type: "button", class: "pass-eye", "aria-label": "Show the password", "aria-pressed": "false", onclick: () => {
    const show = input.type === "password";
    input.type = show ? "text" : "password";
    eye.setAttribute("aria-pressed", String(show));
    eye.setAttribute("aria-label", show ? "Hide the password" : "Show the password");
    eye.replaceChildren(icon(show ? "eyeOff" : "eye"));
    input.focus();
  } }, icon("eye"));
  const caps = h("small", { class: "pass-caps", hidden: true }, "Caps Lock is on");
  input.addEventListener("keyup", (e) => { if (e.getModifierState) caps.hidden = !e.getModifierState("CapsLock"); });
  input.addEventListener("blur", () => { caps.hidden = true; });
  return { input, node: h("div", { class: "lf" }, h("label", { for: id }, label), h("div", { class: "pass-wrap" }, input, eye), caps) };
}
// How much a password holds, 0 to 4, by its length and by what it is made of.
function passScore(p) {
  if (p.length < login.minPass) return 0;
  const kinds = [/[a-z]/, /[A-Z]/, /\d/, /[^A-Za-z0-9]/].filter(re => re.test(p)).length;
  const words = p.trim().split(/\s+/).length;
  return Math.min(4, 1 + (p.length >= 14 ? 1 : 0) + (p.length >= 20 ? 1 : 0) + (kinds >= 3 || words >= 4 ? 1 : 0));
}
// The two fields and the meter that every "choose a password" form has.
function newPassword() {
  const a = passField("np-pass", "Password", "new-password");
  const b = passField("np-again", "Password again", "new-password");
  a.input.minLength = login.minPass;
  const bars = [0, 1, 2, 3].map(() => h("i", {}));
  const note = h("span", {}, "At least " + login.minPass + " characters. A few words in a row work well.");
  const meter = h("div", { class: "pass-meter", "aria-live": "polite" }, h("div", { class: "pass-bars" }, ...bars), note);
  a.input.addEventListener("input", () => {
    const n = passScore(a.input.value);
    bars.forEach((el, i) => el.classList.toggle("on", i < n));
    meter.dataset.n = n;
    note.textContent = !a.input.value ? "At least " + login.minPass + " characters. A few words in a row work well."
      : n === 0 ? (login.minPass - a.input.value.length) + " more to go" : ["", "Enough", "Good", "Strong", "Very strong"][n];
  });
  return { nodes: [a.node, meter, b.node], value: () => a.input.value, first: a.input,
    check: () => a.input.value.length < login.minPass ? "The password needs at least " + login.minPass + " characters." : a.input.value !== b.input.value ? "The two passwords differ." : "" };
}
function paintLogin(viewName, dir) {
  login.view = viewName;
  const card = $("#login-card");
  const error = h("p", { class: "error-text", role: "alert" });
  const fail = (ex, focus) => {
    error.textContent = ex.message || String(ex);
    card.classList.remove("shake"); void card.offsetWidth; card.classList.add("shake");
    if (focus) focus.select();
  };
  const go = (v, back) => () => paintLogin(v, back ? "back" : "fwd");
  const linkBtn = (label, onclick) => h("button", { type: "button", class: "login-link", onclick }, label);
  // submit runs a form's request with its button busy
  const submit = (btn, busy, fn, focus) => async (e) => {
    e.preventDefault();
    const idle = btn.textContent;
    btn.disabled = true; btn.textContent = busy; error.textContent = "";
    try { await fn(); } catch (ex) { fail(ex, focus && focus()); } finally { btn.disabled = false; btn.textContent = idle; }
  };
  const sso = login.sso ? h("a", { class: "btn sso", href: "/auth/oidc/login" }, icon("shield"), login.sso) : null;
  const or = sso ? h("div", { class: "login-or" }, h("span", {}, "or")) : null;
  const leave = state.key ? linkBtn("Stay signed in", () => { login.link = null; $("#login").hidden = true; route(); }) : null;
  let title, sub, body, foot, focus;

  if (viewName === "signin") {
    const email = h("input", { id: "pw-email", type: "email", autocomplete: "username", placeholder: "you@example.com", required: true, value: localStorage.getItem("kite_email") || "" });
    const pass = passField("pw-pass", "Password", "current-password");
    const btn = h("button", { type: "submit", class: "btn primary", id: "pw-submit" }, "Sign in");
    title = "Sign in to Kite"; sub = "With the account an admin of this Kite gave you.";
    body = h("form", { class: "login-fields", onsubmit: submit(btn, "Signing in…", async () => {
      const j = await loginPost("/auth/password/login", { email: email.value, password: pass.input.value });
      signedIn(j.token, j.email);
    }, () => pass.input) },
      h("div", { class: "lf" }, h("label", { for: "pw-email" }, "Email"), email), pass.node,
      h("div", { class: "login-row" }, linkBtn("Forgot your password?", go("forgot"))), btn, or, sso);
    foot = [linkBtn("I have an invitation", go("code")), linkBtn("Use an API key", go("key"))];
    focus = email.value ? pass.input : email;
  } else if (viewName === "key") {
    const key = h("input", { id: "key-input", type: "password", placeholder: "kite_…", autocomplete: "off", required: true, class: "mono" });
    const btn = h("button", { type: "submit", class: "btn primary" }, "Connect");
    title = "Connect to your Kite"; sub = null;
    body = h("form", { class: "login-fields", onsubmit: (e) => { e.preventDefault(); signedIn(key.value.trim()); } },
      h("p", { class: "muted login-note" }, "Paste an API key. Create one with ", h("code", {}, "kite keys create dashboard"), ". It stays in this browser."),
      h("div", { class: "lf" }, h("label", { for: "key-input" }, "API key"), key), btn, or, sso);
    foot = [login.accounts ? linkBtn("Sign in with email and password", go("signin", true)) : null, linkBtn("I have an invitation", go("code"))];
    focus = key;
  } else if (viewName === "code") {
    const code = h("input", { id: "inv-code", type: "text", autocomplete: "off", spellcheck: "false", placeholder: "https://…/#invite=kinv_…", required: true, class: "mono" });
    const btn = h("button", { type: "submit", class: "btn primary" }, "Continue");
    title = "Use an invitation"; sub = "Paste the link or the code you were sent. A reset link goes here too.";
    body = h("form", { class: "login-fields", onsubmit: submit(btn, "Checking…", async () => {
      const m = code.value.match(LINK_RE);
      if (!m) throw new Error("That is not an invitation: its code starts with kinv_.");
      await openLink(m[0]);
    }, () => code) }, h("div", { class: "lf" }, h("label", { for: "inv-code" }, "Invitation"), code), btn);
    foot = [linkBtn("Back to sign in", go(login.accounts ? "signin" : "key", true))];
    focus = code;
  } else if (viewName === "create") {
    const fixed = !!login.info.email;
    const email = h("input", { id: "su-email", type: "email", autocomplete: "username", placeholder: "you@example.com", required: true, value: login.info.email || "", readOnly: fixed });
    const pw = newPassword();
    const btn = h("button", { type: "submit", class: "btn primary" }, "Create account");
    title = "Create your account";
    sub = h("span", {}, "You were invited to this Kite as ", h("b", {}, ROLE_WORD[login.info.role] || login.info.role), ". ", ROLE_CAN[login.info.role] || "");
    body = h("form", { class: "login-fields", onsubmit: submit(btn, "Creating…", async () => {
      const bad = pw.check();
      if (bad) throw new Error(bad);
      const j = await loginPost("/auth/signup", { token: login.link, email: email.value, password: pw.value() });
      toast("Welcome to Kite");
      signedIn(j.token, j.email);
    }) }, h("div", { class: "lf" }, h("label", { for: "su-email" }, "Email"), email, fixed ? h("small", { class: "faint" }, "The invitation is for this address.") : null), ...pw.nodes, btn);
    foot = [linkBtn("I already have an account", go(login.accounts ? "signin" : "key", true)), leave];
    focus = fixed ? pw.first : email;
  } else if (viewName === "reset") {
    const pw = newPassword();
    const btn = h("button", { type: "submit", class: "btn primary" }, "Set password and sign in");
    title = "Choose a new password";
    sub = h("span", {}, "For ", h("b", {}, login.info.email), ". Every device signed in to this account is signed out.");
    body = h("form", { class: "login-fields", onsubmit: submit(btn, "Saving…", async () => {
      const bad = pw.check();
      if (bad) throw new Error(bad);
      const j = await loginPost("/auth/reset", { token: login.link, password: pw.value() });
      toast("Password changed");
      signedIn(j.token, j.email);
    }) }, h("input", { type: "email", autocomplete: "username", value: login.info.email, hidden: true, readOnly: true }), ...pw.nodes, btn);
    foot = [linkBtn("Back to sign in", go(login.accounts ? "signin" : "key", true)), leave];
    focus = pw.first;
  } else if (viewName === "forgot") {
    title = "Forgot your password?"; sub = "Kite sends no email, so a person resets it for you.";
    body = h("div", { class: "login-steps" },
      h("div", { class: "login-step" }, h("i", {}, "1"), h("div", {}, h("b", {}, "Ask an admin of this Kite for a reset link"), h("div", { class: "muted" }, "They make one in Settings, under People."))),
      h("div", { class: "login-step" }, h("i", {}, "2"), h("div", {}, h("b", {}, "Or make one on the server"), h("code", { class: "login-cmd" }, "kite users reset you@example.com"))),
      h("div", { class: "login-step" }, h("i", {}, "3"), h("div", {}, h("b", {}, "Open the link"), h("div", { class: "muted" }, "It works once, for a day, and lets you choose a new password."))),
      h("button", { type: "button", class: "btn primary", onclick: go("code") }, "I have a reset link"));
    foot = [linkBtn("Back to sign in", go("signin", true))];
  } else if (viewName === "gone") {
    title = "This link no longer works"; sub = "It was used already, was withdrawn, or has run out. Ask whoever sent it for a new one.";
    body = h("div", { class: "login-fields" }, h("button", { type: "button", class: "btn primary", onclick: go(login.accounts ? "signin" : "key", true) }, "Go to sign in"));
    foot = [linkBtn("Paste another link", go("code")), leave];
  }
  const inner = h("div", { class: "login-view" + (dir ? " from-" + dir : "") },
    h("div", { class: "login-mark" }, glassMark(72)), h("h1", { id: "login-title" }, title),
    sub ? h("p", { class: "muted login-sub" }, sub) : null, body, error,
    h("div", { class: "login-foot" }, ...(foot || []).filter(Boolean)));
  card.replaceChildren(inner);
  if (focus && !$("#login").hidden) setTimeout(() => focus.focus(), 60);
}
const ROLE_WORD = { admin: "an admin", operator: "an operator", viewer: "a viewer" };
const ROLE_CAN = { admin: "You can change everything, and invite others.", operator: "You can start tasks and answer them.", viewer: "You can read, and nothing else." };
// openLink asks the server what a link is for and shows its form.
async function openLink(token) {
  const res = await fetch("/auth/invite", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token }) });
  const j = await res.json().catch(() => ({}));
  if (res.status === 404) { login.link = null; return paintLogin("gone", "fwd"); }
  if (!res.ok) throw new Error(j.error || "The link could not be checked. Try again.");
  login.link = token; login.info = j;
  if (j.min_password) login.minPass = j.min_password;
  paintLogin(j.kind === "reset" ? "reset" : "create", "fwd");
}
function showLogin(msg) {
  const wasOpen = !$("#login").hidden && !!$("#login-card").firstChild;
  $("#subnav").hidden = true;
  $("#login").hidden = false;
  view().replaceChildren();
  $("#logout").hidden = true;
  $("#sidebar").hidden = true;
  if (login.link && !login.info) {
    paintLogin("code");
    openLink(login.link).catch(ex => { $("#login-card .error-text").textContent = ex.message; });
  } else if (!wasOpen) {
    // a card that is open keeps what was typed into it
    paintLogin(login.info ? (login.info.kind === "reset" ? "reset" : "create") : login.accounts ? "signin" : "key");
  }
  if (msg) $("#login-card .error-text").textContent = msg;
}
$("#help").addEventListener("click", () => quick($("#help"), [
  { icon: "spark", label: "Tutorial", pick: () => openTour() },
  { icon: "play", label: "Trailer", pick: () => openTrailer() },
  { icon: "search", label: "Search", pick: () => $("#side-search").click() },
]));
$("#logout").append(icon("logout"));
$("#logout").addEventListener("click", () => {
  if (state.key.startsWith("kses_")) fetch("/auth/oidc/signout", { method: "POST", headers: { "Authorization": "Bearer " + state.key } }).catch(() => {});
  localStorage.removeItem("kite_key"); state.key = ""; stopNotifs(); showLogin();
});
// what this server offers: accounts with a password, single sign-on
const loginReady = Promise.all([
  fetch("/auth/oidc").then(r => r.json()).then(j => { if (j.enabled) login.sso = j.label || "Sign in with SSO"; }).catch(() => {}),
  fetch("/auth/password").then(r => r.json()).then(j => { login.accounts = !!j.enabled; if (j.min_password) login.minPass = j.min_password; }).catch(() => {}),
]).then(() => {
  // the card was painted before the answers came: paint the view they call for
  if (!$("#login").hidden && (login.view === "key" || login.view === "signin") && !$("#login-card input")?.value) paintLogin(login.accounts ? "signin" : "key");
});

// memory of a machine, in the unit a person reads
function machineMem(n) { return n >= 1 << 30 ? (n / (1 << 30)).toFixed(1) + " GB" : Math.max(1, Math.round(n / (1 << 20))) + " MB"; }

// ---------- notifications: a bell, a live stream, optional desktop alerts ----------
const notif = { items: [], unread: 0, es: null, pop: null };
const NOTIF_ICON = { approval: "shield", done: "check", failed: "x", violation: "alert", deferred: "clock", update: "spark" };
const bellCount = h("span", { class: "bell-n", hidden: true });
$("#bell").append(icon("bell"), bellCount);
function paintBell() {
  bellCount.hidden = !notif.unread;
  bellCount.textContent = notif.unread > 9 ? "9+" : String(notif.unread);
  if (notif.pop) paintNotifs();
}
function closeNotifs() { if (notif.pop) { notif.pop.remove(); notif.pop = null; $("#bell").setAttribute("aria-expanded", "false"); } }
async function markRead(ids) {
  await api("/notifications/read", { method: "POST", body: JSON.stringify({ ids: ids || [] }) }).catch(() => {});
  for (const n of notif.items) if (!ids || ids.includes(n.id)) n.read = true;
  notif.unread = notif.items.filter(n => !n.read).length;
  paintBell();
}
function paintNotifs() {
  const desk = "Notification" in window && Notification.permission === "granted" && localStorage.getItem("kite_desktop") === "1";
  const sw = h("button", { type: "button", class: "switch" + (desk ? " on" : ""), role: "switch", "aria-checked": String(desk), "aria-label": "Desktop alerts", onclick: async () => {
    if (desk) localStorage.removeItem("kite_desktop");
    else if (!("Notification" in window)) return toast("This browser has no desktop alerts", true);
    else if ((await Notification.requestPermission()) === "granted") localStorage.setItem("kite_desktop", "1");
    else toast("Desktop alerts are blocked in the browser settings", true);
    paintNotifs();
  } });
  notif.pop.replaceChildren(
    h("div", { class: "notif-head" }, h("b", {}, "Notifications"), h("span", { class: "spacer" }),
      notif.unread ? h("button", { type: "button", class: "foot-btn", onclick: () => markRead() }, "Mark all read") : null),
    h("div", { class: "notif-list" }, ...(notif.items.length ? notif.items.map(n =>
      h("button", { type: "button", class: "notif-item" + (n.read ? "" : " new") + " k-" + n.kind, onclick: () => {
        if (!n.read) markRead([n.id]);
        closeNotifs();
        if (n.session_id) location.hash = "#/session/" + n.session_id;
        else if (n.url && /^https:\/\//.test(n.url)) window.open(n.url, "_blank", "noopener");
      } },
        h("span", { class: "notif-ico" }, icon(NOTIF_ICON[n.kind] || "bell")),
        h("span", { class: "notif-main" }, h("span", { class: "notif-t" }, n.title), h("span", { class: "notif-b" }, n.body || "")),
        h("span", { class: "notif-time" }, rel(n.created_at))))
      : [h("div", { class: "notif-empty" }, "Nothing yet. Kite tells you here when a task needs you or is finished.")])),
    h("label", { class: "notif-foot" }, sw, h("span", {}, "Desktop alerts when this tab is in the background")));
}
$("#bell").addEventListener("click", (e) => {
  e.stopPropagation();
  if (notif.pop) return closeNotifs();
  notif.pop = h("div", { class: "notif-pop", role: "dialog", "aria-label": "Notifications" });
  notif.pop.addEventListener("click", (ev) => ev.stopPropagation());
  document.body.append(notif.pop);
  const r = $("#bell").getBoundingClientRect();
  const below = r.top < innerHeight / 2; // the bar is on top on small screens
  notif.pop.style.left = Math.max(8, Math.min(r.left, innerWidth - 348)) + "px";
  if (below) notif.pop.style.top = (r.bottom + 8) + "px"; else notif.pop.style.bottom = (innerHeight - r.top + 8) + "px";
  $("#bell").setAttribute("aria-expanded", "true");
  paintNotifs();
});
document.addEventListener("click", closeNotifs);
document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeNotifs(); });
function startNotifs() {
  if (notif.es || !state.key) return;
  api("/notifications?limit=30").then(r => { notif.items = r.items || []; notif.unread = r.unread || 0; paintBell(); }).catch(() => {});
  notif.es = openStream("/notifications/events", (es) => es.addEventListener("notification", (e) => {
    let n; try { n = JSON.parse(e.data); } catch { return; }
    if (notif.items.some(x => x.id === n.id)) return;
    notif.items.unshift(n);
    notif.items.length = Math.min(notif.items.length, 30);
    const here = n.session_id && location.hash === "#/session/" + n.session_id && !document.hidden;
    if (here && n.kind !== "update") { markRead([n.id]); return; } // you are looking at it
    notif.unread++;
    paintBell();
    nudge($("#bell"));
    if (!document.hidden) toast(n.title + ": " + (n.body || ""), n.kind === "failed" || n.kind === "violation");
    else if ("Notification" in window && Notification.permission === "granted" && localStorage.getItem("kite_desktop") === "1") {
      const d = new Notification(n.title, { body: n.body || "", tag: n.id });
      d.onclick = () => { window.focus(); if (n.session_id) location.hash = "#/session/" + n.session_id; d.close(); };
    }
  }));
  api("/update").catch(() => {}); // a new release, if any, arrives as a notification
}
function stopNotifs() { if (notif.es) { notif.es.close(); notif.es = null; } notif.items = []; notif.unread = 0; paintBell(); closeNotifs(); }

const NAV_ICONS = { home: "list", agents: "bot", automations: "clock",stats: "activity", audit: "shieldCheck", models: "cpu", plugins: "box", connections: "plug", keys: "key", secrets: "shield", skills: "spark", proof: "brain", people: "users", settings: "sliders" };
document.querySelectorAll("#nav a").forEach(a => a.prepend(icon(NAV_ICONS[a.dataset.view] || "spark")));
$("#new-task").append(icon("plus"), "New task");

const THEMES = ["system", "light", "dark"];
function paintTheme() {
  const t = localStorage.getItem("kite_theme") || "system";
  if (t === "system") delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
  $("#theme").replaceChildren(icon(t === "light" ? "sun" : t === "dark" ? "moon" : "auto"));
  $("#theme").title = "Theme: " + t;
}
// A small choice that opens right above its button: a few options side by side.
let quickEl = null;
const quickDown = (e) => { if (quickEl && !quickEl.contains(e.target) && !quickEl.anchor.contains(e.target)) closeQuick(); };
const quickKey = (e) => { if (e.key === "Escape") closeQuick(); };
function closeQuick() {
  if (!quickEl) return;
  const q = quickEl;
  quickEl = null;
  q.classList.add("out");
  setTimeout(() => q.remove(), 190);
  document.removeEventListener("pointerdown", quickDown, true);
  document.removeEventListener("keydown", quickKey, true);
}
function quick(anchor, opts) {
  if (quickEl && quickEl.anchor === anchor) return closeQuick();
  closeQuick();
  const q = h("div", { class: "quick", role: "radiogroup", "aria-label": anchor.getAttribute("aria-label") || "" },
    ...opts.map(o => h("button", { type: "button", role: "radio", "aria-checked": String(!!o.on), class: o.on ? "on" : "", onclick: () => { closeQuick(); o.pick(); } }, icon(o.icon), o.label)));
  q.anchor = anchor;
  document.body.append(q);
  const r = anchor.getBoundingClientRect(), w = q.offsetWidth, hh = q.offsetHeight;
  const left = Math.max(8, Math.min(r.left + r.width / 2 - w / 2, innerWidth - w - 8));
  const above = r.top - hh - 8 >= 8;
  q.style.left = left + "px";
  q.style.top = (above ? r.top - hh - 8 : r.bottom + 8) + "px";
  q.style.setProperty("--ox", (r.left + r.width / 2 - left) + "px");
  q.classList.toggle("below", !above);
  quickEl = q;
  setTimeout(() => { document.addEventListener("pointerdown", quickDown, true); document.addEventListener("keydown", quickKey, true); });
}
$("#theme").addEventListener("click", () => {
  const now = localStorage.getItem("kite_theme") || "system";
  quick($("#theme"), [["light", "sun", "Light"], ["dark", "moon", "Dark"], ["system", "auto", "Auto"]].map(([t, ico, label]) => ({ icon: ico, label, on: t === now, pick: () => setTheme(t) })));
});
function setTheme(t) {
  localStorage.setItem("kite_theme", t);
  // colours ease over for a moment instead of snapping
  const root = document.documentElement;
  if (!reduced) {
    root.classList.add("theming");
    clearTimeout(paintTheme.t);
    paintTheme.t = setTimeout(() => root.classList.remove("theming"), 320);
  }
  paintTheme();
}
paintTheme();

// The active nav row has a highlight that slides between rows.
function moveIndicator() {
  const nav = $("#nav"), a = nav.querySelector("a.active"), ind = nav.querySelector(".nav-ind");
  if (!a || $("#sidebar").hidden) { ind.style.opacity = "0"; return; }
  ind.style.opacity = "1";
  ind.style.height = a.offsetHeight + "px";
  ind.style.width = a.offsetWidth + "px";
  ind.style.transform = `translate(${a.offsetLeft}px, ${a.offsetTop}px)`;
}
addEventListener("resize", debounce(moveIndicator, 80));

// Sidebar: the latest top-level tasks, so any page is one click from them.
async function paintRecent(activeId) {
  try {
    const list = (await api("/sessions?limit=40")).filter(s => !s.parent_id).slice(0, 8);
    $("#side-recent-wrap").hidden = !list.length;
    $("#side-recent").replaceChildren(...list.map(s => {
      const st = statusOf(s);
      return h("a", { href: "#/session/" + s.id, "data-session": s.id, class: "side-item" + (s.id === activeId ? " active" : ""), "data-tip": st + " · " + rel(s.updated_at) },
        agentIcon(s.id, 16), h("span", { class: "ell" }, s.title || "Untitled task"),
        st === "done" ? null : statusIcon(st, 13));
    }));
  } catch { /* the page itself reports errors */ }
}

window.addEventListener("hashchange", route);
// the frosted edge at the top appears once the page has moved under it
addEventListener("scroll", () => document.documentElement.classList.toggle("scrolled", scrollY > 12), { passive: true });
$("#brand-word").replaceChildren(glassIcon(26), wordmark());
fetch("/api/health").then(r => r.json()).then(j => { $("#version").textContent = "v" + String(j.version).replace(/^v/, ""); }).catch(() => {});

async function route() {
  closeMenu();
  if (state.es) { state.es.close(); state.es = null; }
  if (!state.key || login.link) return showLogin();
  $("#login").hidden = true;
  $("#logout").hidden = false;
  $("#sidebar").hidden = false;
  const parts = (location.hash.slice(2) || "").split("/");
  const name = (parts[0] || "home").split("?")[0];
  const navName = NAV_OF[name] || name;
  paintSubnav(name);
  startNotifs();
  document.querySelectorAll("#nav a").forEach(a => a.classList.toggle("active", a.dataset.view === navName));
  moveIndicator();
  paintRecent(name === "session" ? parts[1] : "");
  const views = { home: renderHome, welcome: () => renderWelcome(true), automations: renderAutomations, agents: renderAgents, harness: renderHarness, sessions: renderHome, new: renderHome, session: renderSession, cost: renderCost, stats: renderCost, audit: renderAudit, models: renderModels, plugins: renderPlugins, connections: renderConnections, keys: renderKeys, secrets: renderSecrets, skills: renderSkills, proof: renderProof, people: renderPeople, settings: renderSettings };
  const paint = async () => {
    try {
      await (views[name] || renderHome)(parts[1]);
      scrollTo({ top: 0 });
    } catch (err) {
      if (err.message !== "unauthorized") view().replaceChildren(h("div", { class: "card rise" }, h("p", { class: "error-text" }, err.message)));
    }
  };
  // a page that takes a moment shows a thin bar; a quick one never does
  const bar = $("#route-bar");
  const slow = setTimeout(() => bar && bar.classList.add("on"), 160);
  const settle = () => { clearTimeout(slow); if (bar) bar.classList.remove("on"); };
  const moved = route.last !== undefined && route.last !== name;
  route.last = name;
  // a page that is still waiting for its data shows its outline, so nothing
  // jumps when the data lands; one that has already painted is left alone
  const before = view() && view().firstChild;
  const wait = moved ? setTimeout(() => { if (view().firstChild === before) view().replaceChildren(skeleton(name)); }, 180) : 0;
  await paint();
  clearTimeout(wait);
  // the new page eases in; the first paint and reduced motion skip it
  if (moved && !reduced) { const v = view(); v.classList.remove("view-in"); void v.offsetWidth; v.classList.add("view-in"); }
  settle();
}

// The outline of a page while it loads: flat blocks where its parts will be.
function skeleton(name) {
  const bar = (w, ht = 10) => h("i", { class: "sk", style: `width:${w};height:${ht}px` });
  const card = (i, ...rows) => h("div", { class: "sk-card", style: `--i:${i}` }, bar("22%", 12), ...rows.map(w => bar(w)));
  const page = (...kids) => h("div", { class: "sk-page sk-" + name, role: "status", "aria-label": "Loading" }, ...kids);
  if (name === "session") return page(bar("52%", 18), h("div", { class: "sk-turn" }, bar("18%", 12), bar("64%")),
    h("div", { class: "sk-turn", style: "--i:1" }, bar("14%", 12), bar("88%"), bar("76%"), bar("42%")), h("div", { class: "sk-turn", style: "--i:2" }, bar("14%", 12), bar("70%"), bar("58%")));
  if (name === "home" || name === "sessions" || name === "new") return page(bar("44px", 44), bar("34%", 22), bar("100%", 30), h("div", { class: "sk-card tall" }, bar("30%", 12), bar("52%")), h("div", { class: "sk-row" }, bar("9%", 34), bar("9%", 34), bar("9%", 34), bar("9%", 34)));
  if (name === "agents") return page(bar("16%", 20), bar("48%"), card(0, "62%", "100%"), h("div", { class: "sk-grid" }, ...Array.from({ length: 10 }, (_, i) => h("div", { class: "sk-card", style: `--i:${i % 5}` }, bar("40%", 12), bar("92%"), bar("70%")))));
  return page(bar("16%", 20), bar("42%"), card(0, "100%", "86%"), card(1, "100%", "92%", "64%"), card(2, "78%", "100%"));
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
  const d = { workspace: "", mode: "auto", permission: "workspace-write", model: "", budget: "", verify: true, intent: "build", offPeak: false, noNet: false, keepTests: false, protect: "" };
  try { return { ...d, ...JSON.parse(localStorage.getItem("kite_opts") || "{}") }; } catch { return d; }
}
// Guardrails become run invariants: checked before every action and proved at the end.
function guardList(o) {
  const out = [];
  if (o.noNet) out.push("no_network");
  if (o.keepTests) out.push("no_write:tests/**", "no_write:test/**");
  for (const g of String(o.protect || "").split(/[\s,]+/).filter(Boolean).slice(0, 10)) out.push("no_write:" + g);
  return [...new Set(out)];
}
// Intents: one click sets what the run may do and how carefully it is checked.
const INTENTS = [
  { id: "ask", icon: "search", label: "Ask", tip: "Answers questions about the project. Read-only, no checks to run", ph: "Ask anything about this project", set: { permission: "read-only", verify: false, mode: "fast", offPeak: false } },
  { id: "build", icon: "box", label: "Build", tip: "Plans, edits, runs the checks and verifies the result", ph: "Describe what to build", set: { permission: "workspace-write", verify: true, mode: "auto", offPeak: false } },
  { id: "review", icon: "shieldCheck", label: "Review", tip: "Reads and reports. Never edits a file", ph: "What should be reviewed?", set: { permission: "read-only", verify: false, mode: "smart", offPeak: false } },
  { id: "supervise", icon: "eye", label: "Supervise", tip: "Every edit and command waits for your approval", ph: "Describe a task. You approve each step", set: { permission: "ask", verify: true, mode: "auto", offPeak: false } },
  { id: "security", icon: "shield", label: "Security review", tip: "The built-in SecurityBot maps trust boundaries, proves what it can and writes a report. You approve each command", ph: "What should the security review focus on?", set: { permission: "ask", verify: false, mode: "smart", offPeak: false },
    fill: "Security review of this project. Load the securitybot skill with use_skill and follow it. Mode: AUDIT. Write the report to SECURITY-REVIEW.md and change no other file." },
];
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

async function loadPlugins() {
  if (!state.plugins) state.plugins = await api("/plugins").catch(() => ({ installed: [], catalog: [] }));
  return state.plugins;
}
async function loadModels() {
  if (!state.models) state.models = await api("/models").catch(() => ({ models: [] }));
  return state.models;
}

// the agents that ship with Kite: a task that starts with @name is theirs
async function ensureAgents() {
  if (!state.agents) state.agents = (await api("/agents").catch(() => ({ agents: [] }))).agents || [];
  return state.agents;
}
// an agent arrives: its face pops up where it was called, with two rings
function spawnAgent(host, a) {
  if (reduced || !host) return;
  const r = host.getBoundingClientRect();
  const el = h("div", { class: "spawn", style: `left:${Math.round(r.left + 30)}px;top:${Math.round(r.top + 26)}px`, "aria-hidden": "true" },
    h("i", {}), h("i", {}), agentIcon(a.name, 36), h("b", {}, "@" + a.name));
  document.body.append(el);
  setTimeout(() => el.remove(), 1200);
}
// one line of agents that moves on its own; it stops under the pointer
function agentStrip(list, onPick) {
  if (!list.length) return null;
  const chips = (hidden) => list.map(a => h("button", { type: "button", class: "agent-chip", title: a.description, tabindex: hidden ? "-1" : null, "aria-hidden": hidden ? "true" : null, onclick: () => onPick(a) },
    agentIcon(a.name, 18), h("b", {}, "@" + a.name), h("span", {}, a.title)));
  // the line is there twice, so the end runs into the start
  const track = h("div", { class: "agent-track", style: `--n:${list.length}` }, ...chips(false), ...(reduced ? [] : chips(true)));
  return h("div", { class: "agent-strip" + (reduced ? " still" : ""), role: "group", "aria-label": "Agents" }, h("div", { class: "agent-run" }, track),
    h("a", { class: "agent-all", href: "#/agents", title: "All agents" }, "All", icon("chevron")));
}
async function renderAgents() {
  const list = await ensureAgents();
  const grid = h("div", { class: "agents-grid" });
  const search = h("input", { class: "agents-search", type: "search", placeholder: "Find an agent", "aria-label": "Find an agent" });
  const groups = [["In the project", a => !a.apps.length], ["With other services, through Composio", a => a.apps.length]];
  const paint = () => {
    const q = search.value.trim().toLowerCase();
    const hit = a => !q || [a.name, a.title, a.description, ...a.apps].some(t => t.toLowerCase().includes(q));
    const parts = groups.map(([label, f]) => [label, list.filter(a => f(a) && hit(a))]).filter(([, l]) => l.length);
    grid.replaceChildren(...(parts.length ? parts.flatMap(([label, l]) => [h("h2", { class: "agents-group" }, label, h("span", { class: "faint" }, " " + l.length)),
      agentCards(l, (a) => { state.callAgent = a.name; location.hash = "#/"; })]) : [h("p", { class: "muted" }, "No agent matches.")]));
  };
  search.addEventListener("input", paint);
  paint();
  view().replaceChildren(pageHead("Agents", "Start a task with @ and a name, and it runs under that agent's brief. The permission of the task stays as you set it.",
    h("a", { class: "btn", href: "#/harness" }, icon("layers"), "Harness"), search), agentPattern(), superForm(), grid);
}
// The superagent takes a task as a small contract: what must be true at the
// end, and the commands that prove it. The form writes that contract.
function superForm() {
  const FIELDS = [
    ["GOAL", "Goal", "One sentence: what must be true when it finishes", true],
    ["ACCEPTANCE", "Acceptance", "One per line. A command in `backticks` is run by Kite before the task may end as done; plain words are judged in review", true],
    ["CONTEXT", "Context", "Why; the issue, logs, related files"],
    ["CONSTRAINTS", "Constraints", "Must not change X; keep API Y; branch; max cost"],
    ["OUT OF SCOPE", "Out of scope", "What is explicitly excluded"],
    ["IF BLOCKED", "If blocked", "Ask me / finish as unverified"],
  ];
  const inputs = {};
  const go = h("button", { type: "submit", class: "btn primary", disabled: true }, icon("arrowUp"), "Write the task");
  const check = () => { go.disabled = !inputs.GOAL.value.trim(); };
  const rows = FIELDS.map(([key, label, hint, wide], i) => {
    const el = h(key === "ACCEPTANCE" ? "textarea" : "input", { class: "sf-in", placeholder: hint, "aria-label": label, rows: key === "ACCEPTANCE" ? "2" : null });
    el.addEventListener("input", check);
    inputs[key] = el;
    return h("label", { class: "sf-row" + (wide ? " wide" : ""), style: `--i:${i}` }, h("span", {}, label), el);
  });
  const more = h("div", { class: "sf-more" }, ...rows.slice(2));
  const moreFold = fold(more, false);
  const toggle = h("button", { type: "button", class: "btn ghost", "aria-expanded": "false" }, icon("sliders"), "Constraints");
  toggle.addEventListener("click", () => { const open = toggle.getAttribute("aria-expanded") !== "true"; toggle.setAttribute("aria-expanded", String(open)); setFold(moreFold, open); });
  const form = h("form", { class: "sf" },
    h("div", { class: "sf-head" }, h("span", { class: "sf-face" }, agentIcon("superagent", 34), h("i", {}), h("i", {})),
      h("div", {}, h("b", {}, "Superagent"), h("div", { class: "muted" }, "One task from understanding it to verified completion: small committed steps, evidence for every claim.")),
      h("a", { class: "btn ghost", href: "#/harness" }, icon("layers"), "Check the project")),
    h("div", { class: "sf-grid" }, ...rows.slice(0, 2)),
    moreFold,
    h("div", { class: "sf-foot" }, toggle, h("span", { class: "spacer" }), go));
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const lines = [];
    for (const [key] of FIELDS) {
      const v = inputs[key].value.trim();
      if (!v) continue;
      if (key === "ACCEPTANCE") lines.push("ACCEPTANCE:", ...v.split(/\r?\n/).map(l => l.trim()).filter(Boolean).map(l => "  - " + l.replace(/^[-*]\s*/, "")));
      else lines.push(key + ": " + v);
    }
    state.draft = "@superagent " + lines.join("\n");
    state.callAgent = "superagent";
    location.hash = "#/";
  });
  return form;
}
// the layers around the model, and how each stands in the project in use
async function renderHarness() {
  const ws = loadOpts().workspace;
  const back = h("a", { class: "btn", href: "#/agents" }, icon("bot"), "Agents");
  if (!ws) return view().replaceChildren(pageHead("Harness", "Choose a project on the Tasks page first: the harness is checked for one project.", back));
  let rep;
  try { rep = await api("/harness?workspace=" + encodeURIComponent(ws)); }
  catch (e) { return view().replaceChildren(pageHead("Harness", "Could not check " + ws + ": " + e.message, back)); }
  const LABEL = { ready: "Ready", partial: "Can be stronger", missing: "Missing" };
  const total = rep.layers.length;
  const meter = h("div", { class: "hz-meter", role: "img", "aria-label": `${rep.ready} of ${total} layers ready` },
    ...rep.layers.map((l, i) => h("i", { class: l.status, style: `--i:${i}`, title: l.name + ": " + LABEL[l.status] })));
  const rows = rep.layers.map((l, i) => h("div", { class: "hz-row " + l.status, style: `--i:${i}` },
    h("span", { class: "hz-n" }, String(i + 1).padStart(2, "0")),
    h("div", { class: "hz-main" },
      h("div", { class: "hz-top" }, h("b", {}, l.name), h("span", { class: "hz-st" }, LABEL[l.status]), h("span", { class: "faint" }, l.purpose)),
      h("div", { class: "hz-found" }, l.found),
      l.next ? h("div", { class: "hz-next" }, icon("chevron"), h("span", {}, l.next)) : null)));
  // the files a project supplies can be written from here, on this machine
  const setup = h("button", { type: "button", class: "btn primary" }, icon("spark"), "Set up this project");
  setup.addEventListener("click", async () => {
    setup.disabled = true;
    try {
      const r = await api("/harness/init", { method: "POST", body: JSON.stringify({ workspace: ws }) });
      const made = r.files.filter(f => f.created).map(f => f.path);
      toast(made.length ? "Written: " + made.join(", ") : "Everything was already there; nothing was changed");
      renderHarness();
    } catch (e) { toast(e.message, true); setup.disabled = false; }
  });
  // a ring that fills to the share of layers that are ready
  const ring = h("div", { class: "hz-score", role: "img", "aria-label": `${rep.ready} of ${total} ready` });
  ring.innerHTML = `<svg viewBox="0 0 40 40"><circle class="t" cx="20" cy="20" r="16" pathLength="100"/><circle class="f" cx="20" cy="20" r="16" pathLength="100" stroke-dasharray="${Math.round(rep.ready / total * 100)} 100"/></svg>`;
  const ringN = h("b", {}, "0");
  ring.append(ringN);
  ticker(ringN, rep.ready, v => String(Math.round(v)));
  view().replaceChildren(
    pageHead("Harness", ["What stands around the model in ", h("b", {}, base(ws)), `: ${rep.ready} ready, ${rep.partial} can be stronger, ${rep.missing} missing.`], ring, rep.missing + rep.partial > 0 ? setup : null, back),
    meter,
    h("div", { class: "hz-list" }, ...rows),
    h("p", { class: "muted hz-foot" }, "In a terminal in the project, ", h("code", {}, "kite harness init"), " writes the files it needs and never changes one that is there. ", h("code", {}, "@superagent"), " works by them."));
}
function agentCards(list, onPick) {
  return h("div", { class: "agents-cards" }, ...list.map((a, i) => h("button", { type: "button", class: "agent-card", style: `--i:${i}`, title: a.description, onclick: () => onPick(a) },
      agentIcon(a.name, 26),
      h("span", { class: "agent-t" }, h("b", {}, "@" + a.name), h("small", {}, a.description)),
      a.apps.length ? h("span", { class: "agent-svc", title: "Works with " + a.apps.join(", ") + " through Composio" }, a.apps.join(" · ")) : null)));
}

// slash commands: type "/" in the composer
const SLASH = [
  ...Object.entries(MODES).map(([m, d]) => ({ cmd: m, icon: "sliders", label: "Mode " + m, desc: d, kind: "mode", value: m })),
  { cmd: "readonly", icon: "eye", label: "Read-only", desc: "Never edits or runs changing commands", kind: "perm", value: "read-only" },
  { cmd: "ask", icon: "shield", label: "Ask first", desc: "Every edit and command waits for you", kind: "perm", value: "ask" },
  { cmd: "edit", icon: "pencil", label: "Edits workspace", desc: "Risky actions still ask", kind: "perm", value: "workspace-write" },
  { cmd: "full", icon: "alert", label: "Full access", desc: "No approvals inside the workspace", kind: "perm", value: "full" },
  { cmd: "model", icon: "cpu", label: "Pick a model", desc: "Or let the router decide", kind: "model" },
  { cmd: "project", icon: "folder", label: "Choose project", desc: "Recent projects or a path", kind: "project" },
  { cmd: "budget", icon: "coins", label: "Budget", desc: "Per-task spending cap", kind: "tray" },
  { cmd: "verify", icon: "shieldCheck", label: "Verification on/off", desc: "Run checks before finishing", kind: "verify" },
  ...INTENTS.filter(it => it.id !== "build").map(it => ({ cmd: it.id, icon: it.icon, label: it.label, desc: it.tip, kind: "intent", value: it.id })),
];
const BUDGETS = [["", "Default"], ["0.10", "$0.10"], ["0.50", "$0.50"], ["1", "$1"], ["5", "$5"]];

// segmented control with a sliding indicator
function segmented(options, value, onPick) {
  const ind = h("span", { class: "ind", "aria-hidden": "true" });
  const el = h("div", { class: "opt-seg", role: "radiogroup" }, ind);
  const place = () => {
    const on = el.querySelector("button.on");
    if (!on || !on.offsetWidth) return;
    ind.style.width = on.offsetWidth + "px";
    ind.style.transform = `translateX(${on.offsetLeft - 3}px)`;
  };
  for (const [v, label] of options) {
    el.append(h("button", { type: "button", role: "radio", class: v === value ? "on" : "", "aria-checked": String(v === value), onclick: (e) => {
      el.querySelectorAll("button").forEach(b => { b.classList.remove("on"); b.setAttribute("aria-checked", "false"); });
      e.currentTarget.classList.add("on");
      e.currentTarget.setAttribute("aria-checked", "true");
      place();
      onPick(v);
    } }, label));
  }
  new ResizeObserver(place).observe(el);
  const mark = (v) => { const lab = (options.find(o => o[0] === v) || [])[1]; el.querySelectorAll("button").forEach(b => { const on = b.textContent === lab; b.classList.toggle("on", on); b.setAttribute("aria-checked", String(on)); }); place(); };
  return { el, place, mark, set: (v) => { const b = [...el.querySelectorAll("button")].find(x => x.textContent === (options.find(o => o[0] === v) || [])[1]); if (b) b.click(); } };
}
const nudge = (el) => { el.classList.remove("nudge"); void el.offsetWidth; el.classList.add("nudge"); };

const EXAMPLES = [
  "Describe a task. Kite plans it, edits, runs the checks and verifies the result",
  "Fix the failing test in the auth module",
  "Add a /health endpoint with a test",
  "Explain how billing works in this project",
  "Upgrade the logger and run the test suite",
];
const HIST_KEY = "kite_hist", DRAFT_KEY = "kite_draft";
const loadHist = () => { try { return JSON.parse(localStorage.getItem(HIST_KEY) || "[]"); } catch { return []; } };

function promptBox({ placeholder, onSubmit, recent = [], compact = false, note, starters = false }) {
  const o = loadOpts();
  const ta = h("textarea", { rows: 1, placeholder: compact ? placeholder : "", "aria-label": "Task" });
  const send = h("button", { class: "send", type: "submit", disabled: true, "aria-label": "Run" }, icon("arrowUp"));
  const autosize = () => { ta.style.height = "auto"; ta.style.height = Math.min(ta.scrollHeight, 300) + "px"; };
  const form = h("form", { class: "prompt" + (compact ? " compact" : "") });

  if (compact) {
    form.append(ta, h("div", { class: "prompt-row" }, note ? h("span", { class: "note" }, note) : null, h("span", { class: "spacer" }), send));
    const sync = () => { autosize(); send.disabled = !ta.value.trim(); };
    ta.addEventListener("input", sync);
    ta.addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); form.requestSubmit(); } });
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const text = ta.value.trim();
      if (!text) return;
      send.disabled = true;
      try { await onSubmit(text, o); ta.value = ""; sync(); } catch (ex) { toast(ex.message, true); send.disabled = false; }
    });
    return { el: form, focus: () => ta.focus() };
  }

  // ---- project bar + picker. A click opens the system's folder dialog; the
  // chevron opens a panel with recent projects, the projects Kite found on
  // this computer, and a folder browser.
  const custom = h("input", { placeholder: "Filter, or paste a path", value: "", "aria-label": "Filter projects or paste a path", autocomplete: "off", spellcheck: "false" });
  const pickerList = h("div", { class: "picker-list" });
  const foundList = h("div", { class: "picker-list" });
  const foundTitle = h("div", { class: "picker-title" }, "Projects on this computer");
  const browser = h("div", { class: "picker-browse", hidden: true });
  const browseTitle = h("div", { class: "picker-title", hidden: true }, "Browse folders");
  const browseBtn = h("button", { type: "button", class: "btn small primary", hidden: true, onclick: () => pickNative() }, icon("folderOpen"), "Browse…");
  const picker = h("div", { class: "picker" },
    h("div", { class: "picker-custom" }, browseBtn, custom, h("button", { type: "button", class: "btn small", onclick: () => useTyped() }, "Use")),
    recent.length ? h("div", { class: "picker-title" }, "Recent") : null,
    pickerList, foundTitle, foundList,
    browseTitle, browser);
  const pickerFold = fold(picker, false);
  pickerFold.classList.add("prompt-picker");
  const useTyped = () => {
    const v = custom.value.trim();
    if (/^([A-Za-z]:[\\/]|\/|\\\\)/.test(v)) return choose(v);
    const first = foundList.querySelector(".picker-item:not([hidden])") || pickerList.querySelector(".picker-item:not([hidden])");
    if (first) first.click();
  };
  custom.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); useTyped(); } });
  custom.addEventListener("input", () => {
    const q = custom.value.trim().toLowerCase();
    picker.querySelectorAll(".picker-list .picker-item").forEach(b => { b.hidden = !!q && !b.textContent.toLowerCase().includes(q); });
  });
  const item = (ws, extra) => h("button", { type: "button", class: "picker-item" + (ws === o.workspace ? " sel" : ""), onclick: () => choose(ws) },
    icon("folder"), h("span", { class: "p" }, base(ws), h("small", {}, ws)), extra || null);
  for (const ws of recent) pickerList.append(item(ws));
  // what the server can do here: the system dialog, the found projects
  let folders = null;
  const loadFolders = () => folders || (folders = api("/folders").catch(() => ({ can_pick: false, places: [], dirs: [] })));
  let found = false;
  const loadFound = () => {
    if (found) return;
    found = true;
    foundList.replaceChildren(h("p", { class: "faint picker-wait" }, braille(), " Looking for projects…"));
    api("/folders/projects").then(r => {
      const list = r.projects.filter(p => !recent.includes(p.path)).slice(0, 30);
      foundTitle.hidden = !list.length;
      foundList.replaceChildren(...list.map(p => item(p.path, h("span", { class: "faint picker-when" }, rel(p.changed)))));
    }).catch(() => { foundTitle.hidden = true; foundList.replaceChildren(); });
  };
  const browse = async (path) => {
    try {
      const d = await api("/folders" + (path ? "?path=" + encodeURIComponent(path) : ""));
      const crumbs = h("div", { class: "picker-crumbs" },
        ...d.places.slice(0, 7).map(p => h("button", { type: "button", class: "picker-place" + (p.path === d.path ? " on" : ""), onclick: () => browse(p.path) }, p.name)));
      const head = h("div", { class: "picker-here" },
        d.parent ? h("button", { type: "button", class: "icon-btn", "aria-label": "Up", onclick: () => browse(d.parent) }, icon("back")) : null,
        h("code", { class: "ell" }, d.path),
        h("button", { type: "button", class: "btn small", onclick: () => { make.hidden = !make.hidden; if (!make.hidden) makeName.focus(); } }, icon("plus"), "New"),
        h("button", { type: "button", class: "btn small primary", onclick: () => choose(d.path) }, "Use this folder"));
      // a new project here: an empty folder, or a clone of a repository
      const makeName = h("input", { type: "text", placeholder: "Name", "aria-label": "Project name", autocomplete: "off" });
      const makeGit = h("input", { type: "url", placeholder: "https://github.com/you/repo (optional)", "aria-label": "Git repository to clone", autocomplete: "off" });
      const makeBtn = h("button", { type: "submit", class: "btn small primary" }, "Create");
      const make = h("form", { class: "picker-new", hidden: true, onsubmit: async (e) => {
        e.preventDefault();
        if (!makeName.value.trim() && !makeGit.value.trim()) return makeName.focus();
        makeBtn.disabled = true; makeBtn.textContent = makeGit.value.trim() ? "Cloning…" : "Creating…";
        try {
          const r = await api("/folders/new", { method: "POST", body: JSON.stringify({ parent: d.path, name: makeName.value.trim(), git: makeGit.value.trim() }) });
          choose(r.path);
        } catch (ex) { toast(ex.message, true); makeBtn.disabled = false; makeBtn.textContent = "Create"; }
      } }, makeName, makeGit, makeBtn);
      const list = h("div", { class: "picker-dirs" }, ...d.dirs.map(x => h("button", { type: "button", class: "picker-dir", onclick: () => browse(x.path), ondblclick: () => choose(x.path) },
        icon(x.project ? "folderOpen" : "folder"), h("span", { class: "ell" }, x.name), x.project ? h("span", { class: "tag ok" }, "project") : null)),
        d.dirs.length ? null : h("p", { class: "faint" }, "No folders here."));
      browser.replaceChildren(crumbs, head, make, list);
    } catch (ex) { browser.replaceChildren(h("p", { class: "error-text" }, ex.message)); }
  };
  let browsed = false;
  const pickNative = async () => {
    const f = await loadFolders();
    if (!f.can_pick) return togglePicker(true);
    wsBtn.classList.add("busy");
    try {
      const r = await api("/folders/pick" + (o.workspace ? "?start=" + encodeURIComponent(o.workspace) : ""), { method: "POST" });
      if (r.path) choose(r.path);
    } catch (ex) { toast(ex.message, true); }
    finally { wsBtn.classList.remove("busy"); }
  };
  const wsName = h("b", {}, o.workspace ? base(o.workspace) : "Pick project");
  const wsPath = h("span", { class: "path" }, o.workspace || "");
  const chev = h("span", { class: "chev", role: "button", "aria-label": "More ways to choose", onclick: (e) => { e.stopPropagation(); pickNative(); } }, icon("chevron"));
  const wsBtn = h("button", { type: "button", class: "ctx-project" + (o.workspace ? "" : " empty"), "data-tip": "Opens your folders: pick the project Kite works in", onclick: () => pickNative() }, icon("folder"), wsName, wsPath, chev);
  const togglePicker = (open) => {
    const isOpen = !pickerFold.classList.contains("closed");
    open = open == null ? !isOpen : open;
    setFold(pickerFold, open);
    wsBtn.classList.toggle("open", open);
    if (open) {
      loadFound();
      // the in-page browser only where the system dialog is not available
      loadFolders().then(f => {
        browseBtn.hidden = !f.can_pick;
        browser.hidden = browseTitle.hidden = f.can_pick;
        if (!f.can_pick && !browsed) { browsed = true; browse(""); }
      });
      setTimeout(() => custom.focus(), 120);
    }
  };
  function choose(ws) {
    if (!ws) return;
    o.workspace = ws;
    saveOpts(o);
    refreshAround();
    wsName.textContent = base(ws);
    wsPath.textContent = ws;
    wsBtn.classList.remove("empty");
    rememberWorkspace(ws);
    picker.querySelectorAll(".picker-item").forEach(b => b.classList.toggle("sel", b.querySelector("small").textContent === ws));
    togglePicker(false);
    nudge(wsBtn);
    ta.focus();
  }
  const ctx = h("div", { class: "prompt-ctx" }, wsBtn);

  // ---- palette: "/" for commands, "@" for files in the project
  const palTitle = h("div", { class: "slash-title" }, "Commands");
  const palList = h("div", { class: "slash-list", role: "listbox" });
  const palFold = fold(h("div", { class: "slash" }, palTitle, palList), false);
  palFold.classList.add("prompt-slash");
  let palItems = [], palSel = 0, fileTimer = 0, fileSeq = 0;
  const fileCache = new Map();
  const tokenAt = () => {
    const before = ta.value.slice(0, ta.selectionStart);
    const m = before.match(/(^|\s)([/@])([\w./-]*)$/);
    if (!m || (m[2] === "/" && /[./]/.test(m[3]))) return null;
    return { kind: m[2], q: m[3], start: before.length - m[3].length - 1, end: ta.selectionStart };
  };
  const replaceToken = (text) => {
    const t = tokenAt();
    if (!t) return;
    ta.value = ta.value.slice(0, t.start) + text + ta.value.slice(t.end);
    ta.setSelectionRange(t.start + text.length, t.start + text.length);
  };
  const selPal = (i) => {
    palSel = i;
    palList.querySelectorAll(".slash-item").forEach((b, j) => { b.classList.toggle("sel", j === i); if (j === i) b.scrollIntoView({ block: "nearest" }); });
  };
  const showPal = (title, items) => {
    palItems = items;
    palSel = Math.max(0, Math.min(palSel, items.length - 1));
    palTitle.textContent = title;
    palList.replaceChildren(...items.map((it, i) => h("button", { type: "button", role: "option", class: "slash-item" + (it.c ? "" : " f") + (it.node ? " ag" : "") + (i === palSel ? " sel" : ""),
      onmousedown: (e) => { e.preventDefault(); pickPal(it); }, onmouseenter: () => selPal(i) },
      it.node || icon(it.icon), it.c ? h("span", { class: "c" }, it.c) : null, h("span", { class: "l" }, it.l), h("span", { class: "d" }, it.d || ""))));
    setFold(palFold, items.length > 0);
  };
  const hidePal = () => { palItems = []; setFold(palFold, false); };
  // address the task to an agent: its name goes first, and it shows up
  const callAgent = (a) => {
    const known = (state.agents || []).map(x => x.name);
    const m = ta.value.match(/^\s*@([\w-]+)[\s,:]*/);
    const rest = m && known.includes(m[1].toLowerCase()) ? ta.value.slice(m[0].length) : ta.value.replace(/^\s+/, "");
    ta.value = "@" + a.name + " " + rest;
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
    sync();
    spawnAgent(form, a);
  };
  ensureAgents();
  function pickPal(it) { palSel = 0; it.run(); sync(); }
  const paintPal = () => {
    const t = tokenAt();
    if (!t) return hidePal();
    if (t.kind === "/") {
      const q = t.q.toLowerCase();
      const cmds = [...SLASH.filter(c => c.cmd.startsWith(q)), ...(q ? SLASH.filter(c => !c.cmd.startsWith(q) && c.label.toLowerCase().split(/\s+/).some(w => w.startsWith(q))) : [])];
      return showPal("Commands", cmds.map(c => ({ icon: c.icon, c: "/" + c.cmd, l: c.label, d: c.desc, run: () => { replaceToken(""); applyCmd(c); } })));
    }
    // an agent is called at the very start of a task; anywhere else @ is a file
    const aq = t.q.toLowerCase();
    const ags = (ta.value.slice(0, t.start).trim() === "" && !/[./]/.test(t.q) ? (state.agents || []) : [])
      .filter(a => a.name.startsWith(aq) || a.title.toLowerCase().split(/\s+/).some(w => w.startsWith(aq)))
      .sort((x, y) => y.name.startsWith(aq) - x.name.startsWith(aq))
      .map(a => ({ node: agentIcon(a.name, 16), c: "@" + a.name, l: a.title, d: a.description, run: () => { replaceToken(""); callAgent(a); } }));
    if (!o.workspace) return showPal(ags.length ? "Agents" : "Files", [...ags, { icon: "folder", l: "Choose a project first", run: () => { replaceToken(""); togglePicker(true); } }]);
    const key = o.workspace + "\n" + t.q;
    const render = (files) => showPal(ags.length ? "Agents and files" : files.length ? "Files in " + base(o.workspace) : "No matching files",
      [...ags, ...files.map(f => ({ icon: "file", l: base(f), d: base(f) === f ? "" : f, run: () => replaceToken("@" + f + " ") }))]);
    if (ags.length && !fileCache.has(key)) showPal("Agents", ags);
    if (fileCache.has(key)) return render(fileCache.get(key));
    const my = ++fileSeq;
    clearTimeout(fileTimer);
    fileTimer = setTimeout(() => api(`/files?workspace=${encodeURIComponent(o.workspace)}&q=${encodeURIComponent(t.q)}`).then(r => {
      fileCache.set(key, r.files || []);
      if (my === fileSeq && tokenAt()) render(r.files || []);
    }).catch(() => {}), 110);
  };
  function applyCmd(c) {
    if (c.kind === "mode") modeSeg.set(c.value);
    else if (c.kind === "perm") setPerm(c.value);
    else if (c.kind === "model") modelChip.click();
    else if (c.kind === "project") togglePicker(true);
    else if (c.kind === "tray") toggleTray(true);
    else if (c.kind === "verify") setVerify(!o.verify);
    else if (c.kind === "intent") applyIntent(INTENTS.find(it => it.id === c.value));
    if (c.kind !== "project" && c.kind !== "model") ta.focus();
  }

  // ---- options tray (mode, budget, verification)
  const modeDesc = h("div", { class: "tray-desc" }, MODES[o.mode] || "");
  const modeSeg = segmented(Object.keys(MODES).map(m => [m, m]), o.mode, (m) => { o.mode = m; saveOpts(o); modeDesc.textContent = MODES[m]; paintOpts(); clearIntent(); });
  const budgetSeg = segmented(BUDGETS, o.budget, (b) => { o.budget = b; saveOpts(o); paintOpts(); });
  const sw = h("button", { type: "button", class: "gchip" + (o.verify ? " on" : ""), role: "switch", "aria-checked": String(o.verify), "data-tip": "Run the checks and verify the result before finishing", onclick: () => setVerify(!o.verify) }, icon("shieldCheck"), "Verify");
  const setVerify = (v) => { o.verify = v; saveOpts(o); sw.classList.toggle("on", v); sw.setAttribute("aria-checked", String(v)); paintOpts(); nudge(optsChip); clearIntent(); };
  const mkSwitch = (key, label, ic, tip) => {
    const b = h("button", { type: "button", class: "gchip" + (o[key] ? " on" : ""), role: "switch", "aria-checked": String(!!o[key]), "data-tip": tip }, icon(ic), label);
    const set = (v) => { o[key] = v; saveOpts(o); b.classList.toggle("on", v); b.setAttribute("aria-checked", String(v)); paintOpts(); };
    b.addEventListener("click", () => { set(!o[key]); if (key === "offPeak") clearIntent(); });
    return { el: b, set };
  };
  const offSw = mkSwitch("offPeak", "Off-peak", "clock", "Wait for the cheaper off-peak hours, then run");
  const guard = (key, ic, label, tip) => {
    const b = h("button", { type: "button", class: "gchip" + (o[key] ? " on" : ""), "aria-pressed": String(!!o[key]), "data-tip": tip }, icon(ic), label);
    b.addEventListener("click", () => { o[key] = !o[key]; saveOpts(o); b.classList.toggle("on", o[key]); b.setAttribute("aria-pressed", String(o[key])); paintOpts(); });
    return b;
  };
  // guards remembered for this project, and what similar runs cost
  const savedGuards = h("div", { class: "saved-guards", hidden: true });
  const forecastEl = h("div", { class: "forecast", hidden: true });
  const paintSaved = (gs) => {
    savedGuards.hidden = !gs.length;
    savedGuards.replaceChildren(h("span", { class: "tray-desc" }, "Always on in this project:"), ...gs.map(g =>
      h("button", { type: "button", class: "gchip on saved", "data-tip": (g.source ? g.source + ". " : "") + "Click to remove", onclick: () =>
        api(`/guards?workspace=${encodeURIComponent(o.workspace)}&invariant=${encodeURIComponent(g.invariant)}`, { method: "DELETE" }).then(r => paintSaved(r.guards || [])).catch(ex => toast(ex.message, true)) },
        h("code", {}, g.invariant), icon("x"))));
  };
  const refreshAround = debounce(() => {
    if (!o.workspace || !form.isConnected) return;
    api(`/guards?workspace=${encodeURIComponent(o.workspace)}`).then(r => paintSaved(r.guards || [])).catch(() => {});
    if (!starters) return;
    api(`/forecast?workspace=${encodeURIComponent(o.workspace)}&mode=${encodeURIComponent(o.mode)}`).then(r => {
      const f = r.forecast || {}, op = r.off_peak;
      const d = (x) => { x = Math.round(x); return x < 60 ? x + "s" : Math.round(x / 60) + " min"; };
      const bits = [];
      if (f.samples >= 3) bits.push(`Similar tasks${f.basis === "workspace" ? " here" : ""} took about ${d(f.seconds)}` + (f.cost_usd > 0 ? ` and cost about ${usd(f.cost_usd)}` : ""), `${Math.round(f.done_rate * 100)}% finished`);
      if (op && !op.open && op.wait_s > 0) bits.push(`off-peak prices in ${op.wait_s < 3600 ? Math.round(op.wait_s / 60) + " min" : Math.round(op.wait_s / 3600) + " h"}`);
      if (op && op.open) bits.push("off-peak prices now");
      forecastEl.hidden = !bits.length;
      forecastEl.textContent = bits.join(" · ");
    }).catch(() => {});
  }, 200);
  const protect = h("input", { class: "guard-in", type: "text", value: o.protect || "", placeholder: "Files it must not touch, e.g. migrations/**", "aria-label": "Protected paths", spellcheck: "false" });
  protect.addEventListener("input", () => { o.protect = protect.value; saveOpts(o); paintOpts(); });
  protect.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); ta.focus(); } });
  const permSeg = segmented(Object.entries(PERMS).map(([p, d]) => [p, d.label]), o.permission, (p) => setPerm(p, true));
  const tray = h("div", { class: "tray-in" },
    h("span", { class: "tray-k" }, "Access"), permSeg.el,
    h("span", { class: "tray-k" }, "Mode"), modeSeg.el,
    h("span", { class: "tray-k" }, "Budget"), budgetSeg.el,
    h("span", { class: "tray-k" }, "Rules"), h("div", { class: "guards" },
      sw, offSw.el,
      guard("noNet", "globe", "No network", "The run may not fetch anything from the network"),
      guard("keepTests", "shield", "Keep tests", "The run may not edit files under tests/"),
      protect, savedGuards));
  const trayFold = fold(tray, false);
  trayFold.classList.add("tray");
  const optsLabel = h("span", {});
  const optsChip = h("button", { type: "button", class: "chip opts-chip", "data-tip": "Access, mode, budget, checks and guards", "aria-expanded": "false", onclick: () => toggleTray() }, icon("sliders"), optsLabel, h("span", { class: "chev" }, icon("chevron")));
  const toggleTray = (open) => {
    const isOpen = !trayFold.classList.contains("closed");
    open = open == null ? !isOpen : open;
    setFold(trayFold, open);
    optsChip.classList.toggle("open", open);
    optsChip.setAttribute("aria-expanded", String(open));
    if (open) requestAnimationFrame(() => { permSeg.place(); modeSeg.place(); budgetSeg.place(); });
  };
  const paintOpts = () => {
    const bits = [PERMS[o.permission]?.label || o.permission, o.mode];
    if (o.budget) bits.push("$" + o.budget);
    if (!o.verify) bits.push("no verify");
    if (o.offPeak) bits.push("off-peak");
    const g = guardList(o).length;
    if (g) bits.push(g + (g === 1 ? " guard" : " guards"));
    optsLabel.textContent = bits.join(" · ");
    refreshAround();
  };
  paintOpts();

  // ---- permission (flips red for full access)
  const PERM_ICON = { "read-only": "eye", ask: "shield", "workspace-write": "pencil", full: "alert" };
  const permLabel = h("span", { class: "ell" }, PERMS[o.permission]?.label || o.permission);
  const permMenu = (anchor) => menu(anchor, Object.entries(PERMS).map(([p, d]) => ({
    label: d.label, desc: d.desc, on: o.permission === p, red: p === "full", pick: () => setPerm(p),
  })), null, "What Kite may do");
  const permIco = h("span", { class: "chip-ico" }, icon(PERM_ICON[o.permission] || "shield"));
  const front = h("button", { type: "button", class: "chip face", onclick: (e) => permMenu(e.currentTarget) }, permIco, permLabel);
  const back = h("button", { type: "button", class: "chip face back", onclick: (e) => permMenu(e.currentTarget) }, icon("alert"), "Full access");
  const flip = h("span", { class: "flip", "data-tip": "What Kite may do without asking" }, h("span", { class: "flip-inner" }, front, back));
  function setPerm(p, fromSeg) {
    o.permission = p;
    if (!fromSeg) permSeg.mark(p);
    paintOpts();
    optsChip.classList.toggle("danger", p === "full");
    saveOpts(o);
    permLabel.textContent = PERMS[p]?.label || p;
    permIco.replaceChildren(icon(PERM_ICON[p] || "shield"));
    flip.classList.toggle("flipped", p === "full");
    if (p !== "full") nudge(front);
    clearIntent();
  }
  flip.classList.toggle("flipped", o.permission === "full");

  // ---- model
  const modelLabel = h("span", { class: "ell" }, o.model || "Router");
  const modelIco = h("span", { class: "chip-ico" }, o.model ? modelLogo(o.model, 14) : icon("route"));
  loadModels().then(() => { if (o.model) modelIco.replaceChildren(modelLogo(o.model, 14)); });
  const setModel = (name) => {
    o.model = name;
    saveOpts(o);
    modelLabel.textContent = name || "Router";
    modelIco.replaceChildren(name ? modelLogo(name, 14) : icon("route"));
    nudge(modelChip);
  };
  const modelChip = h("button", { type: "button", class: "chip", "data-tip": "Model, or let the router pick per step", onclick: async () => {
    const ms = await loadModels();
    const avail = ms.models.filter(m => m.available);
    menu(modelChip, [{ label: "Router decides", icon: "route", desc: "By task, budget, provider health and cache", on: !o.model, pick: () => setModel("") }, "-",
      ...avail.map(m => ({ label: m.name, logo: modelLogo(m.name, 16), desc: `${m.provider} · $${m.price.input} / $${m.price.output} per 1M`, on: o.model === m.name, pick: () => setModel(m.name) })),
      ...(avail.length ? [] : [{ label: "No models ready", icon: "key", desc: "Add a key: kite auth set deepseek", pick: () => {} }])], null, "Model");
  } }, modelIco, modelLabel);

  // ---- textarea with a rotating example placeholder
  const ph = h("span", { class: "ph", "aria-hidden": "true" }, placeholder || EXAMPLES[0]);
  const taWrap = h("div", { class: "ta-wrap" }, ph, ta);
  let exI = 0;
  const rotate = setInterval(() => {
    if (!form.isConnected) return clearInterval(rotate);
    if (ta.value || document.hidden || reduced || !form.matches(":focus-within")) return;
    exI = (exI + 1) % EXAMPLES.length;
    morph(ph, EXAMPLES[exI], false);
  }, 3600);

  const hint = h("span", { class: "hint" }, h("kbd", {}, "/"), "commands", h("kbd", {}, "@"), "files", h("kbd", {}, "↵"), "run");
  const launch = h("span", { class: "launch", hidden: true, role: "status" });
  const row = h("div", { class: "prompt-row" }, modelChip, optsChip, h("span", { class: "spacer" }), launch, send);
  optsChip.classList.toggle("danger", o.permission === "full");
  form.append(ctx, pickerFold, palFold, taWrap, trayFold, row);

  // ---- intents: what kind of run this is
  let applying = false;
  const intentBtns = {};
  const paintIntent = () => { for (const [id, b] of Object.entries(intentBtns)) { b.classList.toggle("on", o.intent === id); b.setAttribute("aria-pressed", String(o.intent === id)); } };
  function clearIntent() { if (applying || !o.intent) return; o.intent = ""; saveOpts(o); paintIntent(); }
  const applyIntent = (it) => {
    applying = true;
    const keep = o.mode === "local" || o.mode === "cheap"; // a privacy or budget mode stays as chosen
    setPerm(it.set.permission);
    setVerify(it.set.verify);
    if (!keep) modeSeg.set(it.set.mode);
    offSw.set(it.set.offPeak);
    applying = false;
    o.intent = it.id;
    saveOpts(o);
    paintIntent();
    if (it.fill && !ta.value.trim()) { ta.value = it.fill; sync(); }
    if (!ta.value) morph(ph, it.ph, false);
    ta.focus();
  };
  // the kinds of run (ask, review, supervise, security review) are "/" commands
  const intents = null;

  // ---- starter prompts under the composer
  let startersFold = null;

  // ---- history (↑ / ↓ on the first line) and a saved draft
  let histAt = -1;
  const recall = (i) => {
    const hs = loadHist();
    histAt = Math.max(-1, Math.min(i, hs.length - 1));
    ta.value = histAt < 0 ? "" : hs[histAt];
    ta.setSelectionRange(ta.value.length, ta.value.length);
    sync(true);
  };
  ta.value = localStorage.getItem(DRAFT_KEY) || "";

  const sync = (fromHistory) => {
    autosize();
    const empty = !ta.value.trim();
    send.disabled = empty;
    ph.hidden = !!ta.value;
    if (startersFold) setFold(startersFold, empty);
    if (fromHistory !== true) { histAt = -1; localStorage.setItem(DRAFT_KEY, ta.value); }
    paintPal();
  };
  ta.addEventListener("input", sync);
  ta.addEventListener("click", paintPal);
  ta.addEventListener("blur", () => setTimeout(hidePal, 120));
  ta.addEventListener("keydown", (e) => {
    const palOpen = !palFold.classList.contains("closed") && palItems.length;
    if (palOpen && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault();
      selPal((palSel + (e.key === "ArrowDown" ? 1 : -1) + palItems.length) % palItems.length);
      return;
    }
    if (palOpen && (e.key === "Enter" || e.key === "Tab") && !e.isComposing) { e.preventDefault(); pickPal(palItems[palSel]); return; }
    const firstLine = !ta.value.slice(0, ta.selectionStart).includes("\n");
    if (e.key === "ArrowUp" && firstLine && (!ta.value || histAt >= 0) && loadHist().length) { e.preventDefault(); recall(histAt + 1); return; }
    if (e.key === "ArrowDown" && histAt >= 0) { e.preventDefault(); recall(histAt - 1); return; }
    if (e.key === "Escape") { hidePal(); toggleTray(false); togglePicker(false); return; }
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); form.requestSubmit(); }
  });

  // ---- submit: a dotted loader that morphs into the result
  const setLaunch = (state, text) => {
    launch.className = "launch " + state;
    launch.replaceChildren(state === "busy" ? braille() : icon(state === "ok" ? "check" : "x"), launch.querySelector(".launch-t") || h("span", { class: "launch-t" }, ""));
    morph(launch.querySelector(".launch-t"), text);
    launch.hidden = false;
    hint.hidden = true;
  };
  const resetLaunch = () => { launch.hidden = true; hint.hidden = false; launch.replaceChildren(); };
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const text = ta.value.trim();
    if (!text) return;
    if (!o.workspace) { nudge(wsBtn); pickNative(); return; }
    send.disabled = true;
    setLaunch("busy", "Starting task");
    try {
      const next = await onSubmit(text, o);
      localStorage.setItem(HIST_KEY, JSON.stringify([text, ...loadHist().filter(x => x !== text)].slice(0, 30)));
      localStorage.removeItem(DRAFT_KEY);
      setLaunch("ok", "Created");
      ta.value = "";
      sync(true);
      if (typeof next === "function") setTimeout(next, reduced ? 0 : 700);
      else setTimeout(resetLaunch, 1400);
    } catch (ex) {
      setLaunch("bad", "Failed");
      toast(ex.message, true);
      send.disabled = false;
      setTimeout(resetLaunch, 1800);
    }
  });
  sync(true);
  const wrap = h("div", { class: "composer" }, intents, form, starters ? forecastEl : null);
  return { el: wrap, call: callAgent, fill: (text) => { ta.value = text; sync(); ta.focus(); }, focus: () => { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); } };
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

// What a status is called on screen. "unverified" means the run ended and
// nothing checked the result, which is not the same as a failure.
const statusLabel = (st) => st === "unverified" ? "not verified" : st;

// A status as an icon that needs no word beside it: a dashed square has not
// started, a square that fills is running, a tick is done, a slash failed.
const STATUS_KIND = { running: "run", done: "ok", failed: "bad", unverified: "half", cancelled: "off", waiting: "ask" };
function statusIcon(st, size = 16) {
  const kind = STATUS_KIND[st] || "idle";
  const el = h("span", { class: "st-ico st-" + kind, role: "img", "aria-label": statusLabel(st), style: `--s:${size}px` });
  if (kind === "ok") el.append(tickSvg());
  if (kind === "off") el.append(icon("x"));
  return el;
}

function statusOf(s) {
  if (s.status === "running") return "running";
  if (s.state === "unverified" || s.status === "unverified") return "unverified";
  if (s.state === "done" || s.status === "done") return "done";
  if (s.state === "failed" || s.status === "failed") return "failed";
  return s.status || "idle";
}

// ---------- home ----------
async function renderHome() {
  const [all, setup] = await Promise.all([api("/sessions?limit=60"), api("/setup").catch(() => ({}))]);
  const sessions = all.filter(s => !s.parent_id);
  const recent = recentWorkspaces(sessions);
  if (localStorage.getItem("kite_trailer") !== TRAILER_CUT) openTrailer();
  // First run: one step at a time until a model and a project are set.
  const needKey = !!(setup.needs_setup && !setup.local_ready && setup.local && !setup.locked);
  if (needKey || (!loadOpts().workspace && !recent.length)) return renderWelcome(needKey);
  // start in the project used last
  if (!loadOpts().workspace) saveOpts({ ...loadOpts(), workspace: recent[0] });
  const pb = promptBox({
    placeholder: "Describe a task. Kite plans it, edits, runs the checks and verifies the result…",
    recent,
    starters: true,
    onSubmit: async (text, o) => {
      const s = await api("/sessions", { method: "POST", body: JSON.stringify({
        workspace: o.workspace, task: text, mode: o.mode, permission: o.permission, model: o.model, budget_usd: Number(o.budget || 0), no_verify: !o.verify,
        off_peak: !!o.offPeak, invariants: guardList(o),
      }) });
      rememberWorkspace(o.workspace);
      return () => { location.hash = "#/session/" + s.id; };
    },
  });
  // The home is the prompt. Earlier tasks are in the sidebar and one click away here.
  const cards = h("div", { class: "cards" }, ...[taskTimeline(sessions)].filter(Boolean), ...sessions.map((s, i) => sessionCard(s, i)));
  const more = fold(cards, false);
  const moreBtn = h("button", { type: "button", class: "dock-chip home-more", "aria-expanded": "false", onclick: () => {
    const open = more.classList.contains("closed");
    setFold(more, open);
    moreBtn.setAttribute("aria-expanded", String(open));
    moreBtn.classList.toggle("on", open);
  } }, icon("list"), h("span", {}, "All tasks"), h("span", { class: "dock-n" }, String(sessions.length)));
  const note = !sessions.length ? h("p", { class: "home-sub" }, h("span", { class: "onb-count" }, "Step 3 of 3"), "Describe what Kite should do in ", h("b", {}, base(loadOpts().workspace || recent[0] || "")), ". It plans, edits, runs the checks and shows you the result.")
    : setup.needs_setup && !setup.local_ready ? h("div", { class: "setup-note" }, icon("key"), h("span", {}, h("b", {}, "Add a model key to start. "), "Kite has no cloud model it can use yet."), h("a", { class: "btn small primary", href: "#/settings" }, "Open settings"))
    : null;
  // before anything starts: is a model server running on this computer?
  const apps = h("div", { class: "slot" }, agentApps(setup, null)), offer = h("div", { class: "slot" }), stats = h("div", { class: "slot" });
  scanLocal().then(l => { apps.replaceChildren(...[agentApps(setup, l)].filter(Boolean)); offer.replaceChildren(...[localOffer(l)].filter(Boolean)); });
  if (sessions.length) api("/stats?days=30").then(r => stats.replaceChildren(...[homeStats(r.stats)].filter(Boolean))).catch(() => {});
  const gallery = h("div", { class: "agents-wrap" });
  ensureAgents().then(list => {
    gallery.replaceChildren(...[agentStrip(list, (a) => pb.call(a))].filter(Boolean));
    // picked on the Agents page
    const a = list.find(x => x.name === state.callAgent);
    state.callAgent = "";
    // a task written in the superagent form comes whole
    if (state.draft) { pb.fill(state.draft); state.draft = ""; if (a) spawnAgent(pb.el, a); }
    else if (a) pb.call(a);
  });
  view().replaceChildren(
    h("div", { class: "hero clean stagger" },
      h("div", { class: "agent-av" }, glassMark(56), ...(sessions.length > 1 ? sessions.slice(0, 4).map((s, i) => h("a", { href: "#/session/" + s.id, title: s.title || "Untitled task", style: `--i:${i}` }, agentIcon(s.id, i === 1 ? 34 : i === 2 ? 30 : 22))) : [])),
      h("h1", {}, sessions.length ? "What should Kite do?" : "Your first task"),
      gallery,
      apps,
      note,
      pb.el,
      offer,
      sessions.length ? h("div", { class: "home-bar" }, moreBtn) : null,
      stats,
      startRow()),
    ...(sessions.length ? [more] : []));
  pb.focus();
}

// Four ways in for someone new, under the prompt until it is hidden.
function startRow() {
  if (localStorage.getItem("kite_start") === "0") return null;
  const card = (scene, title, text, go) => h(typeof go === "string" ? "a" : "button", typeof go === "string" ? { class: "start-card", href: go } : { class: "start-card", type: "button", onclick: go },
    h("span", { class: "start-scene", "aria-hidden": "true" }, scene), h("b", {}, title), h("span", { class: "start-text" }, text));
  // each card shows what it opens, as a small scene that plays in a loop
  const sTour = h("span", { class: "ss-tour" }, ...[0, 1, 2].map(i => h("i", { style: `--i:${i}` }, h("u", {}, icon("check")), h("s", {}))), h("em", {}));
  const sAgents = h("span", { class: "ss-agents" }, ...[[2, "#16a34a"], [5, "#7c5cff"], [6, "#f97316"], [0, "#0ea5e9"], [3, "#ec4899"]].map(([shape, color], i) => { const a = agentIcon({ shape, color }, 26); a.style.setProperty("--i", i); return a; }));
  const sHarness = h("span", { class: "ss-harness" }, h("span", { class: "ss-ring" }), h("span", { class: "ss-layers" }, ...[0, 1, 2, 3, 4].map(i => h("i", { style: `--i:${i}` }))));
  const sTrailer = h("span", { class: "ss-trailer" }, glassIcon(34), h("span", { class: "ss-play" }, icon("play")), h("span", { class: "ss-time" }, h("i", {})));
  const row = h("div", { class: "start-row rise play" },
    h("div", { class: "start-head" }, h("span", {}, "Start here"),
      h("button", { type: "button", class: "icon-btn", title: "Hide", "aria-label": "Hide these cards", onclick: () => { localStorage.setItem("kite_start", "0"); row.remove(); } }, icon("x"))),
    h("div", { class: "start-grid" },
      card(sTour, "Tutorial", "Eight short lessons with animated demos", () => openTour()),
      card(sAgents, "Agents", "27 built in. Call one with @ and its name", "#/agents"),
      card(sHarness, "Harness", "Check what this project gives its agents", "#/harness"),
      card(sTrailer, "Trailer", "Kite in 54 seconds, with sound", openTrailer)));
  return row;
}

// The latest tasks on one time axis: a row for each, a bar from its start to
// its end, coloured by how it ended. A task still running reaches "now".
function taskTimeline(sessions) {
  const list = sessions.slice(0, 8);
  if (list.length < 2) return null;
  const now = Date.now();
  const spans = list.map(s => { const a = Date.parse(s.created_at), st = statusOf(s); return { s, st, a, b: st === "running" ? now : Math.max(Date.parse(s.updated_at) || a, a) }; });
  // Tasks take seconds and the pauses between them hours, so the quiet
  // stretches are folded: each busy stretch keeps its true length, and a
  // dashed line marks where time was cut out.
  const busy = [];
  for (const x of [...spans].sort((p, q) => p.a - q.a)) {
    const last = busy[busy.length - 1];
    if (last && x.a <= last.b + Math.max((last.b - last.a) * .5, 15000)) last.b = Math.max(last.b, x.b);
    else busy.push({ a: x.a, b: x.b });
  }
  const work = busy.reduce((n, c) => n + Math.max(c.b - c.a, 1000), 0);
  const gap = busy.length > 1 ? work * .12 / (busy.length - 1) + work * .03 : 0;
  let at0 = 0;
  for (const c of busy) { c.x = at0; c.w = Math.max(c.b - c.a, 1000); at0 += c.w + gap; }
  const total = at0 - gap;
  const pos = (t) => { const c = busy.find(k => t <= k.b) || busy[busy.length - 1]; return (c.x + Math.min(Math.max(t - c.a, 0), c.w)) / total * 100; };
  const day = (t) => new Date(t).toDateString();
  const clock = (t) => new Date(t).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  const stamp = (t, prev) => prev != null && day(t) === day(prev) ? clock(t) : new Date(t).toLocaleDateString(undefined, { month: "short", day: "numeric" }) + " " + clock(t);
  const live = spans.some(x => x.st === "running");
  const ticks = [];
  let lastAt = -100;
  busy.forEach((c, i) => { const at = c.x / total * 100; if (at - lastAt >= 13 && at < 90) { ticks.push(h("span", { style: `left:${at.toFixed(2)}%` }, stamp(c.a, i ? busy[i - 1].a : null))); lastAt = at; } });
  const cuts = busy.slice(1).map(c => ((c.x - gap / 2) / total * 100).toFixed(2));
  const rows = spans.map((x, i) => {
    const left = pos(x.a), width = Math.max(pos(x.b) - left, 0);
    const note = h("span", { class: "tl-note" }, fmtDur(x.b - x.a), x.s.cost_usd ? " · " + usd(x.s.cost_usd) : "");
    return h("a", { class: "tl-row", href: "#/session/" + x.s.id, style: `--i:${i}`, "data-tip": statusLabel(x.st) + " · " + rel(x.s.updated_at) },
      h("span", { class: "tl-who" }, agentIcon(x.s.id, 18), h("span", { class: "ell" }, x.s.title || "Untitled task"), statusIcon(x.st, 14)),
      h("span", { class: "tl-track" }, ...cuts.map(c => h("i", { style: `left:${c}%` })),
        h("span", { class: "tl-bar tl-" + (STATUS_KIND[x.st] || "idle") + (left > 62 ? " flip" : ""), style: `left:${left.toFixed(2)}%;width:${width.toFixed(2)}%` }, note)));
  });
  const running = spans.filter(x => x.st === "running").length, failed = spans.filter(x => x.st === "failed").length;
  return h("div", { class: "card rise timeline", style: "--i:2" },
    h("div", { class: "card-head" }, h("h3", {}, "Timeline"),
      h("span", { class: "faint" }, `latest ${list.length} tasks`),
      running ? h("span", { class: "tl-count run" }, h("i", {}), running + " running") : null,
      failed ? h("span", { class: "tl-count bad" }, h("i", {}), failed + " failed") : null,
      cuts.length ? h("span", { class: "tl-legend" }, h("i", {}), "quiet time folded") : null),
    h("div", { class: "tl" },
      h("div", { class: "tl-axis" }, h("span", { class: "tl-who" }), h("span", { class: "tl-track" }, ...ticks, live ? h("b", {}, "now") : null)),
      ...rows));
}

// A band of agent outlines across the Agents page: each one turns slowly, and
// now and then one of them changes its shape and its colour.
function agentPattern() {
  const N = 22;
  const draw = (el, shape, color) => {
    const [body, ey] = AGENT_SHAPES[shape];
    el.style.setProperty("--c", color);
    el.innerHTML = `<svg viewBox="-1 -1 26 26">${body}<rect class="e" x="9.9" y="${ey - 2.6}" width="2.4" height="5.2" rx="1.2"/><rect class="e" x="14.3" y="${ey - 2.6}" width="2.4" height="5.2" rx="1.2"/></svg>`;
  };
  const tiles = Array.from({ length: N }, (_, i) => {
    const el = h("i", { style: `--d:${16 + (i * 7) % 13}s;--r:${i % 2 ? -1 : 1};--i:${i}` });
    draw(el, i % AGENT_SHAPES.length, AGENT_COLORS[(i * 3) % AGENT_COLORS.length]);
    return el;
  });
  const band = h("div", { class: "agent-pattern rise", "aria-hidden": "true" }, ...tiles);
  if (!reduced) {
    const tick = setInterval(() => {
      if (!band.isConnected) return clearInterval(tick);
      const el = tiles[Math.floor(Math.random() * N)];
      el.classList.add("swap");
      setTimeout(() => { draw(el, Math.floor(Math.random() * AGENT_SHAPES.length), AGENT_COLORS[Math.floor(Math.random() * AGENT_COLORS.length)]); el.classList.remove("swap"); }, 320);
    }, 700);
  }
  return band;
}

// The models Kite can use right now, as a row of logos under the home title:
// cloud providers with a key, and local servers that answer at this moment.
function agentApps(setup, local) {
  const ready = (setup.providers || []).filter(p => p.ready && !p.local).map(p => ({ name: p.name, title: p.name }));
  for (const s of (local && local.servers) || []) if (s.running && s.set_up) ready.push({ name: s.provider || s.name, title: s.label + " on this computer" });
  if (!ready.length) return null;
  const shown = ready.slice(0, 6);
  return h("a", { class: "agent-apps", href: "#/models", title: "Models Kite can use: " + ready.map(p => p.title).join(", ") },
    ...shown.map(p => h("span", { class: "app-dot" }, serverLogo(p.name, 14))),
    ready.length > shown.length ? h("span", { class: "app-dot more" }, "+" + (ready.length - shown.length)) : null,
    h("span", { class: "agent-apps-t" }, ready.length === 1 ? ready[0].title : `${ready.length} providers`));
}

// Sets up a model server found on this computer.
async function useLocalServer(s, btn) {
  if (btn) btn.disabled = true;
  try {
    const r = await api("/setup/local", { method: "POST", body: JSON.stringify({ name: s.name }) });
    state.models = null;
    scanLocal(true);
    toast(`${r.label} connected: ${r.chat_models} ${r.chat_models === 1 ? "model" : "models"}, nothing leaves this computer`);
    return true;
  } catch (ex) {
    toast(ex.message, true);
    if (btn) btn.disabled = false;
    return false;
  }
}
const modelsLine = (s) => `${s.models.length} ${s.models.length === 1 ? "model" : "models"}` + (s.models.length ? ": " + s.models.slice(0, 2).join(", ") + (s.models.length > 2 ? "…" : "") : "");

// A model server that runs here and is not set up yet: offered on the home.
function localOffer(local) {
  const skip = JSON.parse(localStorage.getItem("kite_local_skip") || "[]");
  const s = ((local && local.servers) || []).find(x => x.running && !x.set_up && x.models.length && !skip.includes(x.name));
  if (!s) return null;
  const use = h("button", { type: "button", class: "btn small primary", onclick: async () => { if (await useLocalServer(s, use)) renderHome(); } }, "Use it");
  const note = h("div", { class: "local-note rise" }, serverLogo(s.name, 18),
    h("span", {}, h("b", {}, `${s.label} is running on this computer. `), modelsLine(s) + ". Free, and nothing leaves the machine."),
    use,
    h("button", { type: "button", class: "icon-btn", "aria-label": "Not now", onclick: () => { localStorage.setItem("kite_local_skip", JSON.stringify([...skip, s.name])); note.remove(); } }, icon("x")));
  return note;
}

// The home's own numbers: what Kite did here in the last 30 days.
function homeStats(st) {
  if (!st || !st.runs) return null;
  // a figure counts up to its value when it is a plain number
  const cell = (v, k) => {
    const b = h("b", {}, v);
    const m = /^(\D*)(\d[\d,]*)(\D*)$/.exec(String(v));
    if (m && !reduced) ticker(b, Number(m[2].replace(/,/g, "")), x => m[1] + num(Math.round(x)) + m[3]);
    return h("div", { class: "hs" }, b, h("span", {}, k));
  };
  const secs = st.median_seconds || 0;
  return h("a", { class: "home-stats rise", href: "#/stats", title: "The last 30 days. Open Stats." },
    cell(num(st.runs), st.runs === 1 ? "task" : "tasks"),
    cell(Math.round((st.verified_rate || 0) * 100) + "%", "verified"),
    cell(usd(st.cost_usd), "spent"),
    cell(secs >= 90 ? Math.round(secs / 60) + "m" : Math.round(secs) + "s", "median time"),
    cell(num(st.files_changed || 0), "files changed"));
}

// A provider Kite does not recognize: its name and OpenAI-compatible
// address. Kite checks the key against {address}/models and sets up the
// chat models it finds there.
function customProviderForm(key, onDone, base = "") {
  const name = h("input", { placeholder: "Name, e.g. My lab", autocomplete: "off", spellcheck: "false", "aria-label": "Provider name" });
  const addr = h("input", { placeholder: "Address, e.g. https://api.example.com/v1", value: base, autocomplete: "off", spellcheck: "false", "aria-label": "Provider address" });
  const k = h("input", { type: "password", value: key, placeholder: "API key", autocomplete: "new-password", spellcheck: "false", "aria-label": "API key", hidden: !!key });
  const label = h("span", {}, "Scan models");
  const btn = h("button", { type: "submit", class: "btn primary" }, label);
  const err = h("p", { class: "error-text", hidden: true });
  const submit = async (e) => {
    e.preventDefault();
    if (!addr.value.trim()) return addr.focus();
    if (!k.value.trim()) return k.focus();
    btn.disabled = true; morph(label, "Scanning…"); err.hidden = true;
    try {
      onDone(await api("/setup/auto", { method: "POST", body: JSON.stringify({ key: k.value, base_url: addr.value.trim(), name: name.value.trim() }) }));
    } catch (ex) {
      err.textContent = ex.message; err.hidden = false;
      btn.disabled = false; morph(label, "Scan models");
    }
  };
  setTimeout(() => (base ? k : addr).focus(), 60);
  return h("form", { class: "custom-prov", onsubmit: submit },
    h("p", { class: "custom-prov-t" }, key ? "Another provider? Give its address and Kite scans the models this key can use." : "Kite scans the models this key can use at that address."),
    name, addr, k, h("div", { class: "custom-prov-row" }, btn), err);
}

// The trailer: once on the first open (new and updated installs alike), then
// from the palette. Muted autoplay, as browsers require; one click for sound.
// A new cut of the film gets a new number here, so it is shown once more.
const TRAILER_CUT = "8";
function openTrailer() {
  if (document.querySelector(".trailer-back")) return;
  localStorage.setItem("kite_trailer", TRAILER_CUT);
  const v = h("video", { src: "trailer.mp4?v=12", playsinline: true, controls: true, preload: "auto", "aria-label": "Kite trailer" });
  v.muted = true;
  if (!reduced) v.play().catch(() => {});
  const soundLabel = h("span", {}, "Sound on");
  const sound = h("button", { type: "button", class: "btn", onclick: () => {
    v.muted = !v.muted; soundLabel.textContent = v.muted ? "Sound on" : "Sound off";
    if (v.paused) v.play().catch(() => {});
  } }, soundLabel);
  const close = () => { v.pause(); back.remove(); document.removeEventListener("keydown", esc); };
  const esc = (e) => { if (e.key === "Escape") close(); };
  const start = h("button", { type: "button", class: "btn primary", onclick: close }, "Get started");
  const tour = h("button", { type: "button", class: "btn", onclick: () => { close(); openTour(); } }, "Tutorial");
  const back = h("div", { class: "trailer-back", onmousedown: (e) => { if (e.target === back) close(); } },
    h("div", { class: "trailer", role: "dialog", "aria-label": "Meet Kite" }, v,
      h("div", { class: "trailer-foot" },
        h("div", { class: "trailer-t" }, h("b", {}, "Meet Kite"), h("span", {}, "Agents you call by name. Work that is checked before it is done.")),
        sound, tour, start)));
  document.body.append(back);
  document.addEventListener("keydown", esc);
  start.focus();
}

// First run, one step on screen at a time: connect a model, pick a project
// (the system's folder dialog), then the home's prompt is step 3.
async function renderWelcome(needKey) {
  const total = 3;
  const n = needKey ? 1 : 2;
  const STEPS = ["Model", "Project", "First task"];
  const head = (title, sub) => [
    h("div", { class: "onb-top" }, glassMark(64),
      h("ol", { class: "onb-steps", "aria-label": `Step ${n} of ${total}` }, ...STEPS.map((s, i) =>
        h("li", { class: i + 1 < n ? "done" : i + 1 === n ? "on" : "" }, h("i", {}, i + 1 < n ? icon("check") : String(i + 1)), s)))),
    h("h1", {}, title),
    h("p", { class: "onb-sub" }, sub)];
  const card = h("div", { class: "onb rise" });
  view().replaceChildren(h("div", { class: "onb-wrap" }, card));

  if (needKey) {
    const key = h("input", { type: "password", placeholder: "Paste an API key", autocomplete: "new-password", spellcheck: "false", "aria-label": "API key" });
    const label = h("span", {}, "Connect");
    const btn = h("button", { type: "submit", class: "btn primary" }, label);
    const err = h("p", { class: "error-text", hidden: true });
    const connected = (r) => {
      state.models = null;
      toast(`${r.label} connected: ${r.chat_models} models`);
      renderHome();
    };
    const custom = h("div", {});
    const submit = async (e) => {
      e.preventDefault();
      const v = key.value.trim();
      if (!v) return key.focus();
      // an address pasted here: ask for its key next to it
      if (/^https?:\/\//i.test(v)) { key.value = ""; custom.replaceChildren(customProviderForm("", connected, v)); return; }
      btn.disabled = key.disabled = true; morph(label, "Checking…"); err.hidden = true; custom.replaceChildren();
      try {
        connected(await api("/setup/auto", { method: "POST", body: JSON.stringify({ key: v }) }));
      } catch (ex) {
        err.textContent = ex.message; err.hidden = false;
        btn.disabled = key.disabled = false; morph(label, "Connect");
        custom.replaceChildren(customProviderForm(v, connected));
      }
    };
    // what the key looks like, while it is typed
    const keyLogo = h("span", { class: "onb-key-logo" }, icon("key"));
    const hint = h("p", { class: "onb-hint", hidden: true });
    key.addEventListener("input", () => {
      const s = keyShape(key.value.trim());
      keyLogo.replaceChildren(s ? serverLogo(s[1], 18) : icon("key"));
      hint.hidden = !s;
      if (s) hint.textContent = `Looks like ${/^[AEIOU]/.test(s[2]) ? "an" : "a"} ${s[2]} key.`;
    });
    // first: is a model already running on this computer?
    const scanning = () => h("div", { class: "onb-scan" }, h("span", { class: "spinner" }), h("span", {}, "Checking this computer for local models…"));
    const localBox = h("div", { class: "onb-local" }, scanning());
    const paintLocal = (l) => {
      const run = (l.servers || []).filter(s => s.running && s.models.length);
      if (!run.length) {
        localBox.replaceChildren(h("div", { class: "onb-scan" }, icon("cpu"),
          h("span", {}, "No local model is running on this computer. Ollama, LM Studio, llama.cpp, vLLM and Jan are found here as soon as they run."),
          h("button", { type: "button", class: "btn small", onclick: () => { localBox.replaceChildren(scanning()); scanLocal(true).then(paintLocal); } }, "Check again")));
        return;
      }
      localBox.replaceChildren(h("div", { class: "onb-list-t" }, "Running on this computer"),
        ...run.map(s => {
          const b = h("button", { type: "button", class: "btn small primary", onclick: async () => { if (await useLocalServer(s, b)) renderHome(); } }, "Use");
          return h("div", { class: "onb-srv" }, h("span", { class: "app-tile" }, serverLogo(s.name, 18)),
            h("span", { class: "ell" }, h("b", {}, s.label), h("small", {}, modelsLine(s))), tag("running", "ok", true), b);
        }));
    };
    scanLocal(true).then(paintLocal);
    const KEY_PAGES = [["openai", "OpenAI", "https://platform.openai.com/api-keys"], ["anthropic", "Anthropic", "https://console.anthropic.com/settings/keys"], ["gemini", "Gemini", "https://aistudio.google.com/apikey"],
      ["deepseek", "DeepSeek", "https://platform.deepseek.com/api_keys"], ["openrouter", "OpenRouter", "https://openrouter.ai/keys"], ["mistral", "Mistral", "https://console.mistral.ai/api-keys"],
      ["qwen", "Qwen", "https://modelstudio.console.alibabacloud.com/"], ["kimi", "Kimi", "https://platform.moonshot.ai/console/api-keys"], ["glm", "GLM", "https://z.ai/manage-apikey/apikey-list"],
      ["nvidia", "NVIDIA", "https://build.nvidia.com"], ["opencode", "OpenCode", "https://opencode.ai/auth"]];
    card.replaceChildren(...head("Connect a model", "Kite works with a model on this computer or with any cloud provider. It recognizes a pasted key and picks the models."),
      localBox,
      h("div", { class: "onb-or" }, "or paste a cloud key"),
      h("form", { class: "onb-key", onsubmit: submit }, h("label", { class: "onb-key-in" }, keyLogo, key), btn),
      hint,
      err,
      custom,
      h("div", { class: "onb-provs" }, h("div", { class: "onb-list-t" }, "No key yet? Get one from"),
        h("div", { class: "onb-prov-grid" }, ...KEY_PAGES.map(([k, label, url]) => h("a", { class: "onb-prov", href: url, target: "_blank", rel: "noopener" }, serverLogo(k, 16), label)))),
      h("p", { class: "onb-note" }, icon("shield"), h("span", {}, "Keys are encrypted on this computer and sent only to their provider. A server on another computer? ", h("a", { href: "#/models" }, "Add it by its address"), ".")));
    setTimeout(() => key.focus(), 60);
    return;
  }

  const use = (path) => {
    if (!path) return;
    const o = loadOpts();
    o.workspace = path;
    saveOpts(o);
    rememberWorkspace(path);
    renderHome();
  };
  const err = h("p", { class: "error-text", hidden: true });
  const pickLabel = h("span", {}, "Choose a folder…");
  const pick = h("button", { type: "button", class: "btn primary onb-pick", onclick: async () => {
    pick.disabled = true; err.hidden = true; morph(pickLabel, "Waiting for the folder window…");
    try {
      const r = await api("/folders/pick", { method: "POST" });
      if (r.path) return use(r.path);
    } catch (ex) { err.textContent = ex.message; err.hidden = false; }
    pick.disabled = false; morph(pickLabel, "Choose a folder…");
  } }, icon("folderOpen"), pickLabel);
  const typed = h("input", { placeholder: "Or paste a path, e.g. C:\\code\\my-app", spellcheck: "false", autocomplete: "off", "aria-label": "Project path" });
  const typedForm = h("form", { class: "onb-key", onsubmit: (e) => { e.preventDefault(); use(typed.value.trim()); } }, typed, h("button", { type: "submit", class: "btn" }, "Use"));
  const found = h("div", { class: "onb-list", hidden: true });
  card.replaceChildren(...head("Pick a project", "The folder Kite may work in, usually a code repository. It reads and edits only inside it; anything risky asks you first."),
    pick, err, found, typedForm);
  api("/folders").then(f => { if (!f.can_pick) { pick.hidden = true; typed.focus(); } }).catch(() => {});
  api("/folders/projects").then(r => {
    const list = (r.projects || []).slice(0, 5);
    if (!list.length) return;
    found.hidden = false;
    found.replaceChildren(h("div", { class: "onb-list-t" }, "Found on this computer"),
      ...list.map(p => h("button", { type: "button", class: "onb-row", onclick: () => use(p.path) },
        icon("folder"), h("span", { class: "ell" }, h("b", {}, base(p.path)), h("small", {}, p.path)), h("span", { class: "faint" }, rel(p.changed)))));
  }).catch(() => {});
}

function sessionCard(s, i) {
  const st = statusOf(s);
  const r = statusIcon(st, 20);
  const bodyInner = h("div", {}, h("p", { class: "muted", style: "margin:0;font-size:12px" }, "Loading…"));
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
    else items.push("-", { label: "Delete task", icon: "x", red: true, desc: "Removes it and its history. Spending stays counted.", pick: () => deleteTask(s.id) });
    menu(moreBtn, items, "right", "Task");
  } }, icon("more"));
  const card = h("div", { class: "scard rise", "data-session": s.id, style: `--i:${Math.min(i, 8) + 4}` },
    h("div", { class: "scard-head", role: "button", tabindex: "0" },
      r,
      h("div", { style: "min-width:0" },
        h("div", { class: "scard-title" }, s.title || "Untitled task"),
        h("div", { class: "scard-meta" },
          h("span", { class: "st-word st-w-" + (STATUS_KIND[st] || "idle") }, statusLabel(st)), h("span", { class: "sep" }, "·"),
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
        n ? h("div", {}, h("h3", { style: "margin:2px 0 4px" }, sum.label), list) : h("p", { class: "muted", style: "margin:0 0 6px;font-size:12px;border-top:1px solid var(--line);padding-top:10px" }, sum.task || "No plan recorded for this task."),
        ...(n ? [h("div", { class: "progress", style: "margin-top:6px" }, bar)] : []),
        h("div", { class: "checklist-foot" },
          n ? counter : null,
          sum.verify && !(sum.verify.ok && sum.verify.checked === 0) ? tag(sum.verify.ok ? "verified" : "not verified", sum.verify.ok ? "ok" : "bad") : null,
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

  const statusTag = (x) => h("span", { class: "tag " + x, "data-tip-key": statusLabel(x) }, statusIcon(x, 13), statusLabel(x));
  const statusSlot = h("span", {}, statusTag(st));
  const stopBtn = h("button", { class: "btn small danger", hidden: st !== "running", onclick: () => api(`/sessions/${s.id}/cancel`, { method: "POST" }).then(() => toast("Stopping…")).catch(ex => toast(ex.message, true)) }, icon("stop"), "Stop");
  const setStatus = (x) => { st = x; statusSlot.replaceChildren(statusTag(x)); stopBtn.hidden = x !== "running"; };

  const feed = h("div", { class: "feed" });
  // Approvals: one card from the agent, a checklist of what it wants to do.
  const pending = new Map();
  const apList = h("div", { class: "ap-list" });
  const apQ = h("div", { class: "ap-q" });
  const apCount = h("span", { class: "ap-count" });
  let apBusy = false;
  const decide = async (pick) => {
    if (apBusy) return;
    apBusy = true;
    paintApprovals();
    for (const [aid, it] of [...pending]) {
      try { await api(`/sessions/${s.id}/approvals/${aid}`, { method: "POST", body: JSON.stringify({ decision: pick(it) }) }); dropApproval(aid); }
      catch (ex) { toast(ex.message, true); }
    }
    apBusy = false;
    paintApprovals();
  };
  const guardsFor = (act) => {
    const ws = s.workspace.replace(/\/+$/, "");
    if (act.kind === "write" && act.paths && act.paths.length) return act.paths.map(p => "no_write:" + (p.startsWith(ws + "/") ? p.slice(ws.length + 1) : p));
    if (act.kind === "exec" && act.command) return ["no_command:" + act.command.slice(0, 180)];
    if (act.kind === "network") return ["no_network"];
    return [];
  };
  const apBlock = h("button", { type: "button", class: "btn small ap-always", "data-tip": "Deny, and block the same thing in every later task in this project", onclick: async () => {
    const picked = [...pending.values()].filter(it => it.on);
    for (const it of picked) for (const inv of guardsFor(it.act)) {
      await api("/guards", { method: "POST", body: JSON.stringify({ workspace: s.workspace, invariant: inv, source: "denied: " + (it.act.summary || it.act.tool || "") }) }).catch(ex => toast(ex.message, true));
    }
    await decide(() => "deny");
    toast("Blocked in this project from now on");
  } }, "Always block");
  const apAlways = h("button", { type: "button", class: "btn small ap-always", "data-tip": "Approve, and stop asking for the same kind of action in this session", onclick: () => decide(it => it.on ? "always" : "deny") }, "Always allow");
  const apCancel = h("button", { type: "button", class: "btn small", onclick: () => decide(() => "deny") }, "Cancel");
  const apApprove = h("button", { type: "button", class: "btn small primary", onclick: () => decide(it => it.on ? "allow" : "deny") }, "Approve");
  const apCard = h("div", { class: "ap-card" },
    h("div", { class: "ap-head" }, leadIcon(22), h("b", {}, "Kite"), h("span", { class: "ap-sub" }, "needs your approval"), h("span", { class: "spacer" }), apCount),
    apQ, apList,
    h("div", { class: "ap-foot" }, apAlways, apBlock, h("span", { class: "spacer" }), apCancel, apApprove));
  const approvals = h("div", { class: "apbox", hidden: true }, apCard);
  function paintApprovals() {
    const all = [...pending.values()], on = all.filter(it => it.on).length;
    approvals.hidden = all.length === 0;
    apCard.classList.toggle("high", all.some(it => it.high));
    apQ.textContent = all.length === 1 ? "Can I go ahead with this action?" : `Can I go ahead with these ${all.length} actions?`;
    apCount.textContent = all.length > 1 ? `${on} of ${all.length} selected` : "";
    apApprove.textContent = all.length > 1 && on < all.length ? `Approve ${on}` : "Approve";
    apApprove.disabled = apAlways.disabled = apBusy || on === 0;
    apBlock.hidden = !all.some(it => it.on && guardsFor(it.act).length);
    apBlock.disabled = apBusy;
    apCancel.disabled = apBusy;
  }
  // Questions from the agent (ask_user): one card each, options as buttons.
  const asks = new Map();
  const askBox = h("div", { class: "apbox", hidden: true });
  const showAsk = (data) => {
    if (asks.has(data.id)) return;
    const input = h("input", { class: "ask-in", placeholder: (data.options || []).length ? "Or type another answer" : "Type your answer", maxlength: "2000" });
    const send = async (text) => {
      if (!text.trim()) return;
      el.classList.add("busy");
      try { await api(`/sessions/${s.id}/approvals/${data.id}`, { method: "POST", body: JSON.stringify({ answer: text.trim() }) }); dropApproval(data.id); }
      catch (ex) { el.classList.remove("busy"); toast(ex.message, true); }
    };
    const skip = () => api(`/sessions/${s.id}/approvals/${data.id}`, { method: "POST", body: JSON.stringify({ decision: "deny" }) }).then(() => dropApproval(data.id)).catch(ex => toast(ex.message, true));
    const el = h("div", { class: "ap-card ask-card rise" },
      h("div", { class: "ap-head" }, leadIcon(22), h("b", {}, "Kite"), h("span", { class: "ap-sub" }, "has a question")),
      h("div", { class: "ap-q" }, data.question),
      (data.options || []).length ? h("div", { class: "ask-opts" }, ...data.options.map(o => h("button", { type: "button", class: "btn small", onclick: () => send(o) }, o))) : null,
      h("form", { class: "ask-row", onsubmit: (e) => { e.preventDefault(); send(input.value); } }, input,
        h("button", { type: "button", class: "btn small ap-always", "data-tip": "Let Kite decide and say what it assumed", onclick: skip }, "Skip"),
        h("button", { type: "submit", class: "btn small primary" }, "Answer")));
    asks.set(data.id, el);
    askBox.append(el);
    askBox.hidden = false;
  };
  const dropApproval = (id) => {
    if (asks.has(id)) { asks.get(id).remove(); asks.delete(id); askBox.hidden = asks.size === 0; return; }
    const it = pending.get(id);
    if (!it) return;
    pending.delete(id);
    it.el.remove();
    paintApprovals();
  };
  let live = null;
  const calls = new Map();

  // run pipeline: each stage lights up as the state machine reaches it
  const STAGES = [["compile", "Compile", "target"], ["plan", "Plan", "list"], ["execute", "Execute", "terminal"], ["verify", "Verify", "shieldCheck"], ["done", "Done", "check"]];
  const STAGE_TIP = { compile: "Turns your request into a spec with acceptance checks", plan: "The model writes a step-by-step plan", execute: "Tools run, each one checked by the policy gate", verify: "Tests and acceptance checks; a failure goes back to repair", done: "Finished, or stopped with a reason" };
  const pipe = h("div", { class: "pipe rise", style: "--i:1" });
  const stages = {};
  STAGES.forEach(([k, label, ic], i) => {
    const line = i ? h("span", { class: "pipe-line" }, h("i")) : null;
    if (line) pipe.append(line);
    const sub = h("small", {}, "");
    const el = h("button", { type: "button", class: "pipe-node", "data-tip": STAGE_TIP[k], "aria-label": "Jump to " + label.toLowerCase(), onclick: () => jumpTo(k) },
      h("span", { class: "pipe-dot" }, icon(ic)), h("span", { class: "pipe-t" }, label, sub));
    stages[k] = { el, sub, line };
    pipe.append(el);
  });
  let stageAt = -1, actions = 0, repairs = 0;
  const lightStage = (k, how) => {
    const idx = STAGES.findIndex(x => x[0] === k);
    if (idx < 0) return;
    STAGES.forEach(([key], i) => {
      const st = stages[key];
      st.el.classList.toggle("done", i < idx || (how === "done" && i <= idx));
      st.el.classList.toggle("active", i === idx && !how);
      st.el.classList.toggle("bad", i === idx && how === "bad");
      if (st.line) st.line.classList.toggle("on", i <= idx);
    });
    stageAt = idx;
  };
  const jumpTo = (k) => {
    const el = feed.querySelector(`[data-stage="${k}"]`) || (k === "done" ? feed.lastElementChild : null);
    if (!el) return;
    const w = el.closest(".work");
    if (w) { w.classList.add("open"); w.querySelector(".fold").classList.remove("closed"); }
    setVerbose(true);
    el.scrollIntoView({ block: "center", behavior: reduced ? "auto" : "smooth" });
    el.classList.remove("flash");
    void el.offsetWidth;
    el.classList.add("flash");
  };
  // changed files are numbered like citations; hovering one end lights the other
  const HUES = ["#2f6bff", "#17a34a", "#d88a00", "#8e4ec6", "#0091a8", "#e5484d", "#c2410c"];
  const cites = new Map();
  const citeOf = (path) => { if (!cites.has(path)) cites.set(path, cites.size + 1); const n = cites.get(path); return { n, hue: HUES[(n - 1) % HUES.length] }; };
  const citeTag = (path) => h("span", { class: "cite", style: `--hue:${citeOf(path).hue}` }, String(citeOf(path).n));
  const linkPath = (el, path) => {
    el.dataset.path = path;
    el.style.setProperty("--hue", citeOf(path).hue);
    el.addEventListener("pointerenter", () => view().querySelectorAll(`[data-path="${CSS.escape(path)}"]`).forEach(x => x.classList.add("lit")));
    el.addEventListener("pointerleave", () => view().querySelectorAll(".lit").forEach(x => x.classList.remove("lit")));
  };

  const plan = checklist();
  const planBar = h("i");
  const planCount = h("span", { class: "muted tab", style: "font-size:12px" }, "");
  const planLabel = h("h3", {}, "Plan");
  const planEmpty = h("p", { class: "muted", style: "margin:0;font-size:12px" }, "The plan appears once Kite starts working.");
  let planSteps = [], planFromSpec = false;
  const paintPlan = (allDone) => {
    planEmpty.hidden = planSteps.length > 0;
    plan.update(planSteps, allDone);
    const n = planSteps.length, d = allDone ? n : stepsDone(planSteps);
    planCount.textContent = n ? `${d}/${n}` : "";
    planBar.style.width = n ? (d / n * 100) + "%" : "0";
  };

  const agentsList = h("div", { class: "agents tree-kids" });
  const railBase = document.createElementNS(SVGNS, "path");
  railBase.setAttribute("class", "rail-base");
  const railHot = document.createElementNS(SVGNS, "path");
  railHot.setAttribute("class", "rail-hot");
  const railSvg = document.createElementNS(SVGNS, "svg");
  railSvg.setAttribute("class", "rail");
  railSvg.setAttribute("aria-hidden", "true");
  railSvg.append(railBase, railHot);
  const leadDot = h("span", { class: "lead-dot" }, leadIcon(24));
  const tree = h("div", { class: "atree" }, railSvg,
    h("div", { class: "lead-row" }, leadDot, h("span", { class: "t" }, h("b", {}, "Lead agent"), h("span", {}, "Splits the work and merges the results"))),
    agentsList);
  const agentsCard = h("div", { class: "card", hidden: true }, h("div", { class: "card-head" }, icon("users"), h("h3", {}, "Agents"), h("span", { class: "muted tab", style: "font-size:12px" })), tree);
  // the connector bends toward the agent under the pointer, else the one still working
  let hotAgent = null, railY = null, railRAF = 0;
  const drawRail = () => {
    railRAF = 0;
    const kids = [...agentsList.children];
    if (!kids.length || agentsCard.hidden) return;
    const t = tree.getBoundingClientRect(), l = leadDot.getBoundingClientRect();
    const x0 = l.left + l.width / 2 - t.left, y0 = l.bottom - t.top + 3;
    const xk = kids[0].getBoundingClientRect().left - t.left - 3;
    const mid = (el) => { const r = el.querySelector(".agent-row").getBoundingClientRect(); return r.top + r.height / 2 - t.top; };
    const bend = (y) => `M${x0} ${y0} V${Math.max(y0, y - 9)} Q${x0} ${y} ${x0 + 9} ${y} H${xk}`;
    railBase.setAttribute("d", bend(mid(kids[kids.length - 1])));
    const target = mid(hotAgent && hotAgent.isConnected ? hotAgent : kids.find(k => !k.classList.contains("finished")) || kids[kids.length - 1]);
    railY = railY == null || reduced ? target : railY + (target - railY) * 0.2;
    if (Math.abs(target - railY) < 0.5) railY = target;
    railHot.setAttribute("d", bend(railY));
    if (railY !== target) railRAF = requestAnimationFrame(drawRail);
  };
  const kickRail = () => { if (!railRAF) railRAF = requestAnimationFrame(drawRail); };
  new ResizeObserver(kickRail).observe(tree);
  agentsList.addEventListener("pointerover", (e) => { const a = e.target.closest(".agent"); if (a && a !== hotAgent) { hotAgent = a; kickRail(); } });
  agentsList.addEventListener("pointerleave", () => { hotAgent = null; kickRail(); });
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
  const files = h("div", { class: "files" }, emptyScene(sceneDoc(), "No file changes yet."));

  const follow = promptBox({
    compact: true,
    placeholder: "Follow up…",
    note: `${base(s.workspace)} · ${s.mode} · ${PERMS[s.permission]?.label || s.permission}`,
    onSubmit: async (text) => {
      await api(`/sessions/${s.id}/messages`, { method: "POST", body: JSON.stringify({ content: text }) });
      setStatus("running");
    },
  });

  // ---- bottom dock: everything that is not the conversation lives here
  const panels = {};
  let openPanel = null;
  const sheet = h("div", { class: "dock-sheet", hidden: true });
  const togglePanel = (key) => {
    // a panel docked in the side column is already open there: show it, and leave the sheet closed
    if (panels[key] && panels[key].docked && openPanel !== key) { panels[key].body.scrollIntoView({ block: "nearest", behavior: reduced ? "auto" : "smooth" }); return; }
    openPanel = openPanel === key ? null : key;
    for (const [k, p] of Object.entries(panels)) { if (!p.docked) p.body.hidden = k !== openPanel; p.btn.classList.toggle("on", k === openPanel); p.btn.setAttribute("aria-expanded", String(k === openPanel)); }
    sheet.hidden = !openPanel;
    kickRail();
  };
  // ---- trajectory and statistics, both built from the same event stream
  const specBox = h("details", { class: "dock-sec spec-box", hidden: true }, h("summary", {}, "Spec: what must hold before and after"), specPre);
  const stat = { t0: 0, t1: 0, steps: 0, calls: 0, asks: 0, denied: 0, repairs: 0, checks: 0, failed: 0 };
  const trail = [], toolAt = new Map(), gateAt = new Map();
  let verdict = null, costData = null;
  const trailHead = h("div", { class: "tr-head" });
  const trailInv = h("div", { class: "tr-inv" });
  const trailList = h("div", { class: "tr-list" });
  const statGrid = h("div", { class: "stat-grid" });
  // where the commands run: on a server with a machine per session, say
  // whether this session's machine is up
  const machineRow = h("div", { class: "machine-row", hidden: true });
  let machineAt = 0;
  const machineDo = (action, btn) => {
    btn.disabled = true;
    api("/sessions/" + id + "/machine", { method: "POST", body: JSON.stringify({ action }) })
      .then(() => toast(action === "sleep" ? "The machine is asleep" : action === "wake" ? "The machine is awake" : "The next command starts in a fresh machine"))
      .catch(ex => toast(ex.message, true))
      .finally(() => { machineAt = 0; paintMachine(); });
  };
  const paintMachine = () => {
    if (Date.now() - machineAt < 15000) return;
    machineAt = Date.now();
    api("/sessions/" + id + "/machine").then(m => {
      if (!m.own) return;
      const mins = Math.max(1, Math.round((m.sleeps_in_seconds || 0) / 60));
      const used = m.memory_used_bytes ? machineMem(m.memory_used_bytes) + (m.memory ? " of " + m.memory : "") + " memory, " : "";
      const text = m.state === "running" ? "running, " + used + "sleeps after " + mins + " min unused"
        : m.state === "asleep" ? "asleep, wakes with the next command" : "starts with the first command";
      const act = (label, action, tip) => h("button", { type: "button", class: "btn small ghost", "data-tip": tip, onclick: (e) => machineDo(action, e.currentTarget) }, label);
      // a reset throws away what was installed, so it asks twice
      const reset = h("button", { type: "button", class: "btn small ghost", "data-tip": "Remove the machine; the next command starts in a fresh one. The project stays.", onclick: () => {
        if (reset.dataset.sure) return machineDo("reset", reset);
        reset.dataset.sure = "1"; reset.textContent = "Really reset?"; reset.classList.add("bad-text");
        setTimeout(() => { delete reset.dataset.sure; reset.textContent = "Reset"; reset.classList.remove("bad-text"); }, 4000);
      } }, "Reset");
      machineRow.className = "machine-row " + m.state;
      machineRow.replaceChildren(h("span", { class: "machine-dot" }), h("b", {}, "Own machine"),
        h("code", { class: "faint", "data-tip": "Image " + m.image + (m.memory ? ", " + m.memory + " memory" : "") + (m.cpus ? ", " + m.cpus + " CPUs" : "") }, m.name), h("span", { class: "muted" }, text),
        m.state === "none" ? null : h("div", { class: "machine-acts" },
          m.state === "running" ? act("Sleep", "sleep", "Stop the machine now. What was installed stays.") : act("Wake", "wake", "Start the machine now."), reset));
      machineRow.hidden = false;
    }).catch(() => {});
  };
  // what-if: replay this run with one more guard and see what it would have stopped
  const wiIn = h("input", { class: "guard-in", type: "text", placeholder: "Try a guard on this run: no_write:src/**", "aria-label": "Guard to try", spellcheck: "false" });
  const wiOut = h("div", { class: "wi-out", hidden: true });
  const tryGuard = async () => {
    const inv = wiIn.value.trim();
    if (!inv) return wiIn.focus();
    try {
      const r = await api(`/sessions/${s.id}/trajectory`, { method: "POST", body: JSON.stringify({ invariants: [inv] }) });
      const b = r.would_block || [];
      wiOut.hidden = false;
      wiOut.replaceChildren(
        h("div", { class: b.length ? "wi-hit" : "muted" }, b.length ? `Would have blocked ${b.length} action${b.length === 1 ? "" : "s"} of this run:` : "Nothing this run did would have been blocked."),
        ...b.slice(0, 8).map(v => h("code", { class: "tr-rule" }, v.subject)),
        h("button", { type: "button", class: "foot-btn", onclick: () => api("/guards", { method: "POST", body: JSON.stringify({ workspace: s.workspace, invariant: inv, source: "tried on " + (s.title || s.id) }) }).then(() => toast("Guard kept for this project")).catch(ex => toast(ex.message, true)) }, icon("shield"), "Keep for this project"));
    } catch (ex) { toast(ex.message, true); }
  };
  wiIn.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); tryGuard(); } });
  const getReceipt = async () => {
    try {
      const r = await api(`/sessions/${s.id}/receipt`);
      const a = h("a", { href: URL.createObjectURL(new Blob([JSON.stringify(r, null, 2) + "\n"], { type: "application/json" })), download: `kite-receipt-${s.id}.json` });
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 2000);
      toast(`Receipt saved · ${r.events} events · ${r.head.slice(0, 12)}`);
    } catch (ex) { toast(ex.message, true); }
  };
  const whatIf = h("div", { class: "dock-sec wi" },
    h("div", { class: "wi-row" }, wiIn, h("button", { type: "button", class: "btn small", onclick: tryGuard }, "Test"),
      h("button", { type: "button", class: "btn small", "data-tip": "A hash chain over every event plus the verdict. Check it later with: kite receipt --verify <file>", onclick: getReceipt }, icon("copy"), "Receipt")),
    wiOut);
  const track = (type, d, time) => {
    const t = time ? Date.parse(time) : Date.now();
    if (!stat.t0) stat.t0 = t;
    if (st === "running" || type === "done") stat.t1 = Math.max(stat.t1, t);
    switch (type) {
      case "state": trail.push({ k: "state", to: d.to }); if (d.to === "repair") stat.repairs++; break;
      case "tool_call": {
        stat.steps++;
        const e = { k: "tool", kind: d.kind, text: d.summary || d.tool, gate: "", by: "", ok: null };
        if (d.id) { toolAt.set(d.id, e); const g = gateAt.get(d.id); if (g) { e.gate = g.decision; e.by = g.by; } }
        trail.push(e);
        break;
      }
      case "policy": {
        if (d.decision === "deny") stat.denied++;
        gateAt.set(d.id, d);
        const e = toolAt.get(d.id);
        if (e) { e.gate = d.decision; e.by = d.by; }
        break;
      }
      case "tool_result": { const e = toolAt.get(d.id); if (e) { e.ok = !!d.ok; if (!d.ok && !d.denied) stat.failed++; } break; }
      case "approval_request": stat.asks++; break;
      case "usage": if (!d.merged) stat.calls++; break;
      case "verify": stat.checks++; trail.push({ k: "verify", ok: !!d.ok, text: d.summary || (d.ok ? "passed" : "failed") }); break;
      case "trajectory": if (d.phase === "final" || !d.ok) verdict = d; break;
      default: return;
    }
    paintTrail();
    paintStats();
  };
  const paintTrail = debounce(() => {
    const v = verdict, bad = v ? (v.violations || []) : [];
    trailHead.replaceChildren(
      !v ? h("span", { class: "muted" }, st === "running" ? "Checked before every action. The proof over the whole run comes at the end." : "Open to prove the run from its event log.")
        : h("span", { class: "tr-verdict" }, tag(v.ok ? "invariants hold" : `${bad.length} violation${bad.length === 1 ? "" : "s"}`, v.ok ? "ok" : "bad"), h("span", { class: "muted" }, `${v.rules} rules over ${v.facts} facts`)));
    const inv = v ? (v.invariants || []) : [];
    trailInv.hidden = !inv.length && !bad.length;
    trailInv.replaceChildren(
      ...bad.map(x => h("div", { class: "tr-bad" }, icon("alert"), h("span", {}, x.rule, " ", h("code", {}, x.subject)))),
      ...inv.map(x => h("code", { class: "tr-rule" }, x)));
    const shown = trail.slice(-150);
    trailList.replaceChildren(...(shown.length ? shown.map(e =>
      e.k === "state" ? h("div", { class: "tr-state" }, e.to)
        : e.k === "verify" ? h("div", { class: "tr-row " + (e.ok ? "ok" : "bad") }, h("span", { class: "tr-dot" }), icon(e.ok ? "shieldCheck" : "alert"), h("span", { class: "tr-text" }, "verify: " + e.text))
          : h("div", { class: "tr-row " + (e.gate === "deny" ? "bad" : e.ok === false ? "warn" : e.ok ? "ok" : "") }, h("span", { class: "tr-dot" }), icon(KIND_ICON[e.kind] || "spark"), h("code", { class: "tr-text" }, e.text),
            e.gate === "deny" ? tag(e.by === "invariant" ? "blocked by invariant" : "denied", "bad") : e.gate === "ask" ? tag("asked", "warn") : e.ok === false ? tag("failed", "warn") : null))
      : [h("div", { class: "muted" }, "No steps yet.")]));
    panels.trajectory.badge.textContent = v ? (v.ok ? "holds" : `${bad.length} broken`) : "";
    panels.trajectory.btn.classList.toggle("bad", !!v && !v.ok);
  }, 60);
  const paintStats = debounce(() => {
    const c = costData && costData.total;
    const calls = costData && costData.by_model ? costData.by_model.reduce((n, r) => n + (r.calls || 0), 0) : stat.calls;
    const nFiles = files.querySelectorAll(".file").length;
    paintMachine();
    const cell = (v, k) => h("div", { class: "mini-stat" }, h("div", { class: "v" }, v), h("div", { class: "k" }, k));
    statGrid.replaceChildren(
      cell(c ? usd(c.cost_usd) : "$0.00", "cost"),
      cell(fmtDur((st === "running" ? Date.now() : stat.t1 || stat.t0) - stat.t0), "time"),
      cell(String(stat.steps), "actions"),
      cell(String(calls), "model calls"),
      cell(c ? num(c.prompt_tokens + c.completion_tokens) : "0", "tokens"),
      cell(pct(costData ? costData.cache_hit_rate : 0), "cache hits"),
      cell(String(nFiles), "files changed"),
      cell(String(stat.asks), "approvals"),
      cell(String(stat.denied), "blocked"),
      cell(String(stat.repairs), "repairs"));
    panels.stats.badge.textContent = c ? usd(c.cost_usd) : "";
  }, 80);

  const dockChip = (key, ico, label, ...body) => {
    const badge = h("span", { class: "dock-n" });
    const btn = h("button", { type: "button", class: "dock-chip", "aria-expanded": "false", onclick: () => togglePanel(key) }, icon(ico), h("span", {}, label), badge);
    const wrap = h("div", { class: "dock-panel", hidden: true }, h("div", { class: "dock-title" }, h("h3", {}, label), h("span", { class: "spacer" }), h("button", { class: "icon-btn", "aria-label": "Close", onclick: () => togglePanel(key) }, icon("x"))), ...body);
    sheet.append(wrap);
    panels[key] = { btn, badge, body: wrap };
    return btn;
  };
  // Apps this task started and commands it left running in the background.
  const apps = new Map(), earlyApps = [];
  const titleEl = h("h1", {}, s.title || s.id);
  let procs = [];
  const runApps = h("div", { class: "run-list" }), runProcs = h("div", { class: "run-list" });
  const paintRunning = () => {
    runApps.replaceChildren(...[...apps.values()].map(a => h("div", { class: "run-row" },
      h("span", { class: "app-tile" }, logo(a.name, 16)),
      h("span", { class: "t" }, h("b", {}, a.name), h("span", {}, a.status === "ready" ? `${a.tools} tool${a.tools === 1 ? "" : "s"} · started in ${fmtDur(a.ms || 0)}` : a.status === "failed" ? (a.error || "did not start") : "starting…")),
      tag(a.status, a.status === "ready" ? "ok" : a.status === "failed" ? "bad" : "", a.status === "starting"))));
    runProcs.replaceChildren(...procs.map(pr => h("div", { class: "run-row" },
      h("span", { class: "app-tile" }, icon("terminal")),
      h("span", { class: "t" }, h("b", {}, h("code", {}, pr.command)), h("span", {}, pr.running ? `${pr.id} · running for ${fmtDur(pr.seconds * 1000)}` : pr.exit < 0 ? `${pr.id} · stopped` : `${pr.id} · exited with code ${pr.exit}`)),
      pr.running ? h("button", { type: "button", class: "btn small danger", onclick: () => api(`/sessions/${s.id}/processes/${encodeURIComponent(pr.id)}/stop`, { method: "POST" }).then(r => { procs = r.processes || []; paintRunning(); toast("Stopped " + pr.id); }).catch(ex => toast(ex.message, true)) }, icon("stop"), "Stop") : tag(pr.exit < 0 ? "stopped" : "exited"))));
    runAppsSec.hidden = apps.size === 0;
    runProcsSec.hidden = procs.length === 0;
    if (panels.running) {
      const live = procs.filter(x => x.running).length, starting = [...apps.values()].filter(a => a.status === "starting").length, failed = [...apps.values()].filter(a => a.status === "failed").length;
      panels.running.btn.hidden = apps.size === 0 && procs.length === 0;
      panels.running.badge.textContent = starting ? "starting…" : failed ? `${failed} failed` : live ? `${live} running` : apps.size ? `${apps.size} app${apps.size === 1 ? "" : "s"}` : "";
      panels.running.btn.classList.toggle("busy", starting > 0 || live > 0);
    }
  };
  const runAppsSec = h("div", { class: "dock-sec", hidden: true }, h("div", { class: "run-h" }, "Apps"), runApps);
  const runProcsSec = h("div", { class: "dock-sec", hidden: true }, h("div", { class: "run-h" }, "Background commands"), runProcs, h("p", { class: "faint run-note" }, "They keep running after the task so you can use the result, and stop after 30 minutes without a new message."));
  const refreshRunning = () => api(`/sessions/${s.id}/processes`).then(r => {
    procs = r.processes || [];
    for (const a of r.apps || []) apps.set(a.name, a);
    paintRunning();
  }).catch(() => {});

  const detailsBtn = h("button", { type: "button", class: "dock-chip", title: "Show routing, state changes and timestamps in the conversation", onclick: () => setVerbose(!feed.classList.contains("verbose")) }, icon("list"), h("span", {}, "Details"));
  const setVerbose = (v) => { feed.classList.toggle("verbose", v); detailsBtn.classList.toggle("on", v); localStorage.setItem("kite_verbose", v ? "1" : ""); };
  const dock = h("div", { class: "dock" },
    dockChip("plan", "target", "Plan", pipe, h("div", { class: "dock-sec" }, planEmpty, plan, h("div", { class: "progress", style: "margin-top:10px" }, planBar)), specBox),
    dockChip("changes", "pencil", "Changes", files),
    dockChip("agents", "users", "Agents", agentsCard),
    dockChip("running", "terminal", "Running", runAppsSec, runProcsSec),
    dockChip("trajectory", "route", "Trajectory", trailHead, trailInv, trailList, whatIf),
    dockChip("stats", "activity", "Stats", machineRow, statGrid, costModels,
      h("div", { class: "s-meta" },
        h("span", { class: "chip", title: s.workspace }, icon("folder"), h("span", { class: "ell" }, base(s.workspace))),
        h("span", { class: "chip" }, icon("sliders"), s.mode),
        s.permission === "full" ? h("span", { class: "chip", style: "background:var(--red-soft);color:var(--red)" }, icon("alert"), "Full access")
          : h("span", { class: "chip" }, icon("shield"), PERMS[s.permission]?.label || s.permission),
        h("button", { class: "chip", title: "Copy session ID", onclick: () => navigator.clipboard.writeText(s.id).then(() => toast("Copied")) }, icon("copy"), s.id.slice(0, 12)))),
    h("span", { class: "spacer" }), detailsBtn);
  panels.agents.btn.hidden = true;
  panels.running.btn.hidden = true;
  panels.running.btn.addEventListener("click", () => { if (openPanel === "running") refreshRunning(); });
  // the checker can always be asked again: it re-proves the run from the stored event log
  panels.trajectory.btn.addEventListener("click", () => { if (openPanel === "trajectory") api(`/sessions/${s.id}/trajectory`).then(r => { verdict = r; paintTrail(); }).catch(() => {}); });
  setVerbose(!!localStorage.getItem("kite_verbose"));
  const syncDock = () => {
    panels.plan.badge.textContent = planCount.textContent || (stageAt >= 0 ? STAGES[stageAt][1] : "");
    panels.agents.btn.hidden = agents.size === 0;
    const busy = [...agents.values()].filter(a => !a.done).length;
    panels.agents.badge.textContent = agents.size ? (busy ? `${busy} working` : String(agents.size)) : "";
    panels.agents.btn.classList.toggle("busy", busy > 0);
    specBox.hidden = specCard.hidden;
    paintStats();
    const n = files.querySelectorAll(".file").length;
    panels.changes.badge.textContent = n ? String(n) : "";
  };

  // On a wide window the plan, the changes and the cost stay beside the conversation
  // instead of opening over it.
  const inspector = h("aside", { class: "inspector", "aria-label": "Task details", hidden: true });
  const wide = matchMedia("(min-width: 1320px)");
  const placePanels = () => {
    if (placed && !inspector.isConnected) { wide.removeEventListener("change", placePanels); return; }
    for (const k of ["plan", "changes", "stats"]) {
      const p = panels[k];
      p.docked = wide.matches;
      p.btn.hidden = wide.matches;
      if (wide.matches) { inspector.append(p.body); p.body.hidden = false; if (openPanel === k) togglePanel(k); }
      else { sheet.append(p.body); p.body.hidden = openPanel !== k; }
    }
    inspector.hidden = !wide.matches;
  };
  let placed = false;
  placePanels(); placed = true;
  wide.addEventListener("change", placePanels);

  view().replaceChildren(h("div", { class: "s-layout" }, h("div", { class: "chat" },
    h("div", { class: "s-head rise" },
      h("button", { class: "icon-btn back", "aria-label": "Back", onclick: () => { location.hash = "#/"; } }, icon("back")),
      agentIcon(s.id, 22),
      titleEl,
      h("div", { style: "display:flex;gap:8px;align-items:center" }, statusSlot, stopBtn)),
    feed,
    h("div", { class: "chat-foot" }, askBox, approvals, sheet, follow.el, dock)), inspector));

  const refreshCost = debounce(async () => {
    const c = await api(`/sessions/${s.id}/cost`).catch(() => null);
    if (!c || !c.total) return;
    ticker(costV, c.total.cost_usd, usd);
    ticker(cacheV, c.cache_hit_rate || 0, pct);
    costK.textContent = `${num(c.total.prompt_tokens)} in · ${num(c.total.completion_tokens)} out`;
    costData = c;
    paintStats();
    costModels.replaceChildren(h("table", {}, ...(c.by_model || []).map(r => h("tr", {}, h("td", {}, h("span", { class: "with-logo" }, modelLogo(r.key, 15), r.key)), h("td", { class: "num muted" }, r.calls + "×"), h("td", { class: "num" }, usd(r.cost_usd))))));
  }, 250);
  const refreshChanges = debounce(async () => {
    const d = await api(`/sessions/${s.id}/diff`).catch(() => ({ files: [] }));
    if (!d.files || !d.files.length) return;
    files.replaceChildren(...d.files.map(f => {
      const el = h("details", { class: "file" },
        h("summary", {}, citeTag(f.path), h("span", { class: "p" }, f.path), h("span", { class: "add-n" }, "+" + f.added), h("span", { class: "del-n" }, "−" + f.removed)),
        renderDiff(f.diff));
      linkPath(el, f.path);
      return el;
    }));
    syncDock();
  }, 300);

  const showApproval = (data) => {
    if (data.question) return showAsk(data);
    if (pending.has(data.id)) return;
    const p = data.prediction, act = data.secret ? { summary: `secret ${data.secret} → ${data.target}` } : (data.action || {});
    const high = !!p && p.risk === "high";
    const outcome = p && (p.predicted_outcome || p.outcome);
    const box = h("span", { class: "ap-check" }, icon("check"));
    const el = h("button", { type: "button", class: "ap-item on", role: "checkbox", "aria-checked": "true" },
      h("span", { class: "ap-ico" }, icon(data.secret ? "key" : KIND_ICON[act.kind] || "spark")),
      h("span", { class: "ap-main" },
        h("code", {}, act.summary || act.command || act.tool || "action"),
        h("span", { class: "ap-why" }, data.reason || "", outcome ? " · predicted: " + outcome : "")),
      p && p.risk ? tag("risk " + p.risk, high ? "bad" : p.risk === "medium" ? "warn" : "ok") : null,
      box);
    const it = { on: true, high, el, act };
    el.addEventListener("click", () => { it.on = !it.on; el.classList.toggle("on", it.on); el.setAttribute("aria-checked", String(it.on)); paintApprovals(); });
    pending.set(data.id, it);
    apList.append(el);
    paintApprovals();
    if (pending.size === 1) { apCard.classList.remove("rise"); void apCard.offsetWidth; apCard.classList.add("rise"); }
  };

  // ---- a turn: the user's message, then the agent's work and answers.
  // Activity rows are folded into "work" groups so the answer stays readable.
  let turn = null, group = null, lastRow = null, turnStart = 0, turnVerified = null, turnAnswers = [];
  const startTurn = (time) => {
    turn = h("div", { class: "turn" }, h("div", { class: "who" }, h("span", { class: "who-av kite" }, leadIcon(14)), "Kite"));
    feed.append(turn);
    group = null;
    turnStart = time ? Date.parse(time) : Date.now();
    turnVerified = null;
    turnAnswers = [];
  };
  const openGroup = (g, open) => { setFold(g.fold, open); g.el.classList.toggle("open", open); g.head.setAttribute("aria-expanded", String(open)); };
  const ensureGroup = () => {
    if (!turn) startTurn();
    if (group) return group;
    const label = h("span", { class: "work-label" }, "Working…");
    const meta = h("span", { class: "work-meta" });
    const body = h("div", { class: "work-body" });
    const fd = fold(body, false);
    const head = h("button", { type: "button", class: "work-head", "aria-expanded": "false" }, h("span", { class: "work-grid", "aria-hidden": "true" }, ...Array.from({ length: 16 }, (_, i) => h("i", { style: `--d:${(i % 4) + Math.floor(i / 4)}` }))), h("span", { class: "work-dot" }), label, meta, icon("chevron"));
    const el = h("div", { class: "work live" }, head, fd);
    const g = { el, head, label, meta, body, fold: fd, n: 0, issues: 0 };
    head.addEventListener("click", () => openGroup(g, fd.classList.contains("closed")));
    turn.append(el);
    group = g;
    return g;
  };
  // a new label comes in through a short blur, so the change is seen
  const say = (text) => {
    if (!group || !text) return;
    const g = group, l = g.label;
    // while earlier events are replayed nothing waits: only a live change is animated
    if (reduced || !l.isConnected || Date.now() - (g.said || 0) < 400) { clearTimeout(g.swap); l.classList.remove("swap"); l.textContent = text; g.said = Date.now(); return; }
    if (l.textContent === text) return;
    g.said = Date.now();
    l.classList.add("swap");
    clearTimeout(g.swap);
    g.swap = setTimeout(() => { l.textContent = text; l.classList.remove("swap"); }, 150);
  };
  const closeGroup = () => {
    if (!group) return;
    const g = group;
    g.el.classList.remove("live");
    clearTimeout(g.swap);
    g.label.classList.remove("swap");
    g.label.textContent = g.done ? g.done : g.n ? `Worked through ${g.n} step${g.n === 1 ? "" : "s"}` : "Thought it through";
    group = null;
  };
  const row = (ico, cls, ...body) => {
    const el = h("div", { class: "ev " + (cls || "") }, h("div", { class: "ev-ico" }, typeof ico === "string" ? icon(ico) : ico), h("div", { class: "ev-main" }, ...body));
    const g = ensureGroup();
    g.body.append(el);
    const c = " " + (cls || "") + " ";
    if (!c.includes(" quiet ")) g.n++;
    if (c.includes(" bad ") || c.includes(" warn ")) g.issues++;
    g.meta.textContent = g.issues ? `${g.issues} to check` : "";
    g.el.classList.toggle("flag", g.issues > 0);
    lastRow = el;
    return el;
  };
  const answer = (text) => {
    if (!turn) startTurn();
    closeGroup();
    const el = h("div", { class: "answer md" }, ...renderMarkdown(text));
    turn.append(el);
    turnAnswers.push(text);
    return el;
  };
  const userBubble = (text) => { feed.append(h("div", { class: "you" }, h("div", { class: "who" }, h("span", { class: "who-av" }, icon("user")), "You"), h("div", { class: "msg user" }, text))); };
  let liveText = "", liveRAF = 0;
  const paintLive = () => { liveRAF = 0; if (live) live.replaceChildren(...renderMarkdown(liveText)); };
  // follow live output only once the reader has scrolled down to it
  const stick = () => { if (scrollY > 40 && innerHeight + scrollY > document.body.scrollHeight - 220) scrollTo({ top: document.body.scrollHeight }); };

  const add = (type, data, time) => {
    data = data || {};
    track(type, data, time);
    switch (type) {
      case "session":
        userBubble(data.task || ""); startTurn(time); ensureGroup(); setStatus("running");
        if (!s.title && data.task) { s.title = data.task.split("\n")[0].slice(0, 80); titleEl.textContent = s.title; paintRecent(s.id); }
        for (const [d, t] of earlyApps.splice(0)) add("plugin", d, t);
        break;
      case "delta":
        if (!live) {
          if (!turn) startTurn(time);
          closeGroup();
          live = h("div", { class: "answer md typing" });
          turn.append(live);
          liveText = "";
        }
        liveText += data.text;
        if (!liveRAF) liveRAF = requestAnimationFrame(paintLive);
        break;
      case "assistant":
        if (live) { live.remove(); live = null; }
        if (data.content && data.content.trim()) answer(data.content);
        break;
      case "tool_call": {
        actions++;
        stages.execute.sub.textContent = `${actions} action${actions > 1 ? "s" : ""}`;
        const el = row(KIND_ICON[data.kind] || "spark", "", h("b", {}, data.tool), " ", h("code", {}, data.summary || ""));
        say(data.summary ? data.summary.replace(/^\$ /, "Running ") : data.tool);
        if (data.id) calls.set(data.id, el);
        break;
      }
      case "plugin": {
        apps.set(data.name, data);
        paintRunning();
        // an app can report before the first message of the task is on screen
        if (!turn) { if (data.status !== "starting") earlyApps.push([data, time]); return; }
        if (data.status === "ready") row(logo(data.name, 13), "quiet", `App ${data.name} is ready `, h("span", { class: "faint" }, `· ${data.tools} tool${data.tools === 1 ? "" : "s"} · ${fmtDur(data.ms || 0)}`));
        else if (data.status === "failed") row("plug", "warn", h("b", {}, `App ${data.name} did not start`), h("div", { class: "sub" }, data.error || ""), h("div", { class: "sub" }, "The task goes on without it."));
        break;
      }
      case "agent": {
        const face = agentIcon(data.name, 20);
        row(face, "agent-in", h("b", {}, "@" + data.name), " took the task ", data.description ? h("span", { class: "faint" }, "· " + data.description) : null,
          (data.apps || []).length ? h("div", { class: "sub" }, "Works with " + data.apps.join(", ") + " through Composio") : null);
        break;
      }
      case "skill": row("spark", "blue", "Loaded skill ", h("b", {}, data.name), data.description ? h("span", { class: "faint" }, " · " + data.description) : null); break;
      case "tools_found": row("search", "quiet", `Looked up app tools for "${data.query}" `, h("span", { class: "faint" }, (data.tools || []).length ? "· " + data.tools.join(", ") : "· nothing matched")); break;
      case "hook":
        if (data.skipped) row("terminal", "warn", "Hook not run ", h("code", {}, data.command), h("div", { class: "sub" }, data.reason || ""));
        else if (data.ok) row("terminal", "quiet", "Hook ", h("code", {}, data.command));
        else row("terminal", "bad", h("b", {}, "Hook failed "), h("code", {}, data.command), h("details", {}, h("summary", { class: "sub" }, `exit ${data.exit}`), h("pre", {}, data.output || "")));
        break;
      case "tool_result": {
        if (/_process$/.test(data.tool || "")) refreshRunning();
        const el = calls.get(data.id);
        const det = h("details", {}, h("summary", { class: "sub" }, data.denied ? "denied" : data.ok ? "output" : "failed"), h("pre", {}, data.output || ""));
        if (el) { el.classList.add(data.ok ? "ok" : "bad"); el.querySelector(".ev-main").append(det); }
        else row(data.ok ? "check" : "x", data.ok ? "ok" : "bad", h("b", {}, data.tool), det);
        break;
      }
      case "policy":
        if (data.decision === "allow") break;
        row("shield", data.decision === "deny" ? "bad" : "warn", tag(data.decision), " ", data.tool, data.by === "invariant" ? [" ", tag("invariant", "bad")] : null, h("div", { class: "sub" }, data.reason));
        break;
      case "approval_request": showApproval(data); break;
      case "approval":
        dropApproval(data.id);
        if (data.decision === "answer") row("user", "ok", "You answered ", h("b", {}, data.answer));
        else row("shield", data.decision === "deny" ? "bad" : "ok", "You chose ", tag(data.decision), data.reason ? h("div", { class: "sub" }, data.reason) : null);
        break;
      case "secret_use": row("key", "quiet", "Used secret ", h("code", {}, data.name), h("span", { class: "faint" }, ` for ${data.target} · the model never saw the value`)); break;
      case "state": {
        const el = row("route", "quiet", `${data.from || "start"} → ${data.to}`, data.reason ? h("span", { class: "faint" }, " · " + data.reason) : null);
        if (!feed.querySelector(`[data-stage="${data.to}"]`)) el.dataset.stage = data.to;
        say({ compile: "Understanding the task…", plan: "Planning…", execute: "Working…", verify: "Checking the result…", repair: "Fixing what the checks found…" }[data.to]);
        if (data.to === "repair") {
          repairs++;
          stages.verify.el.classList.add("warn");
          stages.verify.sub.textContent = `${repairs} repair${repairs > 1 ? "s" : ""}`;
          lightStage("execute");
        } else if (data.to === "done") lightStage("done", "done");
        else if (data.to === "unverified") {
          stages.verify.el.classList.add("warn");
          stages.verify.sub.textContent = "nothing checked";
          stages.done.sub.textContent = "not verified";
        } else if (data.to === "failed" || data.to === "cancelled") {
          lightStage(STAGES[Math.max(stageAt, 0)][0], "bad");
          stages.done.sub.textContent = data.to;
        } else lightStage(data.to);
        break;
      }
      case "route": row(modelLogo(data.model, 13), "quiet", `${data.model} `, h("span", { class: "faint" }, `(${data.tier}) · ${data.reason}`)); break;
      case "fallback": row(modelLogo(data.model, 13), "warn quiet", `fallback to ${data.model}`, h("div", { class: "sub" }, data.reason)); break;
      case "usage": refreshCost(); break;
      case "spec":
        specPre.textContent = data.formal || JSON.stringify(data.spec, null, 2);
        specCard.hidden = false;
        stages.compile.sub.textContent = data.class || "";
        row("target", "quiet", "Intent compiled: ", data.spec && data.spec.goal, h("div", { class: "sub" }, `${data.class} · ${(data.spec.postconditions || []).length} postconditions · ${(data.spec.risky_actions || []).length} risky actions`));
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
        stages.plan.sub.textContent = planSteps.length ? `${planSteps.length} steps` : "";
        paintPlan();
        break;
      case "foresight": {
        const p = data.prediction || {};
        row("eye", p.risk === "high" ? "bad" : p.risk === "medium" ? "warn" : "", "World model: ", p.predicted_outcome || p.outcome || "", " ", tag("risk " + p.risk, p.risk === "high" ? "bad" : p.risk === "medium" ? "warn" : "ok"), h("div", { class: "sub" }, data.action));
        break;
      }
      case "verify":
        turnVerified = data.ok && data.checked > 0 ? true : data.ok ? turnVerified : false;
        stages.verify.sub.textContent = data.ok ? (data.checked === 0 ? "nothing checked" : "passed") : "failed";
        row(data.ok ? "check" : "x", data.ok ? "ok" : "bad", data.ok && data.checked === 0 ? tag("nothing to check", "warn") : tag(data.ok ? "verified" : "verification failed", data.ok ? "ok" : "bad"), " ", data.summary || "",
          h("details", { open: !data.ok }, h("summary", { class: "sub" }, "report"), h("pre", {}, data.report || "")));
        if (planFromSpec) { planSteps = planSteps.map(x => ({ ...x, status: data.ok ? "done" : "pending" })); paintPlan(); }
        if (group) group.done = data.ok ? (data.checked ? `Checked the result: ${data.summary}` : "Checked the run's invariants") : "The checks failed";
        if (!data.ok && group) openGroup(group, true); // a failed check is never tucked away
        break;
      case "deferred":
        row("clock", "quiet", h("b", {}, "Waiting for off-peak prices"), " ", h("span", { class: "muted" }, `until ${clock(data.until)} · ${data.model}`));
        break;
      case "merge": {
        const m = data.merged || [], c = data.conflicts || [], r = data.refused || [];
        say("Merging the writers' changes…");
        const bad = c.length + r.length;
        const lines = [...m.map(x => `${x.deleted ? "deleted" : "merged "}  ${x.path}  (writer ${x.writer})`),
          ...r.map(x => `refused  ${x.path}  (writer ${x.writer}): ${x.reason}`),
          ...c.map(x => `conflict ${x.path}  (writers ${(x.writers || []).join(", ")}): ${x.reason}`)];
        row("layers", bad ? "warn" : "ok", h("b", {}, `Merge, wave ${data.wave}: `), `${m.length} file${m.length === 1 ? "" : "s"} merged`,
          c.length ? [" · ", tag(`${c.length} conflict${c.length === 1 ? "" : "s"}`, "warn")] : null,
          r.length ? [" · ", tag(`${r.length} refused`, "bad")] : null,
          lines.length ? h("details", { open: bad > 0 }, h("summary", { class: "sub" }, "files"), h("pre", {}, lines.join("\n"))) : null);
        refreshChanges();
        break;
      }
      case "precheck": {
        const checks = data.checks || [];
        const bad = checks.filter(c => !c.ok).length;
        row(bad ? "alert" : "check", bad ? "warn" : "quiet", bad ? `Preconditions: ${bad} of ${checks.length} failed` : `Preconditions: all ${checks.length} hold`,
          h("details", { open: bad > 0 }, h("summary", { class: "sub" }, "checks"), h("pre", {}, checks.map(c => `${c.ok ? "PASS" : "FAIL"}  ${c.name}`).join("\n"))));
        break;
      }
      case "trajectory": {
        if (data.phase !== "final" && data.ok) break; // the verify report already lists a passing check
        const v = data.violations || [];
        const inv = data.invariants || [];
        row(data.ok ? "shieldCheck" : "alert", data.ok ? "ok" : "bad",
          tag(data.ok ? "invariants hold" : `${v.length} invariant violation${v.length === 1 ? "" : "s"}`, data.ok ? "ok" : "bad"),
          " ", h("span", { class: "muted" }, `${data.rules} rules over ${data.facts} facts`),
          inv.length ? h("div", { class: "sub" }, "Run invariants: ", ...inv.map(x => h("code", {}, x)).flatMap((c, i) => i ? [" ", c] : [c])) : null,
          v.length ? h("pre", {}, v.map(x => `${x.rule}: ${x.subject}`).join("\n")) : null);
        break;
      }
      case "file_changed": {
        const el = row("pencil", "quiet", citeTag(data.path), h("code", {}, data.path), " ", h("span", { class: "add-n" }, "+" + data.added), " ", h("span", { class: "del-n" }, "−" + data.removed));
        linkPath(el, data.path);
        refreshChanges();
        break;
      }
      case "changes":
        if (!(data.files || []).length) { files.replaceChildren(emptyScene(sceneDoc(), "No file changes.")); feed.querySelectorAll(".undo-btn").forEach(b => b.remove()); }
        refreshChanges();
        break;
      case "command_reverted": {
        const back = data.paths || [], stuck = data.not_reverted || [];
        if (back.length) row("undo", "warn", h("b", {}, "Changes put back"), " ", h("span", { class: "muted" }, `a command changed ${back.join(", ")}, which a guard forbids`));
        if (stuck.length) row("alert", "bad", h("b", {}, "Guard broken"), " ", h("span", { class: "muted" }, `could not put back ${stuck.join(", ")}`));
        break;
      }
      case "resumed": row("alert", "warn", h("b", {}, "Picked up after an interruption"), " ", h("span", { class: "muted" }, `the previous run stopped in state ${data.from_state || "?"} and never finished`)); break;
      case "reverted": row("undo", "ok", h("b", {}, "Changes undone"), " ", h("span", { class: "muted" }, `${data.files} file${data.files === 1 ? "" : "s"} restored`)); break;
      case "subagent": {
        agentsCard.hidden = false;
        if (data.event === "start") say(`${data.role === "writer" ? "Writer" : "Researcher"}: ${data.task}`);
        let a = agents.get(data.subagent);
        if (!a) {
          const ico = agentIcon(data.subagent, 22);
          ico.classList.add("busy");
          const ind = h("span", { class: "ag-wrap" }, ico, h("span", { class: "ag-badge" }, icon("check")));
          const title = h("b", {}, data.task, data.role === "writer" ? [" ", tag("writer")] : null);
          const sub = h("span", { class: "working" }, "Working…");
          const resPre = h("pre", {});
          const body = fold(h("div", {}, resPre), false);
          const el = h("div", { class: "agent" }, h("div", { class: "agent-row", onclick: () => { if (a.done) setFold(body, body.classList.contains("closed")); } }, ind, h("span", { class: "t" }, title, sub)), body);
          a = { el, ind, sub, resPre, body, done: false };
          agents.set(data.subagent, a);
          agentsList.append(el);
          kickRail();
        }
        if (data.event === "tool_call" && data.data) { a.sub.textContent = `${data.data.tool} ${data.data.summary || ""}`; }
        if (data.event === "result") {
          a.done = true;
          const ok = data.ok !== false;
          a.ind.querySelector(".agent-ico").classList.remove("busy");
          a.ind.querySelector(".ag-badge").replaceChildren(icon(ok ? "check" : "x"));
          a.ind.classList.add(ok ? "done" : "bad");
          a.sub.className = "";
          a.sub.textContent = ok ? `Done · ${data.steps || 0} steps · ${usd(data.cost_usd)} · tap to read` : "Failed · tap to read";
          a.resPre.textContent = data.result || "";
          a.el.classList.add("finished");
          kickRail();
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
        const unverified = data.state === "unverified";
        if (!turn) startTurn(time);
        closeGroup();
        {
          const secs = time && turnStart ? Math.max(0, Math.round((Date.parse(time) - turnStart) / 1000)) : 0;
          const dur = secs >= 60 ? `${Math.floor(secs / 60)}m ${secs % 60}s` : `${secs}s`;
          const text = turnAnswers.join("\n\n");
          const copy = h("button", { type: "button", class: "foot-btn", title: "Copy the answer", onclick: () => navigator.clipboard.writeText(text).then(() => toast("Copied")) }, icon("copy"), "Copy");
          const bits = [`${data.steps} step${data.steps === 1 ? "" : "s"}`];
          if (data.repairs) bits.push(`${data.repairs} repair${data.repairs === 1 ? "" : "s"}`);
          if (data.files_changed) bits.push(`${data.files_changed} file${data.files_changed === 1 ? "" : "s"}`);
          bits.push(usd(data.cost_usd), dur);
          turn.append(h("div", { class: "turn-foot" + (ok || unverified ? "" : " bad") },
            ok ? (turnVerified ? tag("verified", "ok") : h("span", { class: "foot-state" }, icon("check"), "Done"))
              : unverified ? h("span", { class: "foot-state", "data-tip": "The task ended, but no test, build or check ran that could have failed." }, tag("not verified", "warn"))
              : h("span", { class: "foot-state" }, icon("x"), data.state === "cancelled" ? "Stopped" : "Did not finish"),
            data.invariants_hold === false ? tag("invariant broken", "bad") : null,
            h("span", { class: "foot-meta" }, bits.join(" · ")),
            h("span", { class: "spacer" }),
            data.files_changed ? h("button", { type: "button", class: "foot-btn undo-btn", "data-tip": "Put every file this task changed back as it was", onclick: () =>
              api(`/sessions/${s.id}/revert`, { method: "POST" }).then(r => toast(r.reverted ? `Restored ${r.reverted} file${r.reverted === 1 ? "" : "s"}` : "Nothing to undo")).catch(ex => toast(ex.message, true)) }, icon("undo"), "Undo") : null,
            data.files_changed ? h("button", { type: "button", class: "foot-btn", onclick: () => { if (openPanel !== "changes") togglePanel("changes"); } }, icon("pencil"), "View changes") : null,
            text ? copy : null));
          if (data.error) turn.append(h("div", { class: "turn-err" }, data.error));
          lastRow = null;
          turn = null;
        }
        setStatus(data.state === "done" ? "done" : unverified ? "unverified" : data.state === "cancelled" ? "cancelled" : "failed");
        if (ok) lightStage("done", "done");
        else if (unverified) stages.done.sub.textContent = "not verified";
        else if (!stages.done.sub.textContent) { lightStage(STAGES[Math.max(stageAt, 0)][0], "bad"); stages.done.sub.textContent = data.state; }
        if (ok && planSteps.length) paintPlan(true); // marking done ticks every step
        refreshChanges();
        refreshCost();
        setTimeout(refreshRunning, 400);
        break;
      }
      default: return;
    }
    if (time && lastRow && !lastRow.querySelector(".time")) {
      lastRow.querySelector(".ev-main").prepend(h("span", { class: "time" }, clock(time)));
    }
    syncDock();
    stick();
  };

  refreshCost();
  refreshChanges();
  refreshRunning();
  api(`/sessions/${s.id}/approvals`).then(list => list.forEach(r => showApproval(r))).catch(() => {});
  const types = ["delta", "assistant", "tool_call", "tool_result", "policy", "approval_request", "approval", "state", "route", "fallback", "usage", "spec", "schedule", "plan", "foresight", "verify", "verify_vacuous", "precheck", "trajectory", "merge", "deferred", "file_changed", "changes", "subagent", "memory", "compact", "warning", "model_error", "done", "session", "reverted", "secret_use", "plugin", "skill", "agent", "hook", "tools_found", "command_reverted", "resumed"];
  state.es = openStream(`/sessions/${encodeURIComponent(s.id)}/events`, (es, seen) => {
    for (const t of types) es.addEventListener(t, (e) => {
      seen(e);
      const ev = JSON.parse(e.data);
      add(ev.type, ev.data, ev.time);
    });
  });
}

// ---------- charts ----------
const SERIES = ["var(--accent)", "#2f6bff", "#17a34a", "#d88a00", "#8e4ec6", "#0091a8", "#e5484d", "#c2410c"];

function barList(rows, fmt) {
  const max = Math.max(1e-9, ...rows.map(r => r.value));
  return h("div", { class: "barlist" }, ...rows.map((r, i) => h("div", { class: "barlist-row", style: `--i:${i}` },
    h("div", { class: "barlist-top" }, r.href ? h("a", { href: r.href, class: "ell" }, r.label) : h("span", { class: "ell" }, r.label), h("span", { class: "tab" }, fmt(r.value))),
    h("div", { class: "barlist-track" }, h("i", { style: `width:${(r.value / max * 100).toFixed(1)}%;animation-delay:${i * 60}ms` })))));
}

// ---------- stats ----------
// One page, read top to bottom: the four numbers that matter, which models
// answered (share, speed, price per call), one chart, the budget, then the
// details for whoever wants them.
let statsDays = 30;
async function renderCost() {
  const days = statsDays;
  const [c, sessions, sr] = await Promise.all([api("/cost?days=" + days), api("/sessions?limit=200").catch(() => []), api("/stats?days=" + days).catch(() => null), loadModels()]);
  const S = (sr && sr.stats) || { by_day: [] };
  const t = c.total[0] || {};
  const secs = (v) => v ? (v < 1000 ? Math.round(v) + "ms" : (v / 1000).toFixed(1) + "s") : "—";
  const dur = (x) => { x = Math.round(x || 0); return !x ? "—" : x < 60 ? x + "s" : `${Math.floor(x / 60)}m ${x % 60}s`; };
  const titles = new Map(sessions.map(s => [s.id, s.title || "Untitled task"]));
  const budget = c.budget || {};

  // the four numbers
  const kpi = (value, fmt, label, sub) => {
    const v = h("div", { class: "kpi-v" }, fmt(0));
    typeof value === "number" ? ticker(v, value, fmt) : (v.textContent = value);
    return h("div", { class: "kpi" }, h("div", { class: "kpi-k" }, label), h("div", { class: "kpi-in" }, v, sub ? h("div", { class: "kpi-s" }, sub) : null));
  };
  // one dot per task, newest last: how the recent ones ended
  const tops = sessions.filter(s => !s.parent_id);
  const dots = tops.length > 1 ? h("div", { class: "kpi-dots", "aria-hidden": "true" }, ...tops.slice(0, 72).reverse().map((s, i) => h("i", { class: "kd-" + (STATUS_KIND[statusOf(s)] || "idle"), style: `--i:${i}`, "data-tip": (s.title || "Untitled task") + " · " + statusLabel(statusOf(s)) }))) : null;
  const kpis = h("div", { class: "kpis rise", style: "--i:1" },
    kpi(t.cost_usd || 0, usd, "Spent", S.cost_per_done_usd ? usd(S.cost_per_done_usd) + " per finished task" : num(t.calls || 0) + " model calls"),
    kpi(S.runs || 0, num, "Tasks", `${num(S.done || 0)} done · ${num(S.failed || 0)} failed`),
    kpi(S.verified_rate || 0, pct, "Verified", `${num(S.verified || 0)} checked by tests`),
    kpi(dur(S.median_seconds), (x) => x, "Median time", `${num(S.files_changed || 0)} files changed`));
  if (dots) kpis.children[1].querySelector(".kpi-in").append(dots);

  // the router: lines from your tasks to each model that answered
  const models = [...c.model].filter(m => m.calls > 0).sort((a, b) => b.calls - a.calls);
  const totalCalls = models.reduce((a, m) => a + m.calls, 0) || 1;
  const shown = models.slice(0, 6);
  const rest = models.slice(6);
  if (rest.length) shown.push({ key: rest.length + " more", calls: rest.reduce((a, m) => a + m.calls, 0), cost_usd: rest.reduce((a, m) => a + m.cost_usd, 0), p95_latency_ms: 0, other: true });
  const ROW = 64, H = Math.max(1, shown.length) * ROW;
  const svg = document.createElementNS(SVGNS, "svg");
  svg.setAttribute("viewBox", `0 0 100 ${H}`);
  svg.setAttribute("preserveAspectRatio", "none");
  svg.setAttribute("class", "route-lines");
  svg.style.height = H + "px";
  shown.forEach((m, i) => {
    const y = i * ROW + ROW / 2, share = m.calls / totalCalls;
    for (const cls of ["route-base", "route-flow"]) {
      const p = document.createElementNS(SVGNS, "path");
      p.setAttribute("d", `M0 ${H / 2} C 50 ${H / 2}, 50 ${y}, 100 ${y}`);
      p.setAttribute("class", cls);
      p.setAttribute("vector-effect", "non-scaling-stroke");
      p.style.strokeWidth = (1.5 + share * 5).toFixed(1);
      p.style.setProperty("--d", (2.6 - share * 1.6).toFixed(2) + "s");
      p.style.animationDelay = (i * 80) + "ms";
      if (cls === "route-flow") p.style.stroke = m.other ? "var(--faint)" : SERIES[(i + 1) % SERIES.length];
      svg.append(p);
    }
  });
  const routeRows = h("div", { class: "route-models" }, ...shown.map((m, i) => {
    const share = m.calls / totalCalls;
    return h("div", { class: "route-model", style: `--i:${i};height:${ROW}px` },
      h("span", { class: "route-dot", style: `background:${m.other ? "var(--faint)" : SERIES[(i + 1) % SERIES.length]}` }),
      m.other ? h("span", { class: "route-name muted" }, m.key) : h("span", { class: "route-name with-logo" }, modelLogo(m.key, 16), h("span", { class: "ell" }, m.key)),
      h("span", { class: "route-fig" }, h("b", {}, Math.round(share * 100) + "%"), h("small", {}, "of calls")),
      h("span", { class: "route-fig" }, h("b", {}, m.other ? "—" : secs(m.p95_latency_ms)), h("small", {}, "p95 speed")),
      h("span", { class: "route-fig" }, h("b", {}, usd(m.calls ? m.cost_usd / m.calls : 0)), h("small", {}, "per call")));
  }));
  const router = h("div", { class: "card rise route", style: "--i:2" },
    h("div", { class: "card-head" }, h("h3", {}, "Where your tasks went"), h("span", { class: "faint" }, num(t.calls || 0) + " model calls")),
    models.length ? h("div", { class: "route-body" },
      h("div", { class: "route-src", style: `height:${H}px` }, h("div", { class: "route-node" }, icon("spark"), h("span", {}, h("b", {}, num(S.runs || 0)), h("small", {}, S.runs === 1 ? "task" : "tasks")))),
      svg, routeRows)
      : h("p", { class: "muted route-empty" }, "No model has answered yet. Once tasks run, this shows which models Kite routed them to, how fast each answered and what a call cost."));

  // one chart: tasks or spend per day
  let mode = "tasks";
  const chart = h("div", { class: "day-chart" });
  let tip = null;
  const byDay = new Map(c.day.map(d => [d.key, d]));
  const series = S.by_day.length ? S.by_day.map(d => ({ day: d.day, runs: d.runs, done: d.done, failed: d.failed, cost: (byDay.get(d.day) || {}).cost_usd || 0 })) : [];
  const drawChart = () => {
    const val = (d) => mode === "tasks" ? d.runs : d.cost;
    const max = Math.max(1e-9, ...series.map(val));
    chart.replaceChildren(h("div", { class: "bars" + (mode === "tasks" ? " runs" : "") }, ...series.map((d, i) => {
      const v = val(d) / max;
      const b = h("div", { class: "b" + (v ? "" : " zero"), style: `height:${Math.max(3, v * 100)}%;animation-delay:${i * 12}ms` },
        mode === "tasks" && d.failed ? h("i", { style: `height:${d.failed / d.runs * 100}%` }) : null);
      b.addEventListener("pointerenter", () => {
        tip = h("div", { class: "tip" }, `${d.day} · ${d.runs} task${d.runs === 1 ? "" : "s"} · ${d.failed} failed · ${usd(d.cost)}`);
        document.body.append(tip);
        const r = b.getBoundingClientRect();
        tip.style.left = Math.min(innerWidth - tip.offsetWidth - 8, Math.max(8, r.left + r.width / 2 - tip.offsetWidth / 2)) + "px";
        tip.style.top = (r.top - 34) + "px";
      });
      b.addEventListener("pointerleave", () => { if (tip) tip.remove(); tip = null; });
      return b;
    })), series.length ? h("div", { class: "bars-x" }, h("span", {}, series[0].day), h("span", {}, series[series.length - 1].day)) : null);
  };
  drawChart();
  const chartCard = h("div", { class: "card rise", style: "--i:3" },
    h("div", { class: "card-head" }, h("h3", {}, "Per day"),
      segmented([["tasks", "Tasks"], ["spend", "Spend"]], mode, (v) => { mode = v; drawChart(); }).el),
    chart);

  // budget: one line
  const daily = budget.daily_usd || 0, spent = budget.spent_today || 0, warnAt = budget.downgrade_at || 0.8;
  const frac = daily ? Math.min(1, spent / daily) : 0;
  const budgetCard = h("div", { class: "card rise budget-line", style: "--i:4" },
    h("div", { class: "card-head" }, h("h3", {}, "Today's budget"),
      h("span", { class: "faint" }, daily ? `${usd(spent)} of ${usd(daily)} · ${usd(budget.per_task_usd || 0)} per task` : "no daily limit set"),
      h("span", { class: "spacer" }), h("a", { class: "btn small", href: "#/settings" }, "Change")),
    daily ? h("div", { class: "budget-track" }, h("i", { style: `width:${(frac * 100).toFixed(1)}%;background:${frac >= 1 ? "var(--red)" : frac >= warnAt ? "var(--amber)" : "var(--green)"}` }),
      h("span", { class: "budget-mark", style: `left:${warnAt * 100}%`, "data-tip": "Kite moves to cheaper models from here" })) : null);

  // the costliest tasks
  const top = [...c.session].filter(r => r.cost_usd > 0 || r.calls > 0).sort((a, b) => b.cost_usd - a.cost_usd || b.calls - a.calls).slice(0, 5);
  const topCard = top.length ? h("div", { class: "card rise", style: "--i:5" },
    h("div", { class: "card-head" }, h("h3", {}, "Costliest tasks")),
    barList(top.map(r => ({ label: titles.get(r.key) || r.key, value: r.cost_usd || 0, href: "#/session/" + r.key })), usd)) : null;

  // details, folded
  const table = (rows, label) => rows.length ? h("div", { class: "table-wrap" }, h("table", {},
    h("tr", {}, h("th", {}, label), h("th", { class: "num" }, "Calls"), h("th", { class: "num" }, "Tokens in"), h("th", { class: "num" }, "Cache hit"), h("th", { class: "num" }, "Tokens out"), h("th", { class: "num" }, "p95"), h("th", { class: "num" }, "Cost")),
    ...rows.map(r => h("tr", {}, h("td", {}, h("span", { class: "with-logo" }, label === "Provider" ? logo(PROVIDER_LOGO[r.key] || r.key, 16) : modelLogo(r.key, 16), r.key)), h("td", { class: "num" }, num(r.calls)), h("td", { class: "num" }, num(r.prompt_tokens)),
      h("td", { class: "num" }, pct(r.prompt_tokens ? r.cached_tokens / r.prompt_tokens : 0)), h("td", { class: "num" }, num(r.completion_tokens)),
      h("td", { class: "num muted" }, secs(r.p95_latency_ms)), h("td", { class: "num" }, usd(r.cost_usd))))))
    : h("p", { class: "empty" }, "No usage yet.");
  const details = h("details", { class: "card rise stats-details", style: "--i:6" },
    h("summary", {}, h("b", {}, "Details"), h("span", { class: "faint" }, ` · ${pct(t.prompt_tokens ? t.cached_tokens / t.prompt_tokens : 0)} cache hit · ${num(S.approvals || 0)} approvals · ${num(S.blocked || 0)} actions blocked · ${num(S.repairs || 0)} repairs`)),
    h("h4", {}, "By model"), table(c.model, "Model"), h("h4", {}, "By provider"), table(c.provider, "Provider"));

  const period = segmented([[7, "7 days"], [30, "30 days"], [90, "90 days"]], days, (v) => { statsDays = v; renderCost(); });
  view().replaceChildren(
    pageHead("Stats", `The last ${days} days.`, period.el),
    ...[kpis, taskTimeline(tops), router, chartCard, budgetCard, topCard, details].filter(Boolean));
}
// ---------- simple list pages ----------
function pageHead(title, lead, ...actions) {
  return h("div", { class: "page-head rise" },
    h("div", { style: "flex:1;min-width:0" }, h("h1", {}, title), lead ? h("p", { class: "muted" }, ...[].concat(lead)) : null),
    ...actions);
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
  const who = {};
  for (const r of recs) who[r.decided_by || "policy"] = (who[r.decided_by || "policy"] || 0) + 1;
  const byWho = Object.entries(who).sort((a, b) => b[1] - a[1]);
  const stat = (v, label, sub, cls) => { const el = h("div", { class: "kpi-v" + (cls ? " " + cls : "") }, "0"); ticker(el, v, num); return h("div", { class: "kpi" }, h("div", { class: "kpi-k" }, label), h("div", { class: "kpi-in" }, el, h("div", { class: "kpi-s" }, sub))); };
  const tools = {};
  for (const r of recs) tools[r.tool] = (tools[r.tool] || 0) + 1;
  const topTools = Object.entries(tools).sort((a, b) => b[1] - a[1]).slice(0, 5);

  const body = h("div", {});
  const paint = (f) => {
    const list = f === "all" ? recs : recs.filter(r => kind(r) === f);
    body.replaceChildren(list.length ? tableOf(["When", "Task", "Tool", "Action", "Decision", "By", "Reason", "Outcome"],
      list.map(r => h("tr", r.session_id ? { class: "click", onclick: () => { location.hash = "#/session/" + r.session_id; } } : {},
        h("td", { class: "muted", style: "white-space:nowrap" }, rel(r.time)), h("td", { class: "muted" }, r.session_id.slice(0, 10)),
        h("td", {}, r.tool), h("td", {}, h("code", {}, r.summary)), h("td", {}, tag(r.decision)), h("td", { class: "muted" }, r.decided_by),
        h("td", { class: "muted" }, r.reason), h("td", { class: "muted" }, r.outcome))))
      : h("p", { class: "empty" }, "Nothing here."));
  };
  paint("all");

  view().replaceChildren(
    pageHead("Activity", "Every action the agent tried and what the policy gate decided, newest first."),
    h("div", { class: "kpis rise", style: "--i:1" },
      stat(recs.length, "Decisions", "every action the agent tried"),
      stat(count("allow"), "Allowed", "by policy or a grant", "g"),
      stat(count("ask"), "Asked", "you decided first", "a"),
      stat(count("deny"), "Denied", "stopped by policy", "r")),
    h("div", { class: "band rise", style: "--i:2" },
      h("div", { class: "band-grid" },
        h("div", {}, h("div", { class: "band-sub" }, "Most gated tools"),
          topTools.length ? h("div", { class: "barlist dark" }, ...topTools.map(([tool, n], i) => h("div", { class: "barlist-row", style: `--i:${i}` },
            h("div", { class: "barlist-top" }, h("span", {}, tool), h("span", { class: "tab" }, String(n))),
            h("div", { class: "barlist-track" }, h("i", { style: `width:${(n / topTools[0][1] * 100).toFixed(1)}%;animation-delay:${i * 60}ms` })))))
            : h("p", { class: "band-sub" }, "No decisions yet.")),
        h("div", {}, h("div", { class: "band-sub" }, "Decided by"),
          byWho.length ? h("div", { class: "barlist dark" }, ...byWho.map(([who, n], i) => h("div", { class: "barlist-row", style: `--i:${i}` },
            h("div", { class: "barlist-top" }, h("span", {}, who || "policy"), h("span", { class: "tab" }, String(n))),
            h("div", { class: "barlist-track" }, h("i", { style: `width:${(n / byWho[0][1] * 100).toFixed(1)}%;animation-delay:${i * 60}ms` })))))
            : h("p", { class: "band-sub" }, "No decisions yet.")))),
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
      return h("li", { class: x && x.available ? "" : "off" }, modelLogo(n, 16), h("span", { class: "ell" }, n),
        h("span", { class: "tab muted" }, x ? `$${x.price.input} / $${x.price.output}` : ""));
    }))));
  view().replaceChildren(
    pageHead("Models", [`${ready} of ${m.models.length} ready · default mode `, h("b", {}, m.default_mode), " · each tier is a fallback chain, tried top to bottom"]),
    h("div", { class: "grid3 stagger" }, ...tierCards),
    h("div", { class: "card rise", style: "--i:6;margin-top:14px" }, h("div", { class: "card-head" }, h("h3", {}, "All models"), h("span", { class: "faint" }, "USD per 1M tokens, from config.yaml — keep prices current")),
      tableOf(["Alias", "Provider", "Model", "Context", "Input", "Cached", "Output", "Tiers", ""],
        m.models.map(r => h("tr", {}, h("td", {}, h("span", { class: "with-logo" }, modelLogo(r.name, 18), h("b", {}, r.name))), h("td", { class: "muted" }, r.provider), h("td", {}, h("code", {}, r.id)), h("td", { class: "num" }, num(r.context_window)),
          h("td", { class: "num" }, "$" + r.price.input), h("td", { class: "num" }, "$" + r.price.cached_input), h("td", { class: "num" }, "$" + r.price.output),
          h("td", { class: "muted" }, (r.tiers || []).join(", ")), h("td", {}, r.available ? tag("ready", "ok") : tag("no key", "warn")))),
        [3, 4, 5, 6])));
}

// ---------- apps ----------
async function renderPlugins() {
  const tested = new Map();
  const paint = async () => {
    const [p, sec] = await Promise.all([api("/plugins"), api("/secrets").catch(() => null)]);
    state.plugins = p;
    const missing = new Map((sec && sec.wanted || []).flatMap(w => w.by.map(app => [app + "\n" + w.name, w.name])));
    const needs = (name) => [...missing].filter(([k]) => k.startsWith(name + "\n")).map(([, n]) => n);
    const infoOf = new Map((p.catalog_info || []).map(c => [c.name, c]));
    const have = new Set(p.installed.map(m => m.name));
    const act = (promise, msg) => promise.then(() => { if (msg) toast(msg); return paint(); }).catch(ex => toast(ex.message, true));
    const test = (m) => {
      tested.set(m.name, { busy: true });
      paint();
      api(`/plugins/${encodeURIComponent(m.name)}/test`, { method: "POST" }).then(r => tested.set(m.name, r)).catch(ex => tested.set(m.name, { ok: false, error: ex.message })).then(paint);
    };
    const result = (m) => {
      const r = tested.get(m.name);
      if (!r) return null;
      if (r.busy) return h("div", { class: "app-test" }, h("span", { class: "spin-dot" }), "Starting it once to check…");
      if (!r.ok) return h("div", { class: "app-test bad" }, h("b", {}, "Did not start. "), r.error || "");
      return h("div", { class: "app-test ok" }, h("b", {}, `Works. ${r.tools.length} tool${r.tools.length === 1 ? "" : "s"}, started in ${fmtDur(r.ms || 0)}. `), h("span", { class: "muted" }, r.tools.slice(0, 40).join(", ") + (r.tools.length > 40 ? " …" : "")));
    };
    const install = (n) => {
      if (!p.local) return navigator.clipboard.writeText("kite plugin add " + n).then(() => toast("Copied: kite plugin add " + n));
      return api("/plugins", { method: "POST", body: JSON.stringify({ name: n }) }).then(() => {
        const sx = (infoOf.get(n) || {}).secrets || [];
        toast(sx.length ? `Connected ${n}. It needs ${sx.join(", ")}` : `Connected ${n}`);
        return paint();
      }).catch(ex => toast(ex.message, true));
    };
    view().replaceChildren(
      pageHead("MCP apps", p.local ? "MCP plugins, each in its own process behind the policy gate. A task starts right away; its apps join when they are ready."
        : ["MCP plugins, each in its own process behind the policy gate. Open the dashboard on the machine Kite runs on to change them, or use ", h("code", {}, "kite plugin add <name>")]),
      h("div", { class: "card rise", style: "--i:1" },
        h("div", { class: "card-head" }, h("h3", {}, "Connected"), h("span", { class: "faint" }, String(p.installed.length))),
        p.installed.length ? h("div", { class: "agents" }, ...p.installed.map((m, i) => h("div", { class: "agent", style: `--i:${i}` },
          h("div", { class: "agent-row", style: "cursor:default" },
            h("span", { class: "app-tile" }, logo(m.name, 18)),
            h("span", { class: "t" }, h("b", {}, m.name), h("span", {}, m.description || [m.command, ...(m.args || [])].join(" "))),
            h("span", { class: "muted app-perms" }, (m.permissions || []).join(", ") || "no extra permissions"),
            ...needs(m.name).map(n => h("a", { class: "btn small need-secret", href: "#/secrets?add=" + encodeURIComponent(n) }, icon("key"), "Add " + n)),
            m.enabled ? tag("on", "ok") : tag("off"),
            p.local ? h("button", { type: "button", class: "btn small", disabled: !!(tested.get(m.name) || {}).busy, onclick: () => test(m) }, "Test") : null,
            p.local ? h("button", { class: "icon-btn", "aria-label": "Actions for " + m.name, onclick: (e) => menu(e.currentTarget, [
              m.enabled ? { label: "Turn off", icon: "stop", desc: "New tasks will not start it", pick: () => act(api(`/plugins/${encodeURIComponent(m.name)}`, { method: "PATCH", body: JSON.stringify({ enabled: false }) }), `${m.name} is off`) }
                : { label: "Turn on", icon: "check", desc: "New tasks start it in the background", pick: () => act(api(`/plugins/${encodeURIComponent(m.name)}`, { method: "PATCH", body: JSON.stringify({ enabled: true }) }), `${m.name} is on`) },
              "-",
              { label: "Remove " + m.name, icon: "x", red: true, desc: "Its secrets stay in the vault", pick: () => { tested.delete(m.name); act(api(`/plugins/${encodeURIComponent(m.name)}`, { method: "DELETE" }), `Removed ${m.name}`); } }], "right") }, icon("more")) : null),
          result(m))))
          : emptyScene(scenePlug(), "No apps connected yet. Pick one from the catalog.")),
      h("div", { class: "card rise", style: "--i:2" },
        h("div", { class: "card-head" }, h("h3", {}, "Catalog"), h("span", { class: "faint" }, p.local ? "click to connect" : "click to copy the install command")),
        h("div", { class: "catalog" }, ...p.catalog.map(n => {
          const info = infoOf.get(n) || {};
          return h("button", { class: "cat" + (have.has(n) ? " have" : ""), disabled: have.has(n), title: info.setup || ("kite plugin add " + n), onclick: () => install(n) },
            h("span", { class: "app-tile" }, logo(n, 18)), h("span", {}, n, have.has(n) ? h("em", {}, "connected") : null), h("code", {}, info.description || ("kite plugin add " + n)));
        }))));
  };
  await paint();
}

// ---------- connections ----------
const renderAutomations = () => renderConnections("automations");
let schedulePreset = null;
const SCHEDULE_STARTS = [
  { name: "nightly-tests", title: "Run the tests every night", when: "Weekdays at 02:00", cron: "0 2 * * 1-5", task: "Run the tests. If any fail, find the cause, fix it and run them again. Summarize what changed." },
  { name: "weekly-deps", title: "Update the dependencies", when: "Mondays at 07:00", cron: "0 7 * * 1", task: "Update the dependencies to their latest compatible versions, run the tests and summarize what changed." },
  { name: "daily-todos", title: "Report what is left to do", when: "Every day at 09:00", cron: "0 9 * * *", task: "List the TODO and FIXME notes added in the last week and say which of them look urgent. Change nothing." },
];
async function renderConnections(mode) {
  const auto = mode === "automations";
  const tested = new Map();
  let chosen = null, filter = "", waiting = null;
  const stopWaiting = () => { if (waiting) { clearInterval(waiting.timer); waiting = null; } };
  const paint = async () => {
    const d = await api("/connections");
    const byName = new Map(d.providers.map(p => [p.name, p]));
    const act = (promise, msg) => promise.then(() => { if (msg) toast(msg); return paint(); }).catch(ex => toast(ex.message, true));
    const test = (c) => {
      tested.set(c.name, { busy: true });
      paint();
      api(`/connections/${encodeURIComponent(c.name)}/test`, { method: "POST" }).then(r => tested.set(c.name, r)).catch(ex => tested.set(c.name, { ok: false, checked: true, error: ex.message })).then(paint);
    };
    const result = (c) => {
      const r = tested.get(c.name);
      if (!r) return null;
      if (r.busy) return h("div", { class: "app-test" }, h("span", { class: "spin-dot" }), "Asking the service…");
      if (!r.ok) return h("div", { class: "app-test bad" }, h("b", {}, "Does not work. "), r.error || "");
      if (!r.checked) return h("div", { class: "app-test" }, "This service has no request that only checks the credentials.");
      return h("div", { class: "app-test ok" }, h("b", {}, `Works. Answered in ${r.ms || 0} ms.`));
    };
    const stateOf = (c) => c.missing ? tag("definition missing", "bad") : c.expired ? tag("expired", "bad")
      : c.auth === "oauth" ? tag(c.renews ? "OAuth, renews itself" : "OAuth", "ok") : tag(c.auth === "user" ? "user " + c.user : "token", "ok");
    const sub = (c) => [c.title, `${c.tools} tools`, ...Object.entries(c.vars || {}).map(([k, v]) => `${k} ${v}`)].join(" · ");

    const connected = h("div", { class: "card rise", style: "--i:1" },
      h("div", { class: "card-head" }, h("h3", {}, "Connected"), h("span", { class: "faint" }, String(d.connections.length))),
      d.connections.length ? h("div", { class: "agents" }, ...d.connections.map((c, i) => h("div", { class: "agent", style: `--i:${i}` },
        h("div", { class: "agent-row", style: "cursor:default" },
          h("span", { class: "app-tile" }, logo(c.provider, 18)),
          h("span", { class: "t" }, h("b", {}, c.name), h("span", {}, sub(c))),
          h("code", { class: "muted conn-tool" }, `api__${c.name}__…`),
          stateOf(c),
          d.local ? h("button", { type: "button", class: "btn small", disabled: !!(tested.get(c.name) || {}).busy, onclick: () => test(c) }, "Test") : null,
          d.local ? h("button", { class: "icon-btn", "aria-label": "Actions for " + c.name, onclick: (e) => menu(e.currentTarget, [
            { label: "Remove " + c.name, icon: "x", red: true, desc: "Kite forgets the credentials. Revoke the token at the service too.", pick: () => { tested.delete(c.name); act(api(`/connections/${encodeURIComponent(c.name)}`, { method: "DELETE" }), `Removed ${c.name}`); } }], "right") }, icon("more")) : null),
        result(c))))
        : emptyScene(scenePlug(), "Nothing connected yet. Pick a service below."));

    if (auto) {
      const [hk, sch] = await Promise.all([api("/hooks").catch(() => null), api("/schedules").catch(() => null)]);
      view().replaceChildren(
        pageHead("Automations", "Tasks that start without you: on a schedule, or when a service calls a webhook. Nobody watches these runs, so they get at most workspace-write and a budget."),
        ...[sch && schedulesCard(sch), hk && hooksCard(hk)].filter(Boolean));
      return;
    }
    const cards = [connected];
    if (d.locked) cards.unshift(h("div", { class: "card rise" }, h("p", { class: "muted" }, "The vault is locked, so connections cannot be shown or used. ", h("a", { href: "#/secrets" }, "Unlock it"), ".")));
    if (d.problems.length) cards.push(h("div", { class: "card rise" }, h("div", { class: "card-head" }, h("h3", {}, "Definitions with mistakes")),
      ...d.problems.map(x => h("p", { class: "app-test bad", style: "padding-left:0" }, x))));

    const p = chosen && byName.get(chosen);
    if (p && d.local && !d.locked) cards.push(form(p, d));

    const q = filter.trim().toLowerCase();
    const shown = d.providers.filter(x => !q || x.name.includes(q) || x.title.toLowerCase().includes(q));
    const search = h("input", { class: "conn-search", type: "search", placeholder: `Search ${d.providers.length} services`, value: filter, "aria-label": "Search services",
      oninput: (e) => { filter = e.target.value; grid.replaceChildren(...tiles(d.providers.filter(x => { const s = filter.trim().toLowerCase(); return !s || x.name.includes(s) || x.title.toLowerCase().includes(s); }))); } });
    const tiles = (list) => list.length ? list.map(x => h("button", { class: "cat" + (x.name === chosen ? " picked" : ""), title: x.help || x.title,
      onclick: () => {
        if (!d.local) return navigator.clipboard.writeText("kite connect add " + x.name).then(() => toast("Copied: kite connect add " + x.name));
        stopWaiting(); chosen = x.name; paint().then(() => { const f = document.querySelector(".conn-form"); if (f) f.scrollIntoView({ block: "nearest", behavior: "smooth" }); });
      } },
      h("span", { class: "app-tile" }, logo(x.name, 18)), h("span", {}, x.title, x.built_in ? null : h("em", {}, "yours")),
      h("code", {}, `${x.operations} operations · ${x.oauth === "browser" ? "token or OAuth" : x.auth === "none" ? "no sign-in" : "token"}`)))
      : [h("p", { class: "muted" }, "No service matches. Your own definition is one YAML file in ", h("code", {}, d.directory), ".")];
    const grid = h("div", { class: "catalog" }, ...tiles(shown));
    cards.push(h("div", { class: "card rise", style: "--i:2" },
      h("div", { class: "card-head" }, h("h3", {}, "Services"), h("span", { class: "faint conn-hint" }, d.local ? "click to connect" : "click to copy the command"), h("span", { class: "spacer" }), search),
      grid));

    view().replaceChildren(
      pageHead("Services", d.local ? "Service APIs as tools, one per operation. Kite adds the credentials to each request; the model never sees them. Reading is allowed, anything that changes data asks you first."
        : ["Service APIs as tools, one per operation. Open the dashboard on the machine Kite runs on to change them, or use ", h("code", {}, "kite connect add <service>")]),
      ...cards);
  };

  let hookForm = false, hookSecret = null;
  const hooksCard = (hk) => {
    const url = (x) => location.origin + x.path;
    const lastTag = (l) => !l ? tag("no delivery yet") : tag(`${l.result}${l.event ? " · " + l.event : ""}`, l.result === "started" || l.result === "ping" ? "ok" : l.result === "refused" || l.result === "failed" ? "bad" : "");
    const rows = hk.hooks.map((x, i) => h("div", { class: "agent", style: `--i:${i}` },
      h("div", { class: "agent-row", style: "cursor:default" },
        h("span", { class: "app-tile" }, logo(x.kind === "generic" ? "webhook" : x.kind, 18)),
        h("span", { class: "t" }, h("b", {}, x.name), h("span", {}, [x.permission, x.events.length ? x.events.join(", ") : "all events", x.workspace].join(" · "))),
        h("button", { type: "button", class: "btn small conn-addr", title: "Copy the address the service calls", "aria-label": "Copy the address of " + x.name, onclick: () => navigator.clipboard.writeText(url(x)).then(() => toast("Copied " + url(x))) }, icon("copy"), h("span", {}, "Address")),
        h("span", { class: "conn-last" }, lastTag(x.last)),
        hk.local ? h("button", { class: "icon-btn", "aria-label": "Actions for " + x.name, onclick: (e) => menu(e.currentTarget, [
          { label: "Copy the signing secret", icon: "key", desc: "Paste it into the service's webhook settings.", pick: () => api(`/hooks/${encodeURIComponent(x.name)}/secret`).then(r => navigator.clipboard.writeText(r.secret)).then(() => toast("Copied the secret of " + x.name)).catch(ex => toast(ex.message, true)) },
          { label: "Remove " + x.name, icon: "x", red: true, desc: "Deliveries to this address are refused from now on.", pick: () => api(`/hooks/${encodeURIComponent(x.name)}`, { method: "DELETE" }).then(() => { toast("Removed " + x.name); paint(); }).catch(ex => toast(ex.message, true)) }], "right") }, icon("more")) : null),
      x.last && x.last.detail ? h("div", { class: "app-test" + (x.last.result === "refused" || x.last.result === "failed" ? " bad" : "") }, x.last.detail) : null,
      x.last && x.last.session_id ? h("div", { class: "app-test" }, h("a", { href: "#/session/" + x.last.session_id }, "Open the run it started")) : null));
    const body = [];
    if (hookSecret) body.push(h("div", { class: "app-test ok conn-secret" }, h("b", {}, "Signing secret for " + hookSecret.name + ", shown once: "),
      h("code", {}, hookSecret.secret), h("button", { type: "button", class: "btn small", onclick: () => navigator.clipboard.writeText(hookSecret.secret).then(() => toast("Copied")) }, icon("copy"), "Copy")));
    if (hookForm && hk.local) body.push(newHookForm(hk));
    body.push(rows.length ? h("div", { class: "agents" }, ...rows)
      : h("p", { class: "muted conn-help" }, logoRow(["github", "slack", "stripe", "linear", "sentry"]), "A webhook lets GitHub, Slack, Stripe or any service start a task here. Each delivery must carry the hook's signature; the payload reaches the model as data, never as orders."));
    return h("div", { class: "card rise", style: "--i:2" },
      h("div", { class: "card-head" }, h("h3", {}, "Webhooks"), h("span", { class: "faint" }, String(hk.hooks.length)), h("span", { class: "spacer" }),
        hk.local && !hk.locked ? h("button", { type: "button", class: "btn small", onclick: () => { hookForm = !hookForm; hookSecret = null; paint(); } }, hookForm ? "Close" : "Add webhook") : null),
      ...body);
  };
  const newHookForm = (hk) => {
    const field = (label, input, hint) => h("label", { class: "conn-field" }, h("span", {}, label), input, hint ? h("small", { class: "faint" }, hint) : null);
    const name = h("input", { maxlength: "40", autocomplete: "off", spellcheck: "false", placeholder: "issues" });
    const kind = h("select", { class: "sel" }, ...hk.kinds.map(k => h("option", { value: k }, k === "github" ? "GitHub" : k === "slack" ? "Slack" : k === "stripe" ? "Stripe" : "Generic (X-Kite-Signature)")));
    const ws = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "/home/you/project" });
    const task = h("textarea", { rows: "3", placeholder: "Triage the new {{event}}: label it and suggest a fix." });
    const perm = h("select", { class: "sel" }, h("option", { value: "read-only" }, "read-only"), h("option", { value: "workspace-write" }, "workspace-write"));
    const events = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "issues.opened, pull_request" });
    const secret = h("input", { type: "password", autocomplete: "new-password" });
    const submit = (e) => {
      e.preventDefault();
      const body = { name: name.value.trim(), kind: kind.value, workspace: ws.value.trim(), task: task.value, permission: perm.value,
        events: events.value.split(",").map(x => x.trim()).filter(Boolean), secret: secret.value };
      api("/hooks", { method: "POST", body: JSON.stringify(body) }).then(r => {
        hookForm = false; hookSecret = r.secret ? { name: r.hook.name, secret: r.secret } : null;
        toast("Added webhook " + r.hook.name); paint();
      }).catch(ex => toast(ex.message, true));
    };
    return h("form", { class: "conn-form conn-hook", onsubmit: submit },
      h("div", { class: "conn-grid" }, field("Name", name, "Part of the address: /hooks/<name>"), field("Sent by", kind),
        field("Project", ws, "Inside the server's workspace roots"), field("Permission", perm, "The run is unattended: full is not offered")),
      field("Task", task, "{{event}} and {{payload}} are filled in; the payload is added at the end otherwise"),
      h("div", { class: "conn-grid" }, field("Only these events", events, "Empty: every event"),
        field("Signing secret", secret, "Leave empty to have one made. Slack and Stripe: paste theirs")),
      h("div", { class: "conn-actions" }, h("button", { type: "submit", class: "btn primary" }, "Add webhook")));
  };

  let scheduleForm = false;
  const schedulesCard = (sc) => {
    const lastTag = (x) => x.running ? tag("running", "ok", true) : !x.last_run ? tag("not run yet")
      : tag(x.last_result || "started", x.last_result === "failed" ? "bad" : x.last_result === "skipped" ? "" : "ok");
    const act = (p, msg) => p.then(() => { toast(msg); paint(); }).catch(ex => toast(ex.message, true));
    const rows = sc.schedules.map((x, i) => h("div", { class: "agent", style: `--i:${i}` },
      h("div", { class: "agent-row", style: "cursor:default" },
        h("span", { class: "app-tile" }, icon("clock")),
        h("span", { class: "t" }, h("b", {}, x.name), h("span", {}, [x.cron, x.permission, x.workspace].join(" · "))),
        h("span", { class: "muted conn-tool" }, !x.enabled ? "off" : x.next_run ? "next " + when(x.next_run) : "no coming time"),
        h("span", { class: "conn-last" }, lastTag(x)),
        sc.local ? h("button", { class: "icon-btn", "aria-label": "Actions for " + x.name, onclick: (e) => menu(e.currentTarget, [
          { label: "Run now", icon: "spark", desc: "Start the task once, now.", pick: () => api(`/schedules/${encodeURIComponent(x.name)}/run`, { method: "POST" }).then(r => { toast("Started " + x.name); location.hash = "#/session/" + r.session_id; }).catch(ex => toast(ex.message, true)) },
          { label: x.enabled ? "Switch off" : "Switch on", icon: "clock", desc: x.enabled ? "It stops starting until switched on again." : "It starts on its schedule again.", pick: () => act(api(`/schedules/${encodeURIComponent(x.name)}`, { method: "PATCH", body: JSON.stringify({ enabled: !x.enabled }) }), (x.enabled ? "Switched off " : "Switched on ") + x.name) },
          { label: "Remove " + x.name, icon: "x", red: true, desc: "It will not start again. Its past runs stay.", pick: () => act(api(`/schedules/${encodeURIComponent(x.name)}`, { method: "DELETE" }), "Removed " + x.name) }], "right") }, icon("more")) : null),
      h("div", { class: "app-test" }, x.task),
      x.last_error ? h("div", { class: "app-test" + (x.last_result === "failed" ? " bad" : "") }, x.last_error) : null,
      x.last_session ? h("div", { class: "app-test" }, h("a", { href: "#/session/" + x.last_session }, "Open the last run"), x.last_run ? h("span", { class: "faint" }, " · " + when(x.last_run)) : null) : null));
    const body = [];
    if (scheduleForm && sc.local) body.push(newScheduleForm());
    body.push(rows.length ? h("div", { class: "agents" }, ...rows)
      : h("p", { class: "muted conn-help" }, "A schedule starts a task on a cron expression while Kite's server runs, with at most workspace-write and $1 a run unless you set a budget. Runs missed while the server is stopped are not made up."));
    // nothing scheduled yet: three starting points that fill the form in
    if (!rows.length && !scheduleForm && sc.local) body.push(h("div", { class: "starts" }, ...SCHEDULE_STARTS.map(p =>
      h("button", { type: "button", class: "start", onclick: () => { schedulePreset = p; scheduleForm = true; paint(); } },
        h("span", { class: "start-ico" }, icon("clock")), h("span", { class: "start-t" }, h("b", {}, p.title), h("small", {}, p.when)), h("code", {}, p.cron)))));
    return h("div", { class: "card rise", style: "--i:2" },
      h("div", { class: "card-head" }, h("h3", {}, "Schedules"), h("span", { class: "faint" }, String(sc.schedules.length)), h("span", { class: "spacer" }),
        sc.local ? h("button", { type: "button", class: "btn small", onclick: () => { scheduleForm = !scheduleForm; paint(); } }, scheduleForm ? "Close" : "Add schedule") : null),
      ...body);
  };
  const newScheduleForm = () => {
    const field = (label, input, hint) => h("label", { class: "conn-field" }, h("span", {}, label), input, hint ? h("small", { class: "faint" }, hint) : null);
    const name = h("input", { maxlength: "40", autocomplete: "off", spellcheck: "false", placeholder: "nightly-deps" });
    const cron = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "0 2 * * 1-5" });
    const ws = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "/home/you/project" });
    const task = h("textarea", { rows: "3", placeholder: "Update the dependencies, run the tests and summarize what changed." });
    const perm = h("select", { class: "sel" }, h("option", { value: "read-only" }, "read-only"), h("option", { value: "workspace-write" }, "workspace-write"));
    const budget = h("input", { type: "number", min: "0", step: "0.1", value: "1" });
    if (schedulePreset) { name.value = schedulePreset.name; cron.value = schedulePreset.cron; task.value = schedulePreset.task; ws.value = loadOpts().workspace || ""; schedulePreset = null; }
    const submit = (e) => {
      e.preventDefault();
      const body = { name: name.value.trim(), cron: cron.value.trim(), workspace: ws.value.trim(), task: task.value, permission: perm.value, budget_usd: Number(budget.value) || 0 };
      api("/schedules", { method: "POST", body: JSON.stringify(body) }).then(r => {
        scheduleForm = false; toast("Added schedule " + r.name + (r.next_run ? ", next run " + when(r.next_run) : "")); paint();
      }).catch(ex => toast(ex.message, true));
    };
    return h("form", { class: "conn-form conn-hook", onsubmit: submit },
      h("div", { class: "conn-grid" }, field("Name", name, "Lowercase letters, digits, - and _"), field("When", cron, "Cron: minute hour day month weekday, or @daily, @weekly"),
        field("Project", ws, "Inside the server's workspace roots"), field("Permission", perm, "Nobody watches the run: full is not offered")),
      field("Task", task),
      h("div", { class: "conn-grid" }, field("Budget per run (USD)", budget)),
      h("div", { class: "conn-actions" }, h("button", { type: "submit", class: "btn primary" }, "Add schedule")));
  };
  const form = (p, d) => {
    const field = (label, input, hint) => h("label", { class: "conn-field" }, h("span", {}, label), input, hint ? h("small", { class: "faint" }, hint) : null);
    const name = h("input", { value: p.name, maxlength: "32", autocomplete: "off", spellcheck: "false" });
    const vars = p.vars.map(v => [v.name, h("input", { placeholder: v.default || "", autocomplete: "off", spellcheck: "false" }), v]);
    const user = p.auth === "basic" ? h("input", { autocomplete: "off", spellcheck: "false" }) : null;
    const token = p.auth === "none" ? null : h("input", { type: "password", autocomplete: "new-password" });
    const secrets = p.secrets.map(sx => [sx.name, h("input", { type: "password", autocomplete: "new-password" }), sx]);
    const clientId = h("input", { autocomplete: "off", spellcheck: "false" });
    const clientSecret = h("input", { type: "password", autocomplete: "new-password" });
    let viaBrowser = false;
    const tokenPart = h("div", { class: "conn-grid" },
      user ? field("User name", user) : null,
      token ? field(p.auth === "basic" ? "Password or API token" : "Token or key", token) : null,
      ...secrets.map(([n, input, sx]) => field(n, input, sx.description)));
    const oauthPart = h("div", { class: "conn-grid", hidden: true },
      field("Client ID", clientId, "Of the OAuth app you registered at the service"),
      field("Client secret", clientSecret, p.oauth === "browser" ? "Leave empty when the app has none" : ""));
    const note = h("p", { class: "faint conn-note" });
    const sw = p.oauth ? h("button", { type: "button", class: "btn small", onclick: () => {
      viaBrowser = !viaBrowser;
      tokenPart.hidden = viaBrowser; oauthPart.hidden = !viaBrowser;
      sw.textContent = viaBrowser ? "Use a token instead" : (p.oauth === "browser" ? "Sign in through the browser instead" : "Use client credentials instead");
      note.textContent = viaBrowser && p.oauth === "browser" ? `Register ${location.origin}/oauth/callback as the redirect address of your OAuth app.` : "";
    } }, p.oauth === "browser" ? "Sign in through the browser instead" : "Use client credentials instead") : null;
    const ops = h("div", { class: "conn-ops", hidden: true });
    const showOps = h("button", { type: "button", class: "btn small", onclick: async () => {
      ops.hidden = !ops.hidden;
      if (ops.hidden || ops.childElementCount) return;
      const full = await api("/connections/providers/" + encodeURIComponent(p.name)).catch(ex => { toast(ex.message, true); return null; });
      if (!full) return;
      ops.replaceChildren(...full.operations.map(o => h("div", { class: "conn-op" },
        h("code", {}, o.name), tag(o.kind === "read" ? "reads" : o.kind === "destroy" ? "destroys" : "changes", o.kind === "read" ? "ok" : o.kind === "destroy" ? "bad" : "warn"),
        h("span", { class: "muted" }, o.description))));
    } }, `What it can do (${p.operations})`);
    const go = h("button", { type: "submit", class: "btn primary" }, "Connect");
    const submit = (e) => {
      e.preventDefault();
      const body = { provider: p.name, name: name.value.trim(), vars: Object.fromEntries(vars.map(([n, input]) => [n, input.value.trim()]).filter(([, v]) => v)) };
      if (viaBrowser) Object.assign(body, { client_id: clientId.value.trim(), client_secret: clientSecret.value });
      else Object.assign(body, { user: user ? user.value.trim() : "", token: token ? token.value : "", secrets: Object.fromEntries(secrets.map(([n, input]) => [n, input.value])) });
      go.disabled = true;
      api("/connections", { method: "POST", body: JSON.stringify(body) }).then(r => {
        if (r && r.sign_in) {
          window.open(r.sign_in, "_blank", "noopener");
          note.replaceChildren("Approve in the window that opened. Its address, if it did not open: ", h("a", { href: r.sign_in, target: "_blank", rel: "noopener" }, "sign in"), ". Waiting…");
          const began = Date.now();
          stopWaiting();
          waiting = { timer: setInterval(async () => {
            const now = await api("/connections").catch(() => null);
            if (now && now.connections.some(c => c.name === r.name)) { stopWaiting(); chosen = null; toast("Connected " + r.name); paint(); }
            else if (Date.now() - began > 10 * 60 * 1000) { stopWaiting(); go.disabled = false; note.textContent = "The sign-in was not finished within ten minutes."; }
          }, 2000) };
          return;
        }
        chosen = null;
        toast(`Connected ${r.name}: ${r.tools} tools`);
        return paint();
      }).catch(ex => { go.disabled = false; toast(ex.message, true); });
    };
    return h("form", { class: "card rise conn-form", onsubmit: submit },
      h("div", { class: "card-head" }, h("span", { class: "app-tile" }, logo(p.name, 18)), h("h3", {}, "Connect " + p.title),
        h("span", { class: "spacer" }), p.docs ? h("a", { class: "faint", href: p.docs, target: "_blank", rel: "noopener" }, "API reference") : null),
      p.help ? h("p", { class: "muted conn-help" }, p.help) : null,
      h("div", { class: "conn-grid" },
        field("Name", name, "Part of the tool names; change it for a second account"),
        ...vars.map(([n, input, v]) => field(n, input, v.description))),
      tokenPart, oauthPart, note, ops,
      h("div", { class: "conn-actions" }, go, h("button", { type: "button", class: "btn", onclick: () => { stopWaiting(); chosen = null; paint(); } }, "Cancel"), h("span", { class: "spacer" }), showOps, sw));
  };
  await paint();
}

// ---------- skills ----------
async function renderSkills() {
  const sessions = await api("/sessions").catch(() => []);
  const spaces = recentWorkspaces(Array.isArray(sessions) ? sessions : sessions.sessions || []);
  let ws = localStorage.getItem("kite_skill_ws") || spaces[0] || "";
  if (ws && !spaces.includes(ws)) spaces.unshift(ws);
  const open = new Map();
  const paint = async () => {
    const d = await api("/skills" + (ws ? "?workspace=" + encodeURIComponent(ws) : ""));
    const pick = h("select", { class: "sel", "aria-label": "Project", onchange: (e) => { ws = e.target.value; localStorage.setItem("kite_skill_ws", ws); open.clear(); paint(); } },
      h("option", { value: "" }, "Only my own skills"), ...spaces.map(x => h("option", { value: x, selected: x === ws }, base(x))));
    const name = h("input", { placeholder: "name, e.g. release-notes", "aria-label": "Skill name", autocomplete: "off", spellcheck: "false" });
    const desc = h("input", { placeholder: "When should the agent use it? One sentence.", "aria-label": "Description", autocomplete: "off" });
    const where = h("select", { class: "sel", "aria-label": "Where to save" }, ws ? h("option", { value: "project" }, "In this project") : null, h("option", { value: "user" }, "For all my projects"));
    const create = (e) => {
      e.preventDefault();
      api("/skills", { method: "POST", body: JSON.stringify({ name: name.value.trim(), description: desc.value.trim(), workspace: where.value === "project" ? ws : "" }) })
        .then(r => { toast("Created " + r.path); return paint(); }).catch(ex => toast(ex.message, true));
    };
    const toggle = (sk) => {
      if (open.has(sk.name)) { open.delete(sk.name); return paint(); }
      api(`/skills/${encodeURIComponent(sk.name)}` + (ws ? "?workspace=" + encodeURIComponent(ws) : "")).then(r => { open.set(sk.name, r.body); paint(); }).catch(ex => toast(ex.message, true));
    };
    view().replaceChildren(
      pageHead("Skills", "Instructions the agent reads only when a task calls for them. It sees each skill's name and one line; the rest costs nothing until it is used.", pick),
      h("div", { class: "card rise", style: "--i:1" },
        h("div", { class: "card-head" }, h("h3", {}, "Skills"), h("span", { class: "faint" }, String(d.skills.length))),
        d.skills.length ? h("div", { class: "agents" }, ...d.skills.map((sk, i) => h("div", { class: "agent" + (open.has(sk.name) ? " open" : ""), style: `--i:${i}` },
          h("button", { type: "button", class: "agent-row skill-row", "aria-expanded": String(open.has(sk.name)), onclick: () => toggle(sk) },
            h("span", { class: "app-tile" }, icon("spark")),
            h("span", { class: "t" }, h("b", {}, sk.name), h("span", {}, sk.description || "No description: the agent will not know when to use it.")),
            tag(sk.source === "project" ? "project" : sk.source === "built-in" ? "built-in" : "mine"), icon("chevron")),
          open.has(sk.name) ? h("div", { class: "skill-body" }, h("div", { class: "md" }, ...renderMarkdown(open.get(sk.name) || "*empty*")), h("p", { class: "faint" }, sk.source === "built-in" ? "Ships with Kite. A skill with the same name in the project or in your folder replaces it." : h("code", {}, sk.path))) : null)))
          : emptyScene(scenePlug(), "No skills here yet.")),
      h("div", { class: "card rise", style: "--i:2" },
        h("div", { class: "card-head" }, h("h3", {}, "New skill")),
        d.local ? h("form", { class: "inline-form skill-form", onsubmit: create }, name, desc, where, h("button", { class: "btn primary", type: "submit" }, icon("plus"), "Create"))
          : h("p", { class: "muted" }, "Create skills on the machine Kite runs on: ", h("code", {}, "kite skills new <name>")),
        h("p", { class: "faint", style: "margin-top:10px" }, "A skill is a folder with a SKILL.md file. Project skills live in ", h("code", {}, d.project_dir || ".kite/skills"), ", yours in ", h("code", {}, d.user_dir), ". Edit the file in your editor.")));
  };
  await paint();
}

// ---------- proof: what the agent learned and whether it earned its place ----------
const PROOF_TAG = { admitted: "ok", candidate: "warn", revalidating: "warn", rejected: "bad" };
async function renderProof() {
  const sessions = await api("/sessions").catch(() => []);
  const spaces = recentWorkspaces(Array.isArray(sessions) ? sessions : sessions.sessions || []);
  let ws = localStorage.getItem("kite_proof_ws") || spaces[0] || "";
  if (ws && !spaces.includes(ws)) spaces.unshift(ws);
  const open = new Set();
  const notes = new Map();
  const paint = async () => {
    const d = ws ? await api("/proofs?workspace=" + encodeURIComponent(ws)).catch(ex => ({ error: ex.message, proofs: [] })) : { proofs: [] };
    const pick = h("select", { class: "sel", "aria-label": "Project", onchange: (e) => { ws = e.target.value; localStorage.setItem("kite_proof_ws", ws); open.clear(); paint(); } },
      ...(spaces.length ? spaces.map(x => h("option", { value: x, selected: x === ws }, base(x))) : [h("option", { value: "" }, "No project yet")]));
    const decide = (p, decision, done) => {
      api("/proofs/decide", { method: "POST", body: JSON.stringify({ workspace: ws, name: p.name, decision, note: decision === "retire" ? "" : (notes.get(p.name) || "").trim() }) })
        .then(() => { notes.delete(p.name); toast(done + " " + p.name); return paint(); }).catch(ex => toast(ex.message, true));
    };
    const actions = (p) => {
      const b = [];
      const mine = p.state !== "admitted" && p.state !== "retired" && p.state !== "superseded" && !p.gone;
      if (mine || p.state === "candidate") b.push(h("input", { class: "proof-note", placeholder: "Why? Kept with the verdict (optional)", "aria-label": "Note for " + p.name, maxlength: "500", autocomplete: "off", value: notes.get(p.name) || "", oninput: (e) => notes.set(p.name, e.target.value) }));
      if (mine) b.push(h("button", { type: "button", class: "btn small primary", onclick: () => decide(p, "approve", "Admitted") }, icon("check"), "Admit it myself"));
      if (p.state === "candidate") b.push(h("button", { type: "button", class: "btn small", onclick: () => decide(p, "reject", "Rejected") }, "Reject"));
      if (p.state !== "retired" && p.state !== "superseded") b.push(h("button", { type: "button", class: "btn small", onclick: () => decide(p, "retire", "Retired") }, "Retire for good"));
      return b;
    };
    const used = d.proofs.filter(p => p.used).length;
    view().replaceChildren(...[
      pageHead("Learned", "Lessons a run taught itself, and skills put forward, have to earn their place: each is proven on a task suite, or decided by you, before later runs are given it.", pick),
      d.error ? h("div", { class: "card rise", style: "--i:1" }, h("p", { class: "muted" }, d.error)) : null,
      d.enabled === false ? h("div", { class: "card rise", style: "--i:1" }, h("p", { class: "muted" }, "Proof is off, so every learned lesson is used. Turn it on with ", h("code", {}, "proof: {enabled: true}"), " in the configuration.")) : null,
      h("div", { class: "card rise", style: "--i:2" },
        h("div", { class: "card-head" }, h("h3", {}, "Put forward"), h("span", { class: "faint" }, d.proofs.length ? used + " of " + d.proofs.length + " in use" : "0")),
        d.proofs.length ? h("div", { class: "agents" }, ...d.proofs.map((p, i) => h("div", { class: "agent" + (open.has(p.name) ? " open" : ""), style: `--i:${i}` },
          h("button", { type: "button", class: "agent-row skill-row", "aria-expanded": String(open.has(p.name)), onclick: () => { open.has(p.name) ? open.delete(p.name) : open.add(p.name); paint(); } },
            h("span", { class: "app-tile" }, icon(p.kind === "skill" ? "spark" : "brain")),
            h("span", { class: "t" }, h("b", {}, p.name), h("span", {}, p.gone ? "It no longer exists." : p.what)),
            tag(p.state, PROOF_TAG[p.state] || "plain"), icon("chevron")),
          open.has(p.name) ? h("div", { class: "skill-body" },
            p.gone ? null : h("p", {}, p.what),
            p.changed ? h("p", { class: "muted" }, "Its text changed since it was judged, so it is not used until it is judged again.") : null,
            h("p", { class: "proof-explain" }, (p.explain || "No verdict yet: nobody proved it and nobody decided.\n") + (p.state === "retired" ? "Retired since: no run is given it, and it stays so." : "")),
            h("p", { class: "faint" }, [p.model ? "Proven with " + p.model : "", p.pairs ? p.pairs + " pairs, " + usd(p.cost_usd) : "", p.failures ? p.failures + (p.failures === 1 ? " failed run" : " failed runs") + " in a row with it" : "", "changed " + when(p.updated_at)].filter(Boolean).join(" \u00b7 ")),
            h("div", { class: "conn-actions" }, ...actions(p)),
            p.gone || p.state === "retired" || p.state === "superseded" ? null : h("p", { class: "faint" }, "Prove it on a task suite: ", h("code", {}, "kite proof admit " + p.name + " --suite <suite.yaml>"))) : null)))
          : emptyScene(scenePlug(), ws ? "Nothing was put forward in this project yet." : "Run a task in a project first."))].filter(Boolean));
  };
  await paint();
}

// ---------- keys ----------
async function renderKeys() {
  const ks = await api("/keys");
  const name = h("input", { placeholder: "Key name, e.g. ci or laptop", maxlength: "60" });
  const reveal = h("div", {});
  const createLabel = h("span", { class: "launch-t" }, "Create key");
  const createBtn = h("button", { type: "submit", class: "btn primary" }, createLabel);
  const create = h("form", { class: "inline-form", onsubmit: async (e) => {
    e.preventDefault();
    if (!name.value.trim()) return;
    createBtn.disabled = true;
    createBtn.prepend(braille());
    morph(createLabel, "Creating");
    const done = (ok) => {
      createBtn.querySelector(".braille")?.replaceWith(icon(ok ? "check" : "x"));
      morph(createLabel, ok ? "Created" : "Failed");
      setTimeout(() => { createBtn.querySelector("svg")?.remove(); morph(createLabel, "Create key"); createBtn.disabled = false; }, 1500);
    };
    try {
      const r = await api("/keys", { method: "POST", body: JSON.stringify({ name: name.value.trim() }) });
      done(true);
      const code = h("code", {}, r.token);
      reveal.replaceChildren(h("div", { class: "token-box" },
        h("div", {}, h("b", {}, "Copy this key now. "), h("span", { class: "muted" }, "Only its hash is stored; it will not be shown again.")),
        h("div", { class: "token-row" }, code, h("button", { type: "button", class: "btn small primary", onclick: () => navigator.clipboard.writeText(r.token).then(() => toast("Key copied")) }, icon("copy"), "Copy"))));
      name.value = "";
      paintList(await api("/keys"));
    } catch (ex) { done(false); toast(ex.message, true); }
  } }, name, createBtn);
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
    pageHead("Access keys", ["For the HTTP API, the SDK and this dashboard. Only hashes are stored. Terminal: ", h("code", {}, "kite keys create <name>")]),
    h("div", { class: "card rise", style: "--i:1" }, create, reveal),
    h("div", { class: "card rise", style: "--i:2" }, list));
}

// ---------- people: the accounts of this Kite and the links that make them ----------
async function renderPeople() {
  let d;
  try { d = await api("/users"); } catch (ex) {
    if (ex.message === "unauthorized") throw ex;
    return view().replaceChildren(pageHead("People", "Who can sign in to this Kite."),
      h("div", { class: "card rise" }, h("p", { class: "muted" }, "Only an admin of this Kite sees and manages its accounts.")));
  }
  const reveal = h("div", {});
  const list = h("div", {});
  const open = h("div", {});
  // how long from now, for a time that is still to come
  const until = (t) => {
    const min = Math.round((new Date(t) - Date.now()) / 60000);
    if (min < 1) return "in a moment";
    if (min < 90) return "in " + min + " min";
    if (min < 36 * 60) return "in " + Math.round(min / 60) + " hours";
    return "in " + Math.round(min / 1440) + " days";
  };
  const reload = async () => { d = await api("/users"); paint(); };
  const fail = (ex) => toast(ex.message, true);
  // a link is shown once, whole, with what to do with it
  const showLink = (r, what) => {
    const url = location.origin + r.path;
    const copy = (text, said) => navigator.clipboard.writeText(text).then(() => toast(said)).catch(() => toast("Select the link and copy it", true));
    reveal.replaceChildren(h("div", { class: "token-box link-box" },
      h("div", {}, h("b", {}, what + " "), h("span", { class: "muted" }, "It works once and until " + new Date(r.expires_at).toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }) + ". It is not shown again.")),
      h("div", { class: "token-row" }, h("code", {}, url), h("button", { type: "button", class: "btn small primary", onclick: () => copy(url, "Link copied") }, icon("copy"), "Copy link")),
      h("div", { class: "link-alt muted" }, "In the Kite app, where a link cannot be opened: ", h("button", { type: "button", class: "login-link", onclick: () => copy(r.token, "Code copied") }, "copy the code"), " and paste it under “I have an invitation”.")));
    reveal.scrollIntoView({ block: "nearest", behavior: reduced ? "auto" : "smooth" });
  };
  const email = h("input", { type: "email", placeholder: "Email (leave empty for a link anyone can use once)", autocomplete: "off", spellcheck: "false" });
  const role = h("select", { class: "sel", "aria-label": "Role" }, ...[["operator", "Operator: runs tasks"], ["viewer", "Viewer: reads"], ["admin", "Admin: everything"]].map(([v, l]) => h("option", { value: v }, l)));
  const days = h("select", { class: "sel", "aria-label": "How long the invitation lasts" }, ...[[24, "1 day"], [72, "3 days"], [168, "7 days"], [720, "30 days"]].map(([v, l]) => h("option", { value: v, selected: v === 72 }, l)));
  const tenant = d.tenants.length ? h("select", { class: "sel", "aria-label": "Tenant" }, h("option", { value: "" }, "This installation"), ...d.tenants.map(t => h("option", { value: t }, "Tenant " + t))) : null;
  const inviteBtn = h("button", { type: "submit", class: "btn primary" }, icon("link"), "Make invitation");
  const invite = h("form", { class: "inline-form people-form", onsubmit: async (e) => {
    e.preventDefault();
    inviteBtn.disabled = true;
    try {
      const r = await api("/users/invite", { method: "POST", body: JSON.stringify({ email: email.value.trim(), role: role.value, hours: Number(days.value), tenant: tenant ? tenant.value : "" }) });
      showLink(r, r.email ? "Send this link to " + r.email + "." : "Send this link to the person you invite.");
      email.value = "";
      await reload();
    } catch (ex) { fail(ex); } finally { inviteBtn.disabled = false; }
  } }, email, role, days, tenant, inviteBtn);
  const paint = () => {
    list.replaceChildren(tableOf(["Account", "Role", "Signed in on", "Last active", ""], d.users.map(u => {
      const pick = h("select", { class: "sel small", "aria-label": "Role of " + u.email, disabled: u.you, title: u.you ? "Another admin changes your role" : null, onchange: (e) => {
        api(`/users/${encodeURIComponent(u.id)}/role`, { method: "POST", body: JSON.stringify({ role: e.target.value }) })
          .then(() => toast(u.email + " is now " + e.target.value)).catch(fail).finally(reload);
      } }, ...["admin", "operator", "viewer"].map(r => h("option", { value: r, selected: r === u.role }, r)));
      const more = h("button", { class: "btn small", "aria-label": "Actions for " + u.email, onclick: (e) => menu(e.currentTarget, [
        { label: "Make a password reset link", icon: "key", desc: "For when they forgot it. Using it signs their devices out.",
          pick: () => api(`/users/${encodeURIComponent(u.id)}/reset`, { method: "POST" }).then(r => { showLink(r, "Send this reset link to " + u.email + "."); return reload(); }).catch(fail) },
        ...(u.you ? [] : [{ label: "Remove " + u.email, icon: "x", red: true, desc: "They are signed out everywhere and cannot sign in again.",
          pick: () => api(`/users/${encodeURIComponent(u.id)}`, { method: "DELETE" }).then(() => { toast("Removed " + u.email); return reload(); }).catch(fail) }]),
      ], "right") }, "Manage");
      return h("tr", {}, h("td", {}, h("b", {}, u.email), u.you ? h("span", { class: "tag you-tag" }, "you") : null, u.tenant ? h("span", { class: "tag" }, u.tenant) : null),
        h("td", {}, pick), h("td", { class: "muted" }, u.signins ? u.signins + (u.signins === 1 ? " device" : " devices") : "nowhere"),
        h("td", { class: "muted" }, u.last_used ? rel(u.last_used) : "never"), h("td", { class: "num" }, more));
    })));
    open.replaceChildren(...(d.invites.length ? [h("h3", { class: "people-h" }, "Links not used yet"),
      tableOf(["For", "Kind", "Made by", "Runs out", ""], d.invites.map(v => h("tr", {},
        h("td", {}, v.email ? h("b", {}, v.email) : h("span", { class: "muted" }, "anyone with the link")),
        h("td", {}, v.kind === "reset" ? tag("password reset", "warn") : tag("invitation · " + (v.role || "admin"), "")),
        h("td", { class: "muted" }, v.created_by || ""), h("td", { class: "muted" }, until(v.expires_at)),
        h("td", { class: "num" }, h("button", { class: "btn small danger", onclick: () => api(`/users/invites/${encodeURIComponent(v.id)}`, { method: "DELETE" }).then(() => { toast("Withdrawn"); return reload(); }).catch(fail) }, "Withdraw")))))] : []));
  };
  paint();
  view().replaceChildren(
    pageHead("People", "Who can sign in to this Kite. Nobody registers on their own: you make an invitation, they open it and choose a password."),
    h("div", { class: "card rise", style: "--i:1" }, h("div", { class: "people-lead" }, icon("users"), h("div", {}, h("b", {}, "Invite someone"), h("div", { class: "muted" }, "Kite sends no email. You get a link and pass it on yourself."))), invite, reveal),
    h("div", { class: "card rise", style: "--i:2" }, list, open));
}

// ---------- secrets ----------
async function renderSecrets() {
  const add = new URLSearchParams((location.hash.split("?")[1] || "")).get("add") || "";
  const body = h("div", {});
  view().replaceChildren(
    pageHead("Secrets", "Tokens and passwords for apps and API calls. They are encrypted on this machine and never leave it: no page or API shows a value again, and the model only ever writes a placeholder."),
    body);
  const paint = async () => {
    const d = await api("/secrets");
    const name = h("input", { placeholder: "Name, e.g. github_token", maxlength: "64", value: add, autocomplete: "off", spellcheck: "false" });
    const value = h("input", { type: "password", placeholder: "Value", autocomplete: "new-password" });
    const save = async (n, v) => {
      await api("/secrets/" + encodeURIComponent(n), { method: "PUT", body: JSON.stringify({ value: v }) });
      toast("Saved " + n);
      if (add) history.replaceState(null, "", "#/secrets");
      paint();
    };
    const form = h("form", { class: "inline-form secret-form", onsubmit: (e) => { e.preventDefault(); if (name.value.trim() && value.value) save(name.value.trim(), value.value).catch(ex => toast(ex.message, true)); } },
      name, value, h("button", { type: "submit", class: "btn primary" }, "Save"));
    const state = h("div", { class: "secret-state" },
      tag(d.protected ? "passphrase on" : "key file", d.protected ? "ok" : ""),
      h("span", { class: "muted" }, d.protected ? "The vault key is wrapped with your passphrase." : ["The vault key is a file only your user can read. Add a passphrase with ", h("code", {}, "kite secrets lock"), "."]));
    const cards = [h("div", { class: "card rise", style: "--i:1" }, state)];
    if (d.locked) {
      const pass = h("input", { type: "password", placeholder: "Passphrase", autocomplete: "current-password" });
      cards.push(h("div", { class: "card rise", style: "--i:2" },
        h("div", { class: "card-head" }, h("h3", {}, "Locked")),
        d.local ? h("form", { class: "inline-form", onsubmit: (e) => { e.preventDefault(); api("/secrets/unlock", { method: "POST", body: JSON.stringify({ passphrase: pass.value }) }).then(() => { toast("Unlocked until Kite stops"); paint(); }).catch(ex => toast(ex.message, true)); } },
          pass, h("button", { type: "submit", class: "btn primary" }, "Unlock"))
        : h("p", { class: "muted" }, "Open this page on the machine Kite runs on to unlock the vault.")));
      body.replaceChildren(...cards);
      return;
    }
    if (d.local) cards.push(h("div", { class: "card rise", style: "--i:2" }, form,
      h("p", { class: "faint secret-hint" }, "In a task, write ", h("code", {}, "{{secret:name}}"), " where the value belongs, for example in a header of an HTTP request. Kite asks you before the first use for each host.")));
    else cards.push(h("div", { class: "card rise", style: "--i:2" }, h("p", { class: "muted" }, "Read-only here. Secrets can only be added or removed on the machine Kite runs on.")));
    if (d.wanted.length) cards.push(h("div", { class: "card rise", style: "--i:3" },
      h("div", { class: "card-head" }, h("h3", {}, "Apps are waiting for"), h("span", { class: "faint" }, String(d.wanted.length))),
      h("div", { class: "want-list" }, ...d.wanted.map(w => h("button", { type: "button", class: "want", disabled: !d.local, onclick: () => { name.value = w.name; value.focus(); } },
        icon("key"), h("code", {}, w.name), h("span", { class: "muted" }, "for " + w.by.join(", ")))))));
    const rows = d.secrets.map(x => h("tr", {},
      h("td", {}, h("code", {}, x.name), x.kind === "provider" ? h("span", { class: "faint" }, " model key") : null),
      h("td", { class: "muted" }, x.used_by.length ? x.used_by.join(", ") : x.kind === "provider" ? "the model router" : "—"),
      h("td", { class: "num muted" }, x.uses ? x.uses + "×" : "—"),
      h("td", { class: "muted" }, x.last_used ? [rel(x.last_used.at), " · ", x.last_used.target] : "never by a task"),
      h("td", { class: "num" }, d.local ? h("button", { class: "btn small", onclick: (e) => menu(e.currentTarget, [
        { label: "Replace value", icon: "pencil", desc: "Type the new value in the form above", pick: () => { name.value = x.name; value.focus(); } },
        { label: "Delete " + x.name, icon: "x", red: true, desc: "Apps and tasks that use it stop working", pick: () => api("/secrets/" + encodeURIComponent(x.name), { method: "DELETE" }).then(() => { toast("Deleted " + x.name); paint(); }).catch(ex => toast(ex.message, true)) }], "right") }, icon("more")) : null)));
    cards.push(h("div", { class: "card rise", style: "--i:4" },
      d.secrets.length ? tableOf(["Name", "Used by", "Uses", "Last used", ""], rows, [2, 4]) : emptyScene(scenePlug(), "Nothing stored yet.")));
    body.replaceChildren(...cards);
    if (add && d.local) value.focus();
  };
  await paint();
}

// ---------- settings: model providers, keys and agent defaults ----------
// Where to get a key, for the providers Kite ships with.
const KEY_PAGES = {
  openrouter: ["https://openrouter.ai/keys", "One key for many models. A good first choice."],
  deepseek: ["https://platform.deepseek.com/api_keys", "Cheap and strong at code."],
  glm: ["https://z.ai/manage-apikey/apikey-list", "Z.ai GLM models."],
  kimi: ["https://platform.moonshot.ai/console/api-keys", "Moonshot Kimi, long context."],
  qwen: ["https://modelstudio.console.alibabacloud.com/", "Alibaba Qwen, international region."],
};
async function renderSettings() {
  const body = h("div", {});
  view().replaceChildren(
    pageHead("General", "Which models Kite may use, the keys for them, and how the agent works by default."),
    body);
  const field = (label, input, hint) => h("label", { class: "conn-field" }, h("span", {}, label), input, hint ? h("small", { class: "faint" }, hint) : null);
  let adding = false;
  let last = null; // what the last pasted key set up
  const open = new Set(); // providers whose model list is shown
  const fmtCtx = (n) => n >= 1e6 ? (n / 1e6).toFixed(n % 1e6 ? 1 : 0) + "M" : Math.round(n / 1000) + "K";
  const fmtUsd = (v) => "$" + (v < 1 ? +v.toFixed(3) : +v.toFixed(2));
  // one model of a scan: what it is for, its window, its prices, and a switch
  const modelRow = (prov, m, d, onChange) => {
    let on = !!m.alias;
    const sw = h("button", { type: "button", class: "switch" + (on ? " on" : ""), role: "switch", "aria-checked": String(on), "aria-label": "Use " + m.id, disabled: !d.local, onclick: () => {
      api(`/setup/providers/${encodeURIComponent(prov)}/models`, { method: "POST", body: JSON.stringify({ id: m.id, use: !on }) })
        .then(r => { on = !on; m.alias = r.alias || ""; sw.classList.toggle("on", on); sw.setAttribute("aria-checked", String(on)); toast((on ? "Kite can use " : "Kite no longer uses ") + m.id); state.models = null; onChange && onChange(); })
        .catch(ex => toast(ex.message, true));
    } });
    return h("div", { class: "mcat-row" },
      h("div", { class: "mcat-main" },
        h("div", { class: "mcat-title" }, h("b", {}, m.name || m.id), m.name ? h("code", { class: "faint" }, m.id) : null),
        h("div", { class: "mcat-desc muted" }, m.description),
        h("div", { class: "mcat-meta" },
          h("span", { "data-tip": m.context_known ? "From the provider" : "Kite's estimate" }, fmtCtx(m.context_window) + " context" + (m.context_known ? "" : " ≈")),
          h("span", {}, m.price_known ? (m.input_usd || m.output_usd ? fmtUsd(m.input_usd) + " in / " + fmtUsd(m.output_usd) + " out per 1M" : "free") : "price not listed"),
          m.tools === false ? h("span", { class: "bad-text" }, "no tool calls") : null,
          ...m.tags.map(t => h("span", { class: "mcat-tag" }, t)))),
      sw);
  };
  const catalogView = (prov, cat, d) => {
    const q = h("input", { class: "mcat-q", placeholder: "Filter " + cat.models.length + " models: name, coding, vision, long context…", autocomplete: "off", spellcheck: "false" });
    const list = h("div", { class: "mcat-list" });
    let all = false;
    const draw = () => {
      const words = q.value.toLowerCase().split(/\s+/).filter(Boolean);
      const hit = cat.models.filter(m => words.every(w => (m.id + " " + (m.name || "") + " " + m.tags.join(" ") + " " + m.description).toLowerCase().includes(w)));
      hit.sort((a, b) => (b.alias ? 1 : 0) - (a.alias ? 1 : 0)); // the ones in use first
      const shown = all || words.length ? hit : hit.slice(0, 40);
      list.replaceChildren(...shown.map(m => modelRow(prov, m, d)),
        ...(shown.length < hit.length ? [h("button", { type: "button", class: "btn small mcat-more", onclick: () => { all = true; draw(); } }, "Show all " + hit.length)] : []),
        ...(hit.length ? [] : [h("p", { class: "muted" }, "No model matches.")]));
    };
    q.addEventListener("input", draw);
    draw();
    return h("div", { class: "mcat" },
      h("div", { class: "mcat-head" }, q,
        h("span", { class: "faint" }, "scanned " + rel(cat.scanned_at) + (cat.skipped ? " · " + cat.skipped + " non-chat models left out" : ""))),
      list);
  };
  // an account that signed in with a password can change it here
  let account = null;
  if (state.key.startsWith("kses_")) {
    account = await fetch("/auth/password", { headers: { "Authorization": "Bearer " + state.key } }).then(r => r.json()).then(j => j.email ? j : null).catch(() => null);
  }
  const accountCard = (acc) => {
    const cur = h("input", { type: "password", autocomplete: "current-password", required: true });
    const nw = h("input", { type: "password", autocomplete: "new-password", required: true, minlength: 10 });
    const again = h("input", { type: "password", autocomplete: "new-password", required: true, minlength: 10 });
    const err = h("div", { class: "error-text", role: "alert" });
    const btn = h("button", { type: "submit", class: "btn primary" }, "Change password");
    const form = h("form", { class: "acct-form", hidden: true, onsubmit: async (e) => {
      e.preventDefault();
      err.textContent = "";
      if (nw.value !== again.value) { err.textContent = "The two new passwords differ."; again.select(); return; }
      btn.disabled = true;
      try {
        const res = await fetch("/auth/password/change", { method: "POST", headers: { "Content-Type": "application/json", "Authorization": "Bearer " + state.key },
          body: JSON.stringify({ current: cur.value, new: nw.value }) });
        const j = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(j.error || "The password was not changed");
        cur.value = nw.value = again.value = ""; form.hidden = true; open.hidden = false;
        toast("Password changed. Other devices are signed out.");
        drawDevices();
      } catch (ex) { err.textContent = ex.message; } finally { btn.disabled = false; }
    } },
      field("Current password", cur), field("New password", nw, "At least 10 characters."), field("New password again", again), err,
      h("div", { class: "acct-actions" }, btn, h("button", { type: "button", class: "btn ghost", onclick: () => { form.hidden = true; open.hidden = false; } }, "Cancel")));
    const open = h("button", { type: "button", class: "btn", onclick: () => { form.hidden = false; open.hidden = true; cur.focus(); } }, icon("shield"), "Change password");
    // where the account is signed in, and a way to end each of those
    const devices = h("div", { class: "dev-list" });
    const auth = { "Authorization": "Bearer " + state.key };
    const drawDevices = async () => {
      const j = await fetch("/auth/signins", { headers: auth }).then(r => r.ok ? r.json() : null).catch(() => null);
      if (!j || !j.signins.length) return devices.replaceChildren();
      devices.replaceChildren(h("div", { class: "dev-h" }, "Signed in on"), ...j.signins.map(si => h("div", { class: "dev-row" + (si.current ? " here" : "") },
        icon(/Android|iOS/.test(si.device || "") ? "phone" : "monitor"),
        h("div", { class: "dev-what" }, h("b", {}, si.device || "A device"),
          h("div", { class: "muted" }, [si.created_at && !si.created_at.startsWith("0001") ? "since " + rel(si.created_at) : "", si.ip || ""].filter(Boolean).join(" \u00b7 "))),
        si.current ? h("span", { class: "tag ok" }, "this device") : h("button", { type: "button", class: "btn small", onclick: (e) => {
          e.currentTarget.disabled = true;
          fetch("/auth/signins/" + encodeURIComponent(si.id), { method: "DELETE", headers: auth }).then(r => { if (!r.ok) throw new Error("It could not be signed out"); toast("Signed out " + (si.device || "the device")); })
            .catch(ex => toast(ex.message, true)).finally(drawDevices);
        } }, "Sign out"))));
    };
    drawDevices();
    return h("div", { class: "card rise acct" },
      h("div", { class: "acct-head" },
        h("div", {}, h("b", {}, acc.email), h("div", { class: "muted" }, "Signed in with a password · " + acc.role)), open),
      form, devices);
  };
  // the machines of all sessions, on a server that gives each one its own
  let machines = await api("/machines").catch(() => null);
  const machinesCard = (ms) => {
    const up = ms.machines.filter(m => m.state === "running");
    const total = up.reduce((n, m) => n + (m.memory_used_bytes || 0), 0);
    return h("div", { class: "card rise" },
      h("div", { class: "acct-head" },
        h("div", {}, h("b", {}, "Machines"), h("div", { class: "muted" }, up.length + " running" + (total ? ", " + machineMem(total) + " memory in use" : "") + " \u00b7 " + (ms.machines.length - up.length) + " asleep"))),
      h("div", { class: "mach-list" }, ...ms.machines.map(m => {
        const btn = h("button", { type: "button", class: "btn small", onclick: () => {
          btn.disabled = true;
          api("/sessions/" + m.session_id + "/machine", { method: "POST", body: JSON.stringify({ action: m.state === "running" ? "sleep" : "wake" }) })
            .catch(ex => toast(ex.message, true))
            .finally(async () => { machines = await api("/machines").catch(() => null); paint(); });
        } }, m.state === "running" ? "Sleep" : "Wake");
        return h("div", { class: "mach-row machine-row " + m.state },
          h("span", { class: "machine-dot" }),
          h("a", { href: "#/session/" + m.session_id, class: "mach-title" }, m.title || m.session_id),
          h("span", { class: "muted" }, m.state === "running" ? (m.memory_used_bytes ? machineMem(m.memory_used_bytes) : "running") : "asleep"),
          btn);
      })));
  };
  const paint = async () => {
    const d = await api("/setup");
    const cards = [];
    if (d.locked) cards.push(h("div", { class: "card rise" }, h("p", { class: "muted" }, "The vault is locked, so keys cannot be saved. Unlock it on the Secrets page.")));
    if (account) cards.push(accountCard(account));
    if (machines && machines.own && machines.machines.length) cards.push(machinesCard(machines));

    // one field for any key: Kite finds the provider and the models
    if (d.local) {
      const key = h("input", { type: "password", placeholder: "Paste any API key: OpenRouter, OpenAI, Anthropic, Gemini, DeepSeek, Groq, xAI, Mistral, Kimi, GLM, Qwen, OpenCode…", autocomplete: "new-password", spellcheck: "false" });
      const label = h("span", { class: "launch-t" }, "Connect");
      const btn = h("button", { type: "submit", class: "btn primary" }, label);
      const out = h("div", { class: "auto-out" });
      const steps = ["Recognizing the key", "Scanning its models", "Setting up the agent"];
      const go = async (e) => {
        e.preventDefault();
        if (!key.value.trim()) return key.focus();
        btn.disabled = true; key.disabled = true;
        btn.prepend(braille());
        let i = 0; morph(label, steps[0]);
        const tick = setInterval(() => { if (++i < steps.length) morph(label, steps[i]); }, 1400);
        const done = async (r) => {
          last = r;
          key.value = "";
          open.add(last.provider);
          state.models = null;
          toast(last.label + " connected");
          await paint();
        };
        const v = key.value.trim();
        try {
          // an address pasted here: ask for its key next to it
          if (/^https?:\/\//i.test(v)) { key.value = ""; out.replaceChildren(customProviderForm("", done, v)); return; }
          await done(await api("/setup/auto", { method: "POST", body: JSON.stringify({ key: v }) }));
        } catch (ex) {
          // a provider Kite does not know: its address finds the models
          out.replaceChildren(h("p", { class: "error-text" }, ex.message), customProviderForm(v, done));
        } finally {
          clearInterval(tick);
          btn.querySelector(".braille")?.remove(); morph(label, "Connect");
          btn.disabled = false; key.disabled = false;
        }
      };
      if (last) out.replaceChildren(h("div", { class: "auto-done" },
        h("b", {}, last.label + " connected. "),
        h("span", {}, last.chat_models + " chat models found" + (last.found > last.chat_models ? " (of " + last.found + ")" : "") + ". The agent now uses:"),
        h("div", { class: "auto-tiers" }, ...["strong", "standard", "fast", "long"].filter(t => last.tiers[t]).map(t => {
          const m = last.catalog.models.find(x => x.alias === last.tiers[t]);
          return h("span", { class: "auto-tier" }, h("small", { class: "faint" }, { strong: "hard tasks", standard: "everyday", fast: "quick steps", long: "long context" }[t]), h("b", {}, m ? (m.name || m.id) : last.tiers[t]));
        }))));
      cards.push(h("div", { class: "card rise" + (d.needs_setup ? " setup-first" : ""), style: "--i:0" },
        h("div", { class: "card-head" }, icon("key"), h("h3", {}, d.needs_setup ? "Paste an API key to start" : "Add another key")),
        h("p", { class: "muted conn-help" }, "Kite recognizes the provider, scans every model the key can use, describes each one and sets the best of them up for the agent. The key is encrypted on this computer and never shown again; it is only sent to the provider it belongs to."),
        h("form", { class: "inline-form", onsubmit: go }, key, btn),
        out));
    }

    // providers
    const rows = d.providers.map((p, i) => {
      p.source = p.source || "";
      const status = h("span", { class: "conn-last" }, p.local ? tag(p.ready ? "local" : "off", p.ready ? "ok" : "") : p.ready ? tag("ready", "ok", true) : tag("no key", "warn"));
      // a local server: whether it answers right now
      if (p.local && d.local) scanLocal().then(l => { const s = (l.servers || []).find(x => x.provider === p.name); if (s) status.replaceChildren(s.running ? tag("running", "ok", true) : tag("not running", "off")); });
      const result = h("div", { class: "app-test", hidden: true });
      const show = (ok, msg) => { result.hidden = false; result.className = "app-test " + (ok ? "ok" : "bad"); result.replaceChildren(...[ok ? h("b", {}, "Works") : null, msg ? h("span", {}, msg) : null].filter(Boolean)); };
      const test = () => api(`/setup/providers/${encodeURIComponent(p.name)}/test`, { method: "POST" }).then(r => show(r.ok, r.error)).catch(ex => show(false, ex.message));
      const page = KEY_PAGES[p.name];
      const holder = h("div", {});
      const scan = () => {
        holder.replaceChildren(h("p", { class: "muted mcat-wait" }, braille(), " Scanning " + p.name + "…"));
        return api(`/setup/providers/${encodeURIComponent(p.name)}/scan`, { method: "POST" })
          .then(cat => { open.add(p.name); holder.replaceChildren(catalogView(p.name, cat, d)); })
          .catch(ex => holder.replaceChildren(h("p", { class: "error-text mcat-wait" }, ex.message)));
      };
      const showModels = () => api(`/setup/providers/${encodeURIComponent(p.name)}/models`)
        .then(cat => holder.replaceChildren(catalogView(p.name, cat, d)))
        .catch(() => d.local && p.ready ? scan() : holder.replaceChildren());
      if (open.has(p.name)) showModels();
      const actions = [];
      if (p.ready) actions.push({ label: "Scan models", icon: "search", desc: "List every model " + p.name + " offers, with what it is for", pick: scan });
      if (p.ready && !p.local) actions.push({ label: "Test the key", icon: "check", desc: "Asks " + p.name + " for its model list", pick: test });
      if (page) actions.push({ label: "Get a key", icon: "open", desc: page[0].replace(/^https:\/\//, ""), pick: () => window.open(page[0], "_blank", "noopener") });
      if (p.ready && p.source === "vault") actions.push({ label: "Remove the key", icon: "x", red: true, desc: "Kite stops using " + p.name, pick: () => api(`/setup/providers/${encodeURIComponent(p.name)}/key`, { method: "DELETE" }).then(() => { toast("Removed the " + p.name + " key"); paint(); }).catch(ex => toast(ex.message, true)) });
      if (!KEY_PAGES[p.name] && p.name !== "ollama" && p.name !== "vllm") actions.push({ label: "Remove " + p.name, icon: "x", red: true, desc: "Its models and key go too", pick: () => api(`/setup/providers/${encodeURIComponent(p.name)}`, { method: "DELETE" }).then(() => { open.delete(p.name); toast("Removed " + p.name); state.models = null; paint(); }).catch(ex => toast(ex.message, true)) });
      const toggle = p.ready ? h("button", { type: "button", class: "btn small", onclick: () => {
        if (open.has(p.name)) { open.delete(p.name); holder.replaceChildren(); toggle.textContent = "Models"; }
        else { open.add(p.name); toggle.textContent = "Hide"; showModels(); }
      } }, open.has(p.name) ? "Hide" : "Models") : null;
      return h("div", { class: "agent", style: `--i:${i}` },
        h("div", { class: "agent-row", style: "cursor:default" },
          h("span", { class: "app-tile" }, PROVIDER_LOGO[p.name] ? logo(PROVIDER_LOGO[p.name], 18) : icon("cpu")),
          h("span", { class: "t" }, h("b", {}, p.name), h("span", {}, p.ready ? (p.models.length + (p.models.length === 1 ? " model set up" : " models set up") + (p.source.startsWith("env:") ? " · key from " + p.source.slice(4) : "")) : page ? page[1] : p.base_url)),
          status, toggle,
          d.local && actions.length ? h("button", { class: "icon-btn", "aria-label": "Actions for " + p.name, onclick: (e) => menu(e.currentTarget, actions, "right") }, icon("more")) : null),
        result, holder);
    });
    const ready = d.providers.filter(p => p.ready), other = d.providers.filter(p => !p.ready);
    const readyRows = rows.filter((_, i) => d.providers[i].ready), otherRows = rows.filter((_, i) => !d.providers[i].ready);
    // model servers found running on this computer and not set up yet
    const localSlot = h("div", { class: "slot" });
    if (d.local) scanLocal().then(l => localSlot.replaceChildren(...(l.servers || []).filter(s => s.running && !s.set_up && s.models.length).map(s => {
      const b = h("button", { type: "button", class: "btn small primary", onclick: async () => { if (await useLocalServer(s, b)) renderSettings(); } }, "Use");
      return h("div", { class: "onb-srv found" }, h("span", { class: "app-tile" }, serverLogo(s.name, 18)),
        h("span", { class: "ell" }, h("b", {}, s.label + " is running on this computer"), h("small", {}, modelsLine(s))), tag("found", "blue"), b);
    })));
    cards.push(h("div", { class: "card rise", style: "--i:1" },
      h("div", { class: "card-head" }, h("h3", {}, "Your models"), h("span", { class: "faint" }, ready.length + " providers"), h("span", { class: "spacer" }),
        d.local ? h("button", { type: "button", class: "btn small", onclick: () => { adding = !adding; paint(); } }, adding ? "Close" : "Model on another server") : null),
      adding && d.local ? newProviderForm() : null,
      h("div", { class: "agents" }, ...readyRows),
      localSlot,
      other.length ? h("details", { class: "mcat-other" }, h("summary", { class: "muted" }, other.length + " more providers without a key"), h("div", { class: "agents" }, ...otherRows)) : null,
      d.local ? null : h("p", { class: "muted conn-help" }, "Read-only here. Keys and settings can only be changed on the computer Kite runs on.")));

    // agent defaults
    const st = d.settings;
    const patch = (body, msg) => api("/setup/settings", { method: "PATCH", body: JSON.stringify(body) }).then(() => toast(msg || "Saved")).catch(ex => { toast(ex.message, true); paint(); });
    const modeSel = h("select", { class: "sel", disabled: !d.local, onchange: (e) => patch({ default_mode: e.target.value }, "Default agent: " + e.target.value) },
      ...d.modes.map(m => h("option", { value: m, selected: m === st.default_mode }, m + (MODES[m] ? " · " + MODES[m] : ""))));
    const permSel = h("select", { class: "sel", disabled: !d.local, onchange: (e) => patch({ permission: e.target.value }, "Default permission: " + e.target.value) },
      ...d.permissions.map(p => h("option", { value: p, selected: p === st.permission }, (PERMS[p] ? PERMS[p].label : p))));
    const num = (key, val, step, min, max) => h("input", { type: "number", value: String(val), step, min, max, disabled: !d.local,
      onchange: (e) => patch({ [key]: Number(e.target.value) }) });
    const sw = (key, on, label) => {
      const b = h("button", { type: "button", class: "switch" + (on ? " on" : ""), role: "switch", "aria-checked": String(on), "aria-label": label, disabled: !d.local, onclick: () => {
        on = !on; b.classList.toggle("on", on); b.setAttribute("aria-checked", String(on)); patch({ [key]: on }, label + (on ? ": on" : ": off"));
      } });
      return b;
    };
    cards.push(h("div", { class: "card rise", style: "--i:2" },
      h("div", { class: "card-head" }, h("h3", {}, "Agent")),
      h("div", { class: "conn-grid" },
        field("Default agent", modeSel, "Which models a new task uses. auto picks per task."),
        field("Default permission", permSel, PERMS[st.permission] ? PERMS[st.permission].desc : ""),
        field("Budget per task (USD)", num("budget_per_task_usd", st.budget_per_task_usd, "0.1", "0"), "0 means no limit"),
        field("Budget per day (USD)", num("budget_daily_usd", st.budget_daily_usd, "0.5", "0"), "0 means no limit"),
        field("Most steps per task", num("max_steps", st.max_steps, "1", "1", "1000"), "A task stops after this many model turns")),
      h("div", { class: "setup-switches" },
        h("label", { class: "setup-sw" }, sw("auto_verify", st.auto_verify, "Check the result"), h("span", {}, h("b", {}, "Check the result"), h("small", { class: "faint" }, "Run the project's tests and checks after each task"))),
        h("label", { class: "setup-sw" }, sw("network", st.network, "Internet for tools"), h("span", {}, h("b", {}, "Internet for tools"), h("small", { class: "faint" }, "Let tasks fetch pages and run network commands")))),
      h("p", { class: "faint conn-help" }, "Projects can be opened from: ", st.workspace_roots.join(", ") || "your home folder")));
    body.replaceChildren(...cards);
  };
  const newProviderForm = () => {
    const addr = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "192.168.1.20:11434  or  https://api.example.com/v1" });
    const key = h("input", { type: "password", autocomplete: "new-password", placeholder: "Leave empty when the server needs none" });
    const name = h("input", { maxlength: "32", autocomplete: "off", spellcheck: "false", placeholder: "gpu-box" });
    const model = h("input", { autocomplete: "off", spellcheck: "false", placeholder: "Find models, or type the model ID", list: "kite-found-models" });
    const found = h("datalist", { id: "kite-found-models" });
    const inP = h("input", { type: "number", min: "0", step: "0.01", value: "0" });
    const outP = h("input", { type: "number", min: "0", step: "0.01", value: "0" });
    const first = h("input", { type: "checkbox", checked: true });
    const note = h("div", { class: "app-test", hidden: true, style: "padding-left:0" });
    const say = (ok, text) => { note.hidden = false; note.className = "app-test " + (ok ? "ok" : "bad"); note.style.paddingLeft = "0"; note.replaceChildren(...[ok ? h("b", {}, "Found ") : null, h("span", {}, text)].filter(Boolean)); };
    const guessName = (base) => {
      try { const u = new URL(base); return (u.hostname.replace(/^api\./, "").split(".")[0].replace(/[^a-z0-9-]/gi, "-").toLowerCase() || "server").slice(0, 32); } catch { return ""; }
    };
    const find = async () => {
      if (!addr.value.trim()) return addr.focus();
      findBtn.disabled = true;
      try {
        const r = await api("/setup/discover", { method: "POST", body: JSON.stringify({ base_url: addr.value, key: key.value }) });
        addr.value = r.base_url;
        if (!name.value.trim()) name.value = guessName(r.base_url);
        if (!r.ok) return say(false, r.error);
        found.replaceChildren(...r.models.map(m => h("option", { value: m })));
        if (!model.value.trim()) model.value = r.models[0];
        say(true, r.models.length + (r.models.length === 1 ? " model: " : " models: ") + r.models.slice(0, 8).join(", ") + (r.models.length > 8 ? ", …" : ""));
      } catch (ex) { say(false, ex.message); } finally { findBtn.disabled = false; }
    };
    const findBtn = h("button", { type: "button", class: "btn", onclick: find }, icon("search"), "Find models");
    const submit = (e) => {
      e.preventDefault();
      api("/setup/providers", { method: "POST", body: JSON.stringify({ name: name.value.trim(), base_url: addr.value.trim(), key: key.value, model: model.value.trim(),
        input_usd: Number(inP.value) || 0, output_usd: Number(outP.value) || 0, use_first: first.checked }) })
        .then(r => { adding = false; toast("Added " + r.name); state.models = null; paint(); })
        .catch(ex => toast(ex.message, true));
    };
    return h("form", { class: "conn-form setup-form", onsubmit: submit },
      h("p", { class: "faint conn-help" }, "A model on another computer or server: Ollama, vLLM, LM Studio, llama.cpp, or any service with an OpenAI-compatible API. Type its IP address or URL, then find its models."),
      h("div", { class: "conn-grid" }, field("Server address", addr, "IP or host, with the port. http:// and /v1 are added when missing."), field("API key", key)),
      h("div", { class: "conn-actions", style: "margin-bottom:12px" }, findBtn, note),
      h("div", { class: "conn-grid" }, field("Model", model), field("Name in Kite", name, "Lowercase letters, digits and -")),
      found,
      h("div", { class: "conn-grid" }, field("Input price (USD / 1M tokens)", inP, "0 for your own server"), field("Output price (USD / 1M tokens)", outP)),
      h("label", { class: "setup-check" }, first, h("span", {}, "Use this model first for every task")),
      h("div", { class: "conn-actions" }, h("button", { type: "submit", class: "btn primary" }, "Add provider")));
  };
  await paint();
}

// ---------- the app window: its own right-click menu, no browser chrome ----------
// The launcher opens the dashboard with #app (and the key on first start)
// in an app window; links then open inside it instead of showing their URL.
(function appWindow() {
  const m = location.hash.match(/^#app(?:&key=([A-Za-z0-9_\-]+))?(?:&go=([A-Za-z0-9_\-\/]+))?/);
  if (m) {
    sessionStorage.setItem("kite_app", "1");
    if (m[1]) { state.key = m[1]; localStorage.setItem("kite_key", m[1]); }
    history.replaceState(null, "", location.pathname + "#" + (m[2] && m[2].startsWith("/") ? m[2] : "/"));
  }
  if (sessionStorage.getItem("kite_app") !== "1") return;
  document.documentElement.classList.add("app-mode");
  // The window's own bar repeats the name next to the icon, above a sidebar
  // that already carries it. A left-to-right mark is a title with nothing
  // to draw: an empty one would make the browser show the address instead.
  document.title = "\u200E";
  // an <a href> shows its address in a corner bubble on hover; in the app
  // the in-page links move to data-href and are followed on click
  const one = (a) => { a.dataset.href = a.getAttribute("href"); a.removeAttribute("href"); a.setAttribute("role", "link"); a.tabIndex = 0; };
  const strip = (n) => {
    if (n.nodeType !== 1) return;
    if (n.matches('a[href^="#"]')) one(n);
    n.querySelectorAll('a[href^="#"]').forEach(one);
  };
  strip(document.body);
  new MutationObserver(ms => ms.forEach(x => x.addedNodes.forEach(strip))).observe(document.body, { childList: true, subtree: true });
  const follow = (e) => {
    const a = e.target.closest?.("a[data-href]");
    if (!a) return;
    e.preventDefault();
    location.hash = a.dataset.href;
  };
  document.addEventListener("click", follow);
  document.addEventListener("keydown", (e) => { if (e.key === "Enter") follow(e); });
  // no browser zoom by wheel or keys, no print or find bars
  addEventListener("wheel", (e) => { if (e.ctrlKey) e.preventDefault(); }, { passive: false });
  document.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && ["p", "s", "u", "f", "g", "h", "j", "d", "=", "+", "-", "0"].includes(e.key.toLowerCase())) e.preventDefault();
  });
})();

// Right-click: what fits where you click, not the browser's own menu.
document.addEventListener("contextmenu", (e) => {
  if (e.shiftKey) return; // Shift + right-click still gives the browser menu
  const t = e.target;
  const field = t.closest("input, textarea, [contenteditable]");
  const sel = String(getSelection() || "");
  const anchor = { getBoundingClientRect: () => ({ left: e.clientX, right: e.clientX, top: e.clientY, bottom: e.clientY }) };
  const items = [];
  if (field && !field.disabled && field.type !== "password") {
    items.push({ label: "Paste", icon: "copy", pick: () => navigator.clipboard.readText().then(txt => { field.focus(); document.execCommand("insertText", false, txt); }).catch(() => toast("Paste with Ctrl+V", true)) });
    if (sel) items.push({ label: "Copy", icon: "copy", pick: () => navigator.clipboard.writeText(sel) });
    items.push({ label: "Select all", icon: "list", pick: () => { field.focus(); field.select?.(); } });
  } else if (field && field.type === "password") {
    items.push({ label: "Paste", icon: "key", pick: () => navigator.clipboard.readText().then(txt => { field.focus(); document.execCommand("insertText", false, txt); }).catch(() => toast("Paste with Ctrl+V", true)) });
  } else {
    if (sel) items.push({ label: "Copy", icon: "copy", pick: () => navigator.clipboard.writeText(sel).then(() => toast("Copied")) });
    const task = t.closest("[data-session]");
    if (task) {
      const id = task.dataset.session;
      items.push({ label: "Open task", icon: "open", pick: () => { location.hash = "#/session/" + id; } });
      items.push({ label: "Copy task ID", icon: "copy", pick: () => navigator.clipboard.writeText(id).then(() => toast("Copied " + id)) });
      items.push({ label: "Delete task", icon: "x", red: true, desc: "Removes it and its history. Spending stays counted.", pick: () => deleteTask(id) });
      items.push("-");
    }
    items.push({ label: "New task", icon: "plus", pick: () => { location.hash = "#/"; } });
    items.push({ label: "Settings", icon: "sliders", desc: "Model keys and agent defaults", pick: () => { location.hash = "#/settings"; } });
    items.push("-");
    items.push({ label: "Reload", icon: "undo", pick: () => route() });
    items.push({ label: "Theme: " + (localStorage.getItem("kite_theme") || "system"), icon: "sun", pick: () => $("#theme").click() });
  }
  if (!items.length) return;
  e.preventDefault();
  menu(anchor, items);
});

async function deleteTask(id) {
  try {
    await api("/sessions/" + encodeURIComponent(id), { method: "DELETE" });
    toast("Deleted the task");
    if (location.hash === "#/session/" + id) location.hash = "#/"; else route();
  } catch (ex) { toast(ex.message, true); }
}

// ---------- command palette (Ctrl+K) and keyboard shortcuts ----------
const PAGES = [
  ["#/", "Tasks", "list"], ["#/agents", "Agents", "bot"], ["#/harness", "Agents: harness", "layers"], ["#/automations", "Automations", "clock"], ["#/connections", "Integrations: services", "plug"], ["#/plugins", "Integrations: MCP apps", "box"],
  ["#/stats", "Stats", "activity"], ["#/audit", "Activity", "shieldCheck"], ["#/settings", "Settings", "sliders"], ["#/models", "Settings: models", "cpu"],
  ["#/secrets", "Settings: secrets", "shield"], ["#/skills", "Settings: skills", "spark"], ["#/keys", "Settings: access keys", "key"],
];
let paletteEl = null;
function closePalette() { if (paletteEl) { paletteEl.remove(); paletteEl = null; } }
async function openPalette() {
  if (paletteEl || !state.key) return;
  const input = h("input", { placeholder: "Jump to a page or a task…", "aria-label": "Search pages and tasks", autocomplete: "off", spellcheck: "false" });
  const list = h("div", { class: "pal-list", role: "listbox" });
  let items = [
    { label: "New task", hint: "N", ico: "plus", go: () => { location.hash = "#/"; setTimeout(() => document.querySelector(".prompt textarea")?.focus(), 80); } },
    ...PAGES.map(([href, label, ico]) => ({ label, ico, go: () => { location.hash = href; } })),
    { label: "Switch theme", ico: "sun", go: () => $("#theme").click() },
    { label: "Connect a model", ico: "cpu", go: () => { location.hash = "#/welcome"; } },
    { label: "Tutorial", ico: "spark", go: () => openTour() },
    { label: "Watch the trailer", ico: "window", go: openTrailer },
  ];
  let sel = 0, shown = items;
  const paint = () => {
    const q = input.value.trim().toLowerCase();
    shown = items.filter(x => !q || x.label.toLowerCase().includes(q)).slice(0, 12);
    sel = Math.min(sel, Math.max(0, shown.length - 1));
    list.replaceChildren(...shown.map((x, i) => h("button", { type: "button", class: "pal-item" + (i === sel ? " on" : ""), role: "option", "aria-selected": String(i === sel),
      onmousemove: () => { if (sel !== i) { sel = i; paint(); } }, onclick: () => { closePalette(); x.go(); } },
      x.node || icon(x.ico), h("span", { class: "ell" }, x.label), x.hint ? h("kbd", {}, x.hint) : x.sub ? h("small", {}, x.sub) : null)));
    if (!shown.length) list.append(h("p", { class: "pal-empty" }, "Nothing matches."));
  };
  input.addEventListener("input", () => { sel = 0; paint(); });
  input.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown") { e.preventDefault(); sel = (sel + 1) % Math.max(1, shown.length); paint(); }
    else if (e.key === "ArrowUp") { e.preventDefault(); sel = (sel - 1 + shown.length) % Math.max(1, shown.length); paint(); }
    else if (e.key === "Enter") { e.preventDefault(); const x = shown[sel]; if (x) { closePalette(); x.go(); } }
    else if (e.key === "Escape") { e.preventDefault(); closePalette(); }
  });
  paletteEl = h("div", { class: "pal-back", onmousedown: (e) => { if (e.target === paletteEl) closePalette(); } },
    h("div", { class: "pal", role: "dialog", "aria-label": "Command palette" }, h("div", { class: "pal-in" }, icon("search"), input), list));
  document.body.append(paletteEl);
  paint();
  input.focus();
  // earlier tasks join the list when they arrive
  api("/sessions?limit=30").then(ss => {
    const tasks = ss.filter(s => !s.parent_id).map(s => ({ label: s.title || "Untitled task", sub: rel(s.updated_at), node: agentIcon(s.id, 16), go: () => { location.hash = "#/session/" + s.id; } }));
    items = [...items, ...tasks];
    if (paletteEl) paint();
  }).catch(() => {});
}
document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "k") { e.preventDefault(); paletteEl ? closePalette() : openPalette(); return; }
  const typing = e.target.closest && e.target.closest("input, textarea, select, [contenteditable]");
  if (typing || e.ctrlKey || e.metaKey || e.altKey || paletteEl || !state.key) return;
  if (e.key === "n") { e.preventDefault(); location.hash = "#/"; setTimeout(() => document.querySelector(".prompt textarea")?.focus(), 80); }
});
$("#side-search").append(icon("search"), h("span", {}, "Search"), h("kbd", {}, navigator.platform.startsWith("Mac") ? "⌘K" : "Ctrl K"));
$("#side-search").addEventListener("click", openPalette);

if (signinCode) {
  fetch("/auth/oidc/exchange", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code: signinCode }) })
    .then(r => r.ok ? r.json() : null)
    .then(r => { if (r && r.token) { state.key = r.token; localStorage.setItem("kite_key", r.token); } })
    .catch(() => {})
    .finally(route);
} else {
  route();
}
