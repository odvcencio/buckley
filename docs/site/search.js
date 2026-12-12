(function () {
  "use strict";
  var openBtn = document.getElementById("open-search");
  var dialog = document.getElementById("doc-search");
  var closeBtn = document.getElementById("close-search");
  var input = document.getElementById("query");
  var status = document.getElementById("search-status");
  var list = document.getElementById("matches");
  if (!openBtn || !dialog || !closeBtn || !input || !status || !list) return;
  var entries = [];
  var loadState = "idle";
  var prefix = openBtn.dataset.prefix || "";
  function loadIndex() {
    if (loadState === "ready" || loadState === "loading") return;
    loadState = "loading";
    status.textContent = "Loading search index\u2026";
    var script = document.createElement("script");
    script.src = prefix + "search-index.js";
    script.async = true;
    script.onload = function () {
      entries = Array.isArray(window.buckleyIndex) ? window.buckleyIndex : [];
      loadState = "ready";
      render();
    };
    script.onerror = function () {
      loadState = "error";
      status.textContent = "Search failed to load. Reopen search to retry.";
      if (script.parentNode) script.parentNode.removeChild(script);
    };
    (document.head || document.documentElement).appendChild(script);
  }
  function ensureLoaded() { loadIndex(); }

  function isField(el) {
    if (!el) return false;
    var tag = el.tagName || "";
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }
  function open() {
    ensureLoaded();
    if (dialog.open) { input.focus(); return; }
    if (typeof dialog.showModal === "function") dialog.showModal();
    else dialog.setAttribute("open", "");
    input.focus();
    input.select();
  }
  function close() {
    if (dialog.open) dialog.close();
  }
  function resolveUrl(url) {
    var u = String(url || "");
    if (!u || u.charAt(0) === "/" || u.charAt(0) === "#" || /^[a-z][a-z0-9+.-]*:/i.test(u)) return u;
    return prefix + u;
  }
  function snippetFor(entry, terms, phrase) {
    var text = String(entry.text || "");
    var lower = text.toLowerCase();
    var pos = phrase ? lower.indexOf(phrase) : -1;
    if (pos < 0) {
      var best = -1;
      terms.forEach(function (t) {
        var i = lower.indexOf(t);
        if (i >= 0 && (best < 0 || i < best)) best = i;
      });
      pos = best;
    }
    if (pos < 0) return text.slice(0, 180) + (text.length > 180 ? "\u2026" : "");
    var start = Math.max(0, pos - 70);
    var end = Math.min(text.length, pos + 140);
    return (start > 0 ? "\u2026" : "") + text.slice(start, end) + (end < text.length ? "\u2026" : "");
  }
  function render() {
    while (list.firstChild) list.removeChild(list.firstChild);
    var query = input.value.trim();
    var terms = query.toLowerCase().split(/\s+/).filter(Boolean);
    if (!terms.length) {
      if (loadState === "loading") status.textContent = "Loading search index\u2026";
      else if (loadState === "error") status.textContent = "Search failed to load. Reopen search to retry.";
      else status.textContent = "Type to search the documentation.";
      return;
    }
    if (loadState === "loading") { status.textContent = "Loading search index\u2026"; return; }
    if (loadState !== "ready") { ensureLoaded(); status.textContent = loadState === "error" ? status.textContent : "Loading search index\u2026"; return; }
    var phrase = terms.join(" ");
    var scored = [];
    entries.forEach(function (entry) {
      if (!entry || typeof entry.url !== "string") return;
      var title = String(entry.title || "").toLowerCase();
      var page = String(entry.page || "").toLowerCase();
      var text = String(entry.text || "").toLowerCase();
      var hay = title + "\n" + page + "\n" + text;
      for (var i = 0; i < terms.length; i++) if (hay.indexOf(terms[i]) < 0) return;
      var score = 0;
      if (title.indexOf(phrase) >= 0) score += 20;
      if (page.indexOf(phrase) >= 0) score += 8;
      if (text.indexOf(phrase) >= 0) score += text.indexOf(phrase) < 100 ? 8 : 5;
      terms.forEach(function (t) {
        if (title.indexOf(t) >= 0) score += 6;
        if (page.indexOf(t) >= 0) score += 2;
        if (text.indexOf(t) >= 0) score += 1;
        var n = 0, idx = 0;
        while ((idx = text.indexOf(t, idx)) >= 0) { n++; idx += t.length; if (n >= 5) break; }
        score += Math.min(n, 5) * 0.1;
      });
      scored.push({ entry: entry, score: score });
    });
    scored.sort(function (a, b) { return b.score - a.score; });
    var top = scored.slice(0, 10);
    if (!top.length) {
      status.textContent = "No results found.";
      return;
    }
    status.textContent = top.length + (top.length === 1 ? " result" : " results");
    top.forEach(function (r) {
      var entry = r.entry;
      var li = document.createElement("li");
      var a = document.createElement("a");
      a.href = resolveUrl(entry.url);
      var titleEl = document.createElement("strong");
      titleEl.className = "search-result-title";
      titleEl.textContent = String(entry.title || entry.url);
      var pageEl = document.createElement("span");
      pageEl.className = "search-result-page";
      pageEl.textContent = String(entry.page || "");
      var snip = document.createElement("span");
      snip.className = "search-result-snippet";
      snip.textContent = snippetFor(entry, terms, phrase);
      a.appendChild(titleEl);
      if (pageEl.textContent) a.appendChild(pageEl);
      a.appendChild(snip);
      li.appendChild(a);
      list.appendChild(li);
    });
  }
  openBtn.addEventListener("click", open);
  closeBtn.addEventListener("click", close);
  input.addEventListener("focus", ensureLoaded);
  input.addEventListener("input", function () { ensureLoaded(); render(); });
  list.addEventListener("click", function (e) {
    if (e.target && e.target.closest && e.target.closest("a")) close();
  });
  dialog.addEventListener("keydown", function (e) {
    var links = Array.prototype.slice.call(list.querySelectorAll("a"));
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      var items = [input].concat(links);
      var i = items.indexOf(document.activeElement);
      if (i < 0) i = 0;
      var next = e.key === "ArrowDown" ? (i + 1) % items.length : (i - 1 + items.length) % items.length;
      items[next].focus();
    } else if (e.key === "Enter" && document.activeElement === input) {
      var first = list.querySelector("a");
      if (first) { e.preventDefault(); close(); first.click(); }
    }
  });
  document.addEventListener("keydown", function (e) {
    if ((e.ctrlKey || e.metaKey) && String(e.key).toLowerCase() === "k") {
      e.preventDefault(); open(); return;
    }
    if (e.key === "/" && !dialog.open && !isField(e.target)) {
      e.preventDefault(); open();
    }
  });
  render();
})();
