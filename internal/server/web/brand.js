"use strict";
// Brand marks, motion primitives and small animated scenes for the dashboard.
// Every SVG here is constant markup; nothing user-supplied reaches innerHTML.

let brandSeq = 0;

// The mark: a soft blue pillow with two eyes, looking ahead. A darker copy
// sits 5 units lower as its edge, so it has depth without a gradient.
const MARK_PATH = "M50 7C68 7 68 4 80 4C88.8 4 96 11.2 96 20C96 32 93 32 93 50C93 68 96 68 96 80C96 88.8 88.8 96 80 96C68 96 68 93 50 93C32 93 32 96 20 96C11.2 96 4 88.8 4 80C4 68 7 68 7 50C7 32 4 32 4 20C4 11.2 11.2 4 20 4C32 4 32 7 50 7Z";
const MARK_SVG = '<svg viewBox="0 0 100 105" aria-hidden="true"><path class="m-edge" d="' + MARK_PATH + '" transform="translate(0 5)"/><path class="m-face" d="' + MARK_PATH + '"/><g class="ae"><rect x="42" y="32.5" width="12" height="27" rx="6"/><rect x="62" y="32.5" width="12" height="27" rx="6"/></g></svg>';
function mark(size) {
  const n = document.createElement("span");
  n.className = "mark";
  n.style.width = n.style.height = size + "px";
  n.innerHTML = MARK_SVG;
  return n;
}
// The wordmark: "kite" in Inter, tightly set, with a square dot on the i.
function wordmark() {
  const n = document.createElement("span");
  n.className = "wm";
  n.setAttribute("role", "img");
  n.setAttribute("aria-label", "Kite");
  const i = document.createElement("span");
  i.className = "wm-i";
  i.textContent = "\u0131"; // dotless i; the square dot is drawn in CSS
  n.append("k", i, "te");
  return n;
}

// ---------- motion primitives ----------

// Braille-style loader: a 2×4 dot grid where a short trail runs around the edge.
const BRAILLE_ORDER = [0, 2, 4, 6, 7, 5, 3, 1];
function braille() {
  const el = document.createElement("span");
  el.className = "braille";
  el.setAttribute("aria-hidden", "true");
  for (let i = 0; i < 8; i++) {
    const d = document.createElement("i");
    d.style.setProperty("--d", BRAILLE_ORDER.indexOf(i));
    el.append(d);
  }
  return el;
}

// Morph a label to new text: shared leading characters stay put, the rest
// blur in one by one while the width eases to the new length.
function morph(el, text, animateWidth = true) {
  const old = el.dataset.text != null ? el.dataset.text : el.textContent;
  if (old === text) return;
  el.dataset.text = text;
  el.setAttribute("aria-label", text);
  const reduce = matchMedia("(prefers-reduced-motion: reduce)").matches;
  let keep = 0;
  while (keep < old.length && keep < text.length && old[keep] === text[keep]) keep++;
  const from = el.offsetWidth;
  el.replaceChildren(...[...text].map((c, i) => {
    const s = document.createElement("span");
    s.textContent = c === " " ? " " : c;
    s.setAttribute("aria-hidden", "true");
    if (i >= keep && !reduce) { s.className = "mc"; s.style.setProperty("--i", i - keep); }
    return s;
  }));
  if (reduce || !from || !animateWidth) return;
  const to = el.scrollWidth;
  el.style.width = from + "px";
  requestAnimationFrame(() => {
    el.style.width = to + "px";
    setTimeout(() => { el.style.width = ""; }, 520);
  });
}

