"use strict";
// A small, safe Markdown renderer for model answers. It builds DOM nodes with
// createElement and textContent only: model output never reaches innerHTML.
// Supported: fenced code (with a copy button), headings, lists, quotes, rules,
// tables, and inline code, bold, italic, strike and http(s) links.
(function () {
  const el = (tag, cls, ...kids) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    for (const k of kids.flat()) if (k != null) n.append(k instanceof Node ? k : document.createTextNode(String(k)));
    return n;
  };

  // inline: `code`, **bold**, *italic* / _italic_, ~~strike~~, [text](url), bare URLs
  const INLINE = /(`+)([^`]|[^`][\s\S]*?[^`])\1(?!`)|\*\*([^\s*](?:[\s\S]*?[^\s*])?)\*\*|~~([^~]+)~~|\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)|(https?:\/\/[^\s<>()]+[^\s<>().,;:!?'"])|(?<![\w*])\*([^\s*](?:[^*\n]*?[^\s*])?)\*(?![\w*])|(?<![\w_])_([^\s_](?:[^_\n]*?[^\s_])?)_(?![\w_])/g;
  function inline(text) {
    const out = [];
    let last = 0;
    for (const m of text.matchAll(INLINE)) {
      if (m.index > last) out.push(text.slice(last, m.index));
      if (m[1]) out.push(el("code", "", m[2]));
      else if (m[3] != null) out.push(el("strong", "", inline(m[3])));
      else if (m[4] != null) out.push(el("s", "", inline(m[4])));
      else if (m[5] != null || m[7] != null) {
        const a = el("a", "", m[5] != null ? inline(m[5]) : m[7]);
        a.href = m[6] || m[7];
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        out.push(a);
      } else out.push(el("em", "", inline(m[8] != null ? m[8] : m[9])));
      last = m.index + m[0].length;
    }
    if (last < text.length) out.push(text.slice(last));
    return out;
  }

  function codeBlock(lang, code) {
    const btn = el("button", "md-copy", "Copy");
    btn.type = "button";
    btn.addEventListener("click", () => {
      navigator.clipboard.writeText(code).then(() => {
        btn.textContent = "Copied";
        setTimeout(() => { btn.textContent = "Copy"; }, 1400);
      });
    });
    const pre = el("pre", "", el("code", "", code));
    return el("div", "md-code", el("div", "md-code-head", el("span", "", lang || "text"), btn), pre);
  }

  const cells = (line) => line.trim().replace(/^\||\|$/g, "").split("|").map(c => c.trim());
  const isSep = (line) => /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/.test(line);
  const LIST = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;

  function list(lines, i, indent) {
    const ordered = /\d/.test(lines[i].match(LIST)[2]);
    const root = el(ordered ? "ol" : "ul");
    let li = null;
    while (i < lines.length) {
      const m = lines[i].match(LIST);
      if (m && m[1].length > indent + 1 && li) {
        const sub = list(lines, i, m[1].length);
        li.append(sub.node);
        i = sub.i;
        continue;
      }
      if (m && m[1].length >= indent - 1 && m[1].length <= indent + 1) {
        if (/\d/.test(m[2]) !== ordered) break; // a different kind of list starts
        const task = m[3].match(/^\[([ xX])\]\s+(.*)$/);
        li = el("li", task ? "md-task" : "");
        if (task) {
          const box = el("span", "md-box" + (task[1] === " " ? "" : " on"));
          li.append(box, ...inline(task[2]));
        } else li.append(...inline(m[3]));
        root.append(li);
        i++;
        continue;
      }
      // a continuation line of the current item
      if (!m && li && lines[i].trim() && /^\s{2,}/.test(lines[i])) {
        li.append(" ", ...inline(lines[i].trim()));
        i++;
        continue;
      }
      break;
    }
    return { node: root, i };
  }

  function renderMarkdown(src) {
    const lines = String(src || "").replace(/\r\n?/g, "\n").split("\n");
    const out = [];
    let para = [];
    const flush = () => {
      if (!para.length) return;
      const p = el("p");
      para.forEach((l, k) => { if (k) p.append(el("br")); p.append(...inline(l)); });
      out.push(p);
      para = [];
    };
    for (let i = 0; i < lines.length;) {
      const line = lines[i];
      const fence = line.match(/^\s*(```+|~~~+)\s*([\w+#.-]*)\s*$/);
      if (fence) {
        flush();
        const body = [];
        i++;
        while (i < lines.length && !lines[i].trim().startsWith(fence[1])) body.push(lines[i++]);
        i++; // closing fence (or end of a still-streaming block)
        out.push(codeBlock(fence[2], body.join("\n")));
        continue;
      }
      if (!line.trim()) { flush(); i++; continue; }
      const hd = line.match(/^(#{1,4})\s+(.*?)\s*#*$/);
      if (hd) { flush(); out.push(el("h" + Math.min(hd[1].length + 2, 6), "md-h", inline(hd[2]))); i++; continue; }
      if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(line)) { flush(); out.push(el("hr")); i++; continue; }
      if (/^\s*>/.test(line)) {
        flush();
        const q = [];
        while (i < lines.length && /^\s*>/.test(lines[i])) q.push(lines[i++].replace(/^\s*>\s?/, ""));
        out.push(el("blockquote", "", renderMarkdown(q.join("\n"))));
        continue;
      }
      if (LIST.test(line)) {
        flush();
        const r = list(lines, i, line.match(LIST)[1].length);
        out.push(r.node);
        i = r.i;
        continue;
      }
      if (line.includes("|") && i + 1 < lines.length && isSep(lines[i + 1])) {
        flush();
        const head = el("tr", "", cells(line).map(c => el("th", "", inline(c))));
        const body = el("tbody");
        i += 2;
        while (i < lines.length && lines[i].includes("|") && lines[i].trim()) body.append(el("tr", "", cells(lines[i++]).map(c => el("td", "", inline(c)))));
        out.push(el("div", "md-table", el("table", "", el("thead", "", head), body)));
        continue;
      }
      para.push(line.trim());
      i++;
    }
    flush();
    return out;
  }

  window.renderMarkdown = renderMarkdown;
})();
