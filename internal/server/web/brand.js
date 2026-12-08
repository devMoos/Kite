"use strict";
// Brand marks, motion primitives and small animated scenes for the dashboard.
// Every SVG here is constant markup; nothing user-supplied reaches innerHTML.

let brandSeq = 0;

// The mark: a dark tile carrying the square from the wordmark's i.
const MARK_SVG = '<svg viewBox="0 0 32 32" aria-hidden="true"><rect width="32" height="32" rx="9" fill="currentColor"/><rect x="18" y="7" width="7" height="7" rx="1.3" fill="var(--mark-cut, var(--bg))"/></svg>';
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