// ---------- frosted tooltips ----------
// Any element with data-tip gets one on hover or keyboard focus.
const TIPS = {
  running: "Kite is working on this task now",
  done: "Finished. Open it to see the changes and checks",
  failed: "Stopped by an error, a limit or a failed check",
  cancelled: "Stopped by you",
  idle: "Waiting for a follow-up message",
  pending: "Not started yet",
  allow: "Allowed by policy, a grant or a person",
  ask: "Waited for a person to decide",
  deny: "Blocked by policy",
  verified: "Every acceptance check passed",
  "verification failed": "At least one acceptance check failed",
  "not verified": "Finished without acceptance checks",
  ready: "An API key is set, so this model can be used",
  "no key": "Add a key: kite auth set <provider>",
  active: "This key can call the API",
  revoked: "This key no longer works",
  on: "Connected and started with each session",
  off: "Installed but disabled",
  "risk low": "Predicted to be safe and reversible",
  "risk medium": "Could have side effects; check the command",
  "risk high": "Predicted to be destructive or irreversible",
};
(function frostedTips() {
  let tip = null, owner = null;
  const hide = () => {
    if (!tip) return;
    const t = tip;
    t.classList.add("out");
    setTimeout(() => t.remove(), 160);
    tip = null; owner = null;
  };
  const show = (el) => {
    const text = el.dataset.tip || TIPS[el.dataset.tipKey];
    if (!text || el === owner) return;
    hide();
    owner = el;
    tip = document.createElement("div");
    tip.className = "frost-tip";
    tip.setAttribute("role", "tooltip");
    tip.textContent = text;
    document.body.append(tip);
    const r = el.getBoundingClientRect();
    const w = tip.offsetWidth, ht = tip.offsetHeight;
    let top = r.top - ht - 8, below = false;
    if (top < 8) { top = r.bottom + 8; below = true; }
    tip.style.left = Math.max(8, Math.min(innerWidth - w - 8, r.left + r.width / 2 - w / 2)) + "px";
    tip.style.top = top + "px";
    tip.style.setProperty("--ox", (r.left + r.width / 2 - parseFloat(tip.style.left)) + "px");
    tip.classList.toggle("below", below);
  };
  const find = (n) => n && n.closest && n.closest("[data-tip],[data-tip-key]");
  document.addEventListener("pointerover", (e) => { const el = find(e.target); if (el) show(el); else hide(); });
  document.addEventListener("focusin", (e) => { const el = find(e.target); if (el) show(el); });
  document.addEventListener("focusout", hide);
  document.addEventListener("scroll", hide, true);
  document.addEventListener("pointerdown", hide);
})();

// ---------- scenes ----------
// Small product-at-work illustrations for empty states. They hold a still pose
// and only play while their card is hovered or focused.
function el(tag, cls, ...kids) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  for (const k of kids) if (k != null) n.append(k);
  return n;
}
function sceneRoute() {
  const rows = [["deepseek", "deepseek-flash", "$0.14"], ["qwen", "qwen-plus", "$0.40"], ["ollama", "local", "$0"]];
  return el("div", "scene s-route", el("span", "sr-pill"),
    ...rows.map(([lg, name, price]) => el("div", "sr-row", logo(lg, 15), el("span", "", name), el("span", "sr-p", price))));
}
function sceneApprove() {
  const card = el("div", "sa-card",
    el("div", "sa-t", "Approval needed"),
    el("code", "", "$ rm -rf build/"),
    el("div", "sa-b", el("span", "sa-allow", "Allow"), el("span", "sa-deny", "Deny")),
    el("div", "sa-done", icon("shield"), "Denied by you"));
  return el("div", "scene s-approve", card);
}
function sceneVerify() {
  const rows = ["Tests pass", "greet.py prints hello", "No files outside src/"];
  return el("div", "scene s-verify", ...rows.map((t, i) => {
    const box = el("span", "sv-box");
    box.innerHTML = '<svg viewBox="0 0 12 12"><path d="M2.5 6.2 5 8.6 9.5 3.6" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>';
    const row = el("div", "sv-row", box, el("span", "", t));
    row.style.setProperty("--i", i);
    return row;
  }));
}
function sceneCost() {
  const hs = [30, 52, 38, 70, 46, 84, 60];
  const bars = el("div", "sc-bars", ...hs.map((v, i) => { const b = el("i"); b.style.setProperty("--h", v + "%"); b.style.setProperty("--i", i); return b; }));
  return el("div", "scene s-cost", el("div", "sc-n", el("b", "", "75%"), el("span", "", " cached")), bars);
}
function sceneDoc() {
  return el("div", "scene s-doc", el("div", "sd-page", el("i", "l1"), el("i", "l2 del"), el("i", "l3 add"), el("i", "l4")));
}
function scenePlug() {
  return el("div", "scene s-plug", el("span", "sp-socket", el("i", "sp-led")), el("span", "sp-plug"));
}
// An empty state: a scene plus a short line of text, playing on hover.
function emptyScene(scene, text) {
  const n = el("div", "empty-scene scene-host", scene, el("p", "", text));
  n.tabIndex = 0;
  return n;
}

