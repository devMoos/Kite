// The tutorial: eight short lessons, each with an animated demo drawn from the
// page's own parts (no video, works offline). A demo is a function of time, so
// it loops, can be stopped, and stands still under reduced motion.
"use strict";

const TOUR_W = 600, TOUR_H = 330;
const tClamp = (x, a = 0, b = 1) => Math.max(a, Math.min(b, x));
const tOut = (x) => 1 - Math.pow(1 - tClamp(x), 3);
const tEase = (x) => { x = tClamp(x); return x < .5 ? 4 * x * x * x : 1 - Math.pow(-2 * x + 2, 3) / 2; };
const tPop = (x) => { x = tClamp(x); return 1 - Math.exp(-6 * x) * Math.cos(9 * x); };
const tTyped = (text, t, from, secs) => text.slice(0, Math.floor(tClamp((t - from) / secs) * text.length));
// an element that appears at `from`: fades and slides in
function tShow(el, t, from, dy = 8, secs = .35) {
  const k = tOut((t - from) / secs);
  el.style.opacity = k.toFixed(3);
  el.style.transform = `translateY(${((1 - k) * dy).toFixed(1)}px)`;
}
function tBox(cls, style, ...kids) { return h("div", { class: cls, style }, ...kids); }
function tCheck() { const i = icon("check"); i.setAttribute("stroke-width", "3"); return i; }

// The pointer: moves through [time, x, y] points and presses at the given times.
function tPointer(stage, points, clicks) {
  const el = tBox("td-cur");
  el.innerHTML = '<svg viewBox="0 0 24 24" width="22" height="22"><path d="M4 2.5l15 9.2-6.6 1.4 3.9 7.3-2.7 1.4-3.9-7.3L4.8 19z" fill="var(--text)" stroke="var(--surface)" stroke-width="1.4" stroke-linejoin="round"/></svg>';
  stage.append(el);
  return (t) => {
    let [, x, y] = points[0];
    for (let i = 1; i < points.length; i++) {
      const a = points[i - 1], b = points[i];
      if (t >= a[0]) { const k = tEase((t - a[0]) / (b[0] - a[0])); x = a[1] + (b[1] - a[1]) * k; y = a[2] + (b[2] - a[2]) * k; }
    }
    let press = 0;
    for (const c of clicks) { const d = t - c; if (d > -.08 && d < .16) press = d < 0 ? 1 + d / .08 : 1 - d / .16; }
    el.style.opacity = (tOut((t - points[0][0]) / .25) * (1 - tEase((t - points[points.length - 1][0]) / .3))).toFixed(3);
    el.style.transform = `translate(${x.toFixed(1)}px, ${y.toFixed(1)}px) scale(${(1 - .18 * press).toFixed(3)})`;
  };
}

