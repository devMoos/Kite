// Runs in the page shown by Kite's own window on Windows, which has no
// title bar (window_windows.go puts it there before the page's scripts).
// It draws the three window buttons and lets the top strip of the page move
// the window. It belongs to the window, not to the dashboard, so it works
// with a server of any version.
(() => {
  if (window.top !== window || !window.chrome || !window.chrome.webview) return;
  const say = (what) => window.chrome.webview.postMessage("kite:" + what);
  const css = `
.kite-win { position: fixed; top: 0; right: 0; z-index: 2147483000; display: flex; }
.kite-win button { all: unset; box-sizing: border-box; width: 44px; height: 32px; display: grid; place-items: center; color: var(--muted, #8b8b8b); cursor: default; transition: background .14s ease, color .14s ease; }
.kite-win svg { width: 12px; height: 12px; fill: none; stroke: currentColor; stroke-width: 1.1; stroke-linecap: round; stroke-linejoin: round; transition: transform .18s ease; }
.kite-win button:hover { background: var(--surface-2, rgba(128, 128, 128, .2)); color: var(--text, inherit); }
.kite-win button:hover svg { transform: scale(1.12); }
.kite-win button:active svg { transform: scale(.92); }
.kite-win button.close:hover { background: #e5484d; color: #fff; }
.kite-win button:focus-visible { outline: 2px solid var(--blue, #3b82f6); outline-offset: -2px; }`;
  const button = (label, what, shape, cls) => {
    const b = document.createElement("button");
    b.type = "button";
    b.tabIndex = -1;
    if (cls) b.className = cls;
    b.setAttribute("aria-label", label);
    b.innerHTML = '<svg viewBox="0 0 12 12" aria-hidden="true">' + shape + "</svg>";
    b.addEventListener("click", () => say(what));
    return b;
  };
  const build = () => {
    if (document.querySelector(".kite-win")) return;
    document.documentElement.classList.add("frameless");
    const style = document.createElement("style");
    style.textContent = css;
    document.head.append(style);
    const box = document.createElement("div");
    box.className = "kite-win";
    box.append(
      button("Minimize", "min", '<path d="M2 6h8"/>'),
      button("Maximize or restore", "max", '<rect x="2.5" y="2.5" width="7" height="7" rx="1.2"/>'),
      button("Close", "close", '<path d="M2.5 2.5l7 7M9.5 2.5l-7 7"/>', "close"));
    document.body.append(box);
  };
  if (document.body) build(); else document.addEventListener("DOMContentLoaded", build);

  // The top strip moves the window where nothing else would take the click,
  // and a double click there maximizes. The window moves once the mouse
  // does: a plain click must stay a click.
  const free = (e) => e.clientY < 40 && e.target.closest && !e.target.closest("button, a, input, select, textarea, label, [role=link], [role=button], [contenteditable], .kite-win, .menu");
  let from = null;
  document.addEventListener("mousedown", (e) => { from = e.button === 0 && free(e) ? { x: e.screenX, y: e.screenY } : null; });
  document.addEventListener("mouseup", () => { from = null; });
  document.addEventListener("mousemove", (e) => {
    if (!from || !(e.buttons & 1)) { from = null; return; }
    if (Math.abs(e.screenX - from.x) + Math.abs(e.screenY - from.y) > 3) { from = null; say("drag"); }
  });
  document.addEventListener("dblclick", (e) => { if (free(e)) say("max"); });
})();