// ---------- agent icons ----------
// Small agent characters: a soft shape in one colour with two dot eyes.
// The shape and colour come from a seed (a task or sub-agent ID), so the same
// agent always looks the same. Eyes blink on hover and glance while it works.
const AGENT_COLORS = ["#7c5cff", "#ec4899", "#16a34a", "#0ea5e9", "#f97316", "#14b8a6", "#6366f1", "#e11d48"];
const AGENT_SHAPES = [
  '<circle cx="12" cy="12.5" r="8.6"/>',
  '<rect x="3.6" y="4" width="16.8" height="16.8" rx="5.6"/>',
  '<path d="M12 2.9c1 0 1.9.4 2.6 1.1l5.4 5.4a3.7 3.7 0 0 1 0 5.2L14.6 20a3.7 3.7 0 0 1-5.2 0L4 14.6a3.7 3.7 0 0 1 0-5.2L9.4 4A3.7 3.7 0 0 1 12 2.9Z"/>',
  '<path d="M9.6 3.4a4.8 4.8 0 0 1 4.8 0l4.3 2.5a4.8 4.8 0 0 1 2.4 4.2v4.9a4.8 4.8 0 0 1-2.4 4.1l-4.3 2.5a4.8 4.8 0 0 1-4.8 0L5.3 19a4.8 4.8 0 0 1-2.4-4.1V10a4.8 4.8 0 0 1 2.4-4.2Z"/>',
  '<rect x="5.4" y="2.8" width="13.2" height="18.6" rx="6.6"/>',
  '<path d="M14.68 5.93A2.73 2.73 0 0 1 18.47 9.72A2.73 2.73 0 0 1 18.47 15.08A2.73 2.73 0 0 1 14.68 18.87A2.73 2.73 0 0 1 9.32 18.87A2.73 2.73 0 0 1 5.53 15.08A2.73 2.73 0 0 1 5.53 9.72A2.73 2.73 0 0 1 9.32 5.93A2.73 2.73 0 0 1 14.68 5.93Z"/>',
  '<path d="M10.1 4.5a2.2 2.2 0 0 1 3.8 0l6.6 11.6a2.6 2.6 0 0 1-2.3 3.9H5.8a2.6 2.6 0 0 1-2.3-3.9Z"/>',
];
function seedOf(s) {
  let x = 2166136261;
  for (const c of String(s)) { x ^= c.charCodeAt(0); x = Math.imul(x, 16777619); }
  return x >>> 0;
}
// agentIcon(seed, size) or agentIcon({shape, color}, size) for a fixed look.
function agentIcon(seed, size = 20) {
  const n = seedOf(typeof seed === "object" ? "" : seed);
  const shape = typeof seed === "object" ? seed.shape : n % AGENT_SHAPES.length;
  const color = typeof seed === "object" ? seed.color : AGENT_COLORS[(n >>> 8) % AGENT_COLORS.length];
  const ey = shape === 6 ? 14.6 : shape === 4 ? 11 : 12.2;
  const el = document.createElement("span");
  el.className = "agent-ico";
  el.style.width = el.style.height = size + "px";
  el.style.setProperty("--ac", color);
  el.setAttribute("aria-hidden", "true");
  el.innerHTML = `<svg viewBox="0 0 24 24"><g class="ab">${AGENT_SHAPES[shape]}</g><g class="ae"><circle cx="9.6" cy="${ey}" r="1.35"/><circle cx="14.4" cy="${ey}" r="1.35"/></g></svg>`;
  return el;
}
// The lead agent is Kite itself, so it wears the mark.
function leadIcon(size = 20) {
  const n = mark(size);
  n.classList.add("agent-ico", "lead");
  return n;
}