const TOUR = [
  {
    title: "Connect a model",
    text: "Paste one API key, or use a model that already runs on this computer. Kite recognises the provider from the key and picks sensible models; you can change them later in Settings.",
    go: ["Connect a model", "#/welcome"], secs: 7,
    build(stage) {
      const key = h("span", {}), caret = h("i", { class: "td-caret" });
      const btn = tBox("td-btn", "margin-left:8px", "Connect");
      const names = ["OpenAI", "Anthropic", "DeepSeek", "Gemini", "Ollama"];
      const chips = names.map(n => h("span", { class: "td-chip" }, n));
      const found = tBox("td-line", "", h("span", { class: "td-dot" }, tCheck()), h("span", {}, h("b", {}, "DeepSeek"), " recognized · 2 models ready"));
      stage.append(tBox("td-card", "left:70px;top:52px;width:460px",
        h("b", { class: "td-h" }, "Connect a model"),
        h("div", { class: "td-sub" }, "Paste a key, or use a local model."),
        tBox("td-row", "margin-top:14px", tBox("td-input", "", key, caret), btn),
        tBox("td-chips", "", ...chips), found));
      const cur = tPointer(stage, [[3.1, 520, 300], [3.7, 478, 150], [4.9, 520, 215]], [3.9]);
      return (t) => {
        const n = Math.floor(tClamp((t - .7) / 1.5) * 26);
        key.textContent = n ? "sk-" + "•".repeat(Math.max(0, n - 3)) : "";
        caret.style.opacity = t < 3.9 && (t < 2.3 || Math.floor(t * 2.5) % 2 === 0) ? 1 : 0;
        chips.forEach((c, i) => { tShow(c, t, .25 + i * .06); c.classList.toggle("on", i === 2 && t > 2.35); });
        tShow(found, t, 2.5);
        const ok = t > 3.92; btn.classList.toggle("ok", ok); btn.textContent = ok ? "Connected ✓" : "Connect";
        cur(t);
      };
    },
  },
  {
    title: "Say what you want done",
    text: "Pick a project folder and describe the result in plain words. Kite plans the work, edits the files and runs your tests. The permission under the box decides how far it may go without asking.",
    go: ["Write a task", "#/"], secs: 7.5,
    build(stage) {
      const TASK = "Validate the signup form: reject a bad email and short passwords";
      const text = h("span", {}), caret = h("i", { class: "td-caret" });
      const send = tBox("td-send", "", icon("plus"));
      send.firstChild.innerHTML = '<path d="M12 19V5M5 12l7-7 7 7"/>';
      const pill = tBox("td-pill", "left:70px;top:250px", h("i", { class: "td-live" }), "Kite is on it · similar tasks took about 20 s");
      stage.append(tBox("td-card", "left:70px;top:48px;width:460px",
        tBox("td-proj", "", icon("folder"), h("b", {}, "signup"), h("span", {}, "C:\\code\\signup")),
        tBox("td-ta", "", text, caret),
        tBox("td-row", "margin-top:10px", h("span", { class: "td-chip" }, "Router"), h("span", { class: "td-chip" }, "Edits workspace"), h("span", { style: "flex:1" }), send)), pill);
      const cur = tPointer(stage, [[3.9, 540, 300], [4.5, 494, 200], [5.8, 540, 260]], [4.7]);
      return (t) => {
        text.textContent = t > 4.75 ? "" : tTyped(TASK, t, .6, 3);
        caret.style.opacity = t < 3.6 || Math.floor(t * 2.5) % 2 === 0 ? 1 : 0;
        tShow(pill, t, 4.95, 10);
        cur(t);
      };
    },
  },
  {
    title: "Call an agent by name",
    text: "Type @ and a name, and the task runs under that agent's brief: @debugger finds a cause, @reviewer reviews a change, @superagent owns a task until it is verified. The Agents page lists all 27 of them.",
    go: ["Open Agents", "#/agents"], secs: 8,
    build(stage) {
      const REST = "fix the failing signup test";
      const AG = [["superagent", "Owns the task to verified done"], ["reviewer", "Reviews a change"], ["verifier", "Checks finished work"], ["debugger", "Finds the cause"]];
      const chip = h("span", { class: "td-at" }, agentIcon("superagent", 16), "@superagent");
      const text = h("span", {}), caret = h("i", { class: "td-caret" });
      const hl = tBox("td-hl");
      const rows = AG.map(([n, d]) => tBox("td-opt", "", agentIcon(n, 18), h("b", {}, "@" + n), h("span", {}, d)));
      const list = tBox("td-list", "left:86px;top:132px;width:330px", hl, ...rows);
      stage.append(tBox("td-card", "left:70px;top:48px;width:460px;height:150px",
        tBox("td-proj", "", icon("folder"), h("b", {}, "signup"), h("span", {}, "C:\\code\\signup")),
        tBox("td-ta", "", chip, text, caret)), list);
      const cur = tPointer(stage, [[2.0, 520, 300], [2.6, 250, 166], [3.4, 250, 166], [4.2, 520, 280]], [3.1]);
      return (t) => {
        const picked = t > 3.15;
        text.textContent = picked ? " " + tTyped(REST, t, 3.6, 1.6) : tTyped("@su", t, .7, .6);
        chip.style.display = picked ? "inline-flex" : "none";
        chip.style.transform = `scale(${(.6 + .4 * tPop((t - 3.15) / .5)).toFixed(3)})`;
        caret.style.opacity = t < 5.4 || Math.floor(t * 2.5) % 2 === 0 ? 1 : 0;
        const open = tOut((t - 1.2) / .3) * (1 - tEase((t - 3.15) / .18));
        list.style.opacity = open.toFixed(3);
        list.style.transform = `translateY(${((1 - open) * -8).toFixed(1)}px)`;
        rows.forEach((r, i) => tShow(r, t, 1.25 + i * .06, 0));
        cur(t);
      };
    },
  },
  {
    title: "It asks before it goes too far",
    text: "Anything outside the permission you set stops and waits for you: a command that is not on the allow list, a push, a file outside the project. Allow it once, always, or deny it. Every decision is written to Activity.",
    go: ["Open Activity", "#/audit"], secs: 7,
    build(stage) {
      const allow = tBox("td-btn", "", "Allow once");
      const ok = tBox("td-line", "", h("span", { class: "td-dot" }, tCheck()), h("span", {}, "Allowed once · written to ", h("b", {}, "Activity")));
      const card = tBox("td-card", "left:70px;top:40px;width:460px",
        tBox("td-row", "", h("span", { class: "td-shield" }, icon("shield")), h("div", {}, h("b", { class: "td-h" }, "Kite wants to run a command"), h("div", { class: "td-sub" }, "Not on the allow list · signup"))),
        tBox("td-term", "", h("span", {}, "$ "), "git push origin main"),
        tBox("td-row", "margin-top:12px;gap:8px", allow, tBox("td-btn ghost", "", "Always"), tBox("td-btn ghost", "", "Deny")), ok);
      stage.append(card);
      const cur = tPointer(stage, [[2.0, 520, 310], [2.8, 140, 208], [4.2, 200, 270]], [3.0]);
      return (t) => {
        tShow(card, t, .2, 14, .5);
        const done = t > 3.02; allow.classList.toggle("ok", done); allow.textContent = done ? "Allowed ✓" : "Allow once";
        tShow(ok, t, 3.2);
        cur(t);
      };
    },
  },
  {
    title: "Done means checked",
    text: "A task does not end as done on the agent's word. Kite runs the project's checks and the acceptance criteria you wrote itself, and a verifier judges the result with fresh eyes. You see what changed, what was run and what it cost.",
    go: ["Open Tasks", "#/tasks"], secs: 8,
    build(stage) {
      const STEPS = [["Plan", "Read the validator and its tests"], ["Execute", "11 actions · signup.go +12 −2"], ["Verify", "go test ./... · 4 of 4 criteria pass"], ["Done", "1 file changed · $0.004"]];
      const AT = [.6, 1.8, 3.2, 4.8, 5.3];
      const bar = h("i", {});
      const rows = STEPS.map(([n, d]) => { const ic = h("span", { class: "td-ico" }); return { ic, el: tBox("td-step", "", ic, h("b", {}, n), h("span", {}, d)) }; });
      const badge = h("span", { class: "td-badge" }, tCheck(), "verified");
      stage.append(tBox("td-card", "left:70px;top:34px;width:460px;padding-top:12px", tBox("td-prog", "", bar), ...rows.map(r => r.el)), badge);
      badge.style.cssText = "left:420px;top:262px";
      return (t) => {
        bar.style.width = (100 * tClamp((t - AT[0]) / (AT[4] - AT[0]))).toFixed(1) + "%";
        rows.forEach((r, i) => {
          const act = t >= AT[i] && t < AT[i + 1], done = t >= AT[i + 1];
          r.ic.className = "td-ico" + (done ? " done" : act ? " act" : "");
          r.ic.style.transform = act ? `rotate(${(t * 420) % 360}deg)` : `scale(${done ? (1 + .25 * Math.exp(-8 * (t - AT[i + 1]))).toFixed(3) : 1})`;
          if (done && !r.ic.firstChild) r.ic.append(tCheck()); else if (!done && r.ic.firstChild) r.ic.replaceChildren();
          r.el.style.opacity = t >= AT[i] ? 1 : .45;
        });
        badge.style.opacity = tClamp((t - 5.5) * 5).toFixed(3);
        badge.style.transform = `scale(${(.6 + .4 * tPop((t - 5.5) / .6)).toFixed(3)})`;
      };
    },
  },
  {
    title: "Let it work while you are away",
    text: "An automation runs a task on a schedule or when a webhook arrives: the tests every night, a summary every morning, a fix when CI fails. It runs with its own budget and never above the permission you gave it, and the result waits in your notifications.",
    go: ["Open Automations", "#/automations"], secs: 7,
    build(stage) {
      const sw = h("span", { class: "td-sw" }, h("i", {}));
      const state = h("span", { class: "td-sub", style: "margin:0" }, "Off");
      const next = tBox("td-line", "", h("span", { class: "td-dot" }, tCheck()), h("span", {}, "Next run tonight at ", h("b", {}, "02:00"), " · budget $1.00"));
      const bell = tBox("td-bell", "left:478px;top:22px", icon("bell"), h("b", {}, "1"));
      const note = tBox("td-pill", "left:250px;top:262px", h("i", { class: "td-live", style: "background:var(--green)" }), "nightly-tests finished · 42 passed");
      stage.append(tBox("td-card", "left:70px;top:58px;width:460px",
        tBox("td-row", "gap:12px", h("span", { class: "td-shield", style: "margin:0;background:var(--blue-soft);color:var(--blue)" }, icon("clock")),
          h("div", { style: "flex:1" }, h("b", { class: "td-h" }, "nightly-tests"), h("div", { class: "td-sub" }, "Weekdays at 02:00 · signup")), state, sw),
        tBox("td-term", "", h("span", {}, "task "), "Run the tests. If any fail, find the cause."), next), bell, note);
      const cur = tPointer(stage, [[1.2, 520, 310], [2.0, 492, 96], [3.2, 540, 180]], [2.2]);
      return (t) => {
        const on = t > 2.22; sw.classList.toggle("on", on); state.textContent = on ? "On" : "Off";
        tShow(next, t, 2.5);
        tShow(note, t, 4.3, 10);
        const k = tPop((t - 4.3) / .6); bell.lastChild.style.transform = `scale(${t > 4.3 ? k.toFixed(3) : 0})`;
        bell.firstChild.style.transform = `rotate(${(t > 4.3 ? Math.sin((t - 4.3) * 18) * 14 * Math.exp(-3 * (t - 4.3)) : 0).toFixed(1)}deg)`;
        cur(t);
      };
    },
  },
  {
    title: "Know what it costs",
    text: "Kite routes each step to the cheapest model that can do it and counts every token. Stats shows what you spent, how many tasks were verified and which model did the work; a daily and a per-task budget stop a run before it gets expensive.",
    go: ["Open Stats", "#/stats"], secs: 7,
    build(stage) {
      const big = h("b", { class: "td-big" }, "$0.000"), kv = h("div", { class: "td-sub" });
      const b1 = h("i", { style: "background:var(--blue)" }), b2 = h("i", { style: "background:var(--green)" });
      const DAYS = [.3, .55, .2, .8, .45, 1, .6];
      const bars = DAYS.map((v, i) => h("i", { class: i === 5 ? "hi" : "" }));
      stage.append(tBox("td-card", "left:70px;top:30px;width:460px",
        h("div", { class: "td-sub", style: "margin:0" }, "This week"), big, kv,
        tBox("td-mrow", "", h("span", {}, "deepseek-flash"), b1, h("em", {}, "7 tasks · $0.012")),
        tBox("td-mrow", "", h("span", {}, "deepseek-pro"), b2, h("em", {}, "2 tasks · $0.042")),
        tBox("td-days", "", ...bars)));
      return (t) => {
        const k = tOut((t - .5) / 1.8);
        big.textContent = "$" + (0.054 * k).toFixed(3);
        kv.textContent = `${Math.round(9 * k)} tasks · ${Math.round(89 * k)}% verified · 4m 10s of work`;
        b1.style.width = (150 * tOut((t - 1.2) / 1)).toFixed(1) + "px";
        b2.style.width = (44 * tOut((t - 1.4) / 1)).toFixed(1) + "px";
        bars.forEach((b, i) => { b.style.height = (DAYS[i] * 44 * tPop((t - 1.6 - i * .07) / .9)).toFixed(1) + "px"; });
      };
    },
  },
  {
    title: "Set the project up once",
    text: "The Harness page checks what a project gives its agents: rules, tools, memory, checks, evals and limits. One button writes the missing files (KITE.md, .kite/project.yaml) so every later task starts from the same ground.",
    go: ["Open Harness", "#/harness"], secs: 7.5,
    build(stage) {
      const N = 17, R = 44, C = 2 * Math.PI * R;
      const ring = tBox("td-ring");
      ring.innerHTML = `<svg viewBox="0 0 100 100"><circle cx="50" cy="50" r="${R}" fill="none" stroke="var(--surface-3)" stroke-width="7"/><circle class="a" cx="50" cy="50" r="${R}" fill="none" stroke="var(--green)" stroke-width="7" stroke-linecap="round" stroke-dasharray="${C.toFixed(1)}"/></svg><b>0</b>`;
      const arc = ring.querySelector(".a"), num = ring.querySelector("b");
      const cells = Array.from({ length: N }, () => h("i", {}));
      const ROWS = [["Project rules", "KITE.md"], ["Verification", "go test ./... · run by Kite"], ["Evals", "8 tasks"]];
      const rows = ROWS.map(([a, b]) => { const em = h("em", {}, "Ready"); return { em, el: tBox("td-hrow", "", h("b", {}, a), h("span", {}, b), em) }; });
      stage.append(tBox("td-card", "left:70px;top:26px;width:460px",
        tBox("td-row", "gap:18px", ring, h("div", {}, h("div", { class: "td-sub", style: "margin:0" }, "Harness · signup"), h("b", { class: "td-h", style: "font-size:19px" }, "of 17 layers ready"))),
        tBox("td-cells", "", ...cells), ...rows.map(r => r.el)));
      return (t) => {
        const k = tOut((t - .6) / 2.2);
        num.textContent = Math.round(N * k);
        arc.style.strokeDashoffset = (C * (1 - k)).toFixed(1);
        cells.forEach((c, i) => { const at = .7 + i * .11, on = t > at; c.classList.toggle("on", on); c.style.transform = `scaleY(${on ? (1 + .9 * Math.exp(-7 * (t - at))).toFixed(3) : 1})`; });
        rows.forEach((r, i) => { tShow(r.el, t, 2.2 + i * .22, 0); r.em.style.transform = `scale(${(.5 + .5 * tPop((t - 2.5 - i * .22) / .5)).toFixed(3)})`; r.em.style.opacity = tClamp((t - 2.5 - i * .22) * 6).toFixed(3); });
      };
    },
  },
];

function openTour(first = 0) {
  if (document.querySelector(".tour-back")) return;
  localStorage.setItem("kite_tour", "1");
  let at = tClamp(first, 0, TOUR.length - 1), raf = 0, frame = null, t0 = 0, last = 0, auto = false;
  const stage = h("div", { class: "td-stage", "aria-hidden": "true" });
  const fit = h("div", { class: "td-fit" }, stage);
  const title = h("h3", {}), text = h("p", {}), count = h("span", { class: "tour-n" });
  const nav = h("div", { class: "tour-nav", role: "tablist", "aria-label": "Lessons" });
  const back = h("button", { type: "button", class: "btn", onclick: () => { setAuto(false); show(at - 1); } }, "Back");
  const next = h("button", { type: "button", class: "btn primary", onclick: () => { setAuto(false); if (at === TOUR.length - 1) close(); else show(at + 1); } });
  const go = h("button", { type: "button", class: "btn", onclick: () => { const [, href] = TOUR[at].go; close(); location.hash = href; if (href === "#/") setTimeout(() => document.querySelector(".prompt textarea")?.focus(), 120); } });
  const replay = h("button", { type: "button", class: "icon-btn td-replay", title: "Play again", "aria-label": "Play the demo again", onclick: () => { t0 = performance.now(); if (reduced) draw(TOUR[at].secs - .01); } }, icon("undo"));

  const bar = h("i", {});
  const play = h("button", { type: "button", class: "btn small tour-play", "aria-pressed": "false", onclick: () => setAuto(!auto, true) });
  // "Play all" goes through the lessons like a film; any step taken by hand stops it
  function setAuto(on, restart) {
    auto = on && !reduced;
    play.replaceChildren(icon(auto ? "stop" : "window"), auto ? "Stop" : "Play all");
    play.setAttribute("aria-pressed", String(auto));
    if (auto && restart) show(at === TOUR.length - 1 ? 0 : at);
  }
  const draw = (t) => { if (frame) frame(t); bar.style.transform = `scaleX(${tClamp(t / TOUR[at].secs).toFixed(4)})`; };
  const tick = (now) => {
    const d = TOUR[at], t = ((now - t0) / 1000) % (d.secs + 1.2); // a short hold before the loop starts again
    if (auto && t < last) { // the demo ended: on to the next lesson
      last = 0;
      if (at < TOUR.length - 1) show(at + 1); else setAuto(false);
    } else { last = t; draw(Math.min(t, d.secs)); }
    raf = requestAnimationFrame(tick);
  };
  function show(i) {
    at = tClamp(i, 0, TOUR.length - 1);
    const d = TOUR[at];
    stage.replaceChildren();
    frame = d.build(stage);
    title.textContent = d.title; text.textContent = d.text;
    count.textContent = `${at + 1} of ${TOUR.length}`;
    back.disabled = at === 0;
    next.textContent = at === TOUR.length - 1 ? "Finish" : "Next";
    go.replaceChildren(d.go[0]);
    [...nav.children].forEach((b, n) => { b.classList.toggle("on", n === at); b.classList.toggle("seen", n < at); b.setAttribute("aria-selected", n === at ? "true" : "false"); });
    t0 = performance.now(); last = 0;
    draw(reduced ? d.secs - .01 : 0);
  }
  TOUR.forEach((d, n) => nav.append(h("button", { type: "button", role: "tab", class: "tour-step", onclick: () => { setAuto(false); show(n); } }, h("i", {}, String(n + 1)), h("span", {}, d.title))));

  const size = () => { const k = fit.clientWidth / TOUR_W; stage.style.transform = `scale(${k.toFixed(4)})`; fit.style.height = (TOUR_H * k).toFixed(1) + "px"; };
  const ro = new ResizeObserver(size);
  const key = (e) => {
    if (e.key === "Escape") close();
    else if (e.key === "ArrowRight") { setAuto(false); show(at + 1); }
    else if (e.key === "ArrowLeft") { setAuto(false); show(at - 1); }
  };
  function close() { cancelAnimationFrame(raf); ro.disconnect(); document.removeEventListener("keydown", key); wrap.remove(); }
  const wrap = h("div", { class: "tour-back", onmousedown: (e) => { if (e.target === wrap) close(); } },
    h("div", { class: "tour", role: "dialog", "aria-label": "Kite tutorial" },
      h("div", { class: "tour-side" }, glassMark(72), h("b", { class: "tour-h" }, "Learn Kite"), h("span", { class: "tour-sub" }, "Eight short lessons, about a minute."), nav, h("span", { style: "flex:1" }), reduced ? null : play),
      h("div", { class: "tour-main" },
        h("div", { class: "td-wrap" }, fit, replay, h("div", { class: "td-time" }, bar)),
        h("div", { class: "tour-body" }, title, text),
        h("div", { class: "tour-foot" }, count, go, h("span", { style: "flex:1" }), back, next)),
      h("button", { type: "button", class: "icon-btn tour-x", title: "Close", "aria-label": "Close the tutorial", onclick: close }, icon("x"))));
  document.body.append(wrap);
  ro.observe(fit); size();
  document.addEventListener("keydown", key);
  setAuto(false);
  show(at);
  next.focus();
  if (!reduced) raf = requestAnimationFrame(tick);
}
