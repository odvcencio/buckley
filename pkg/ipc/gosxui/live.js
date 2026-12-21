(function () {
  "use strict";

  var LIVE_REGIONS = [
    "mc-transcript",
    "mc-evidence",
    "mc-reviews",
    "mc-swarms",
    "mc-eusocia",
    "mc-agents",
    "mc-arbiter",
    "mc-sidebar-workspaces",
    "mc-sidebar-agents",
    "mc-sidebar-system",
  ];

  function hasActiveSelection() {
    if (!window.getSelection) {
      return false;
    }
    var sel = window.getSelection();
    return Boolean(sel && sel.toString().length > 0);
  }

  function hasFocusedControlInside(el) {
    var active = document.activeElement;
    if (!active || !el) {
      return false;
    }
    return el.contains(active) && (
      active.tagName === "INPUT" ||
      active.tagName === "TEXTAREA" ||
      active.tagName === "SELECT" ||
      active.tagName === "BUTTON" ||
      active.isContentEditable
    );
  }

  function swapRegion(id, nextDoc) {
    var current = document.getElementById(id);
    var incoming = nextDoc.getElementById(id);
    if (!current || !incoming) {
      return true;
    }
    if (hasFocusedControlInside(current)) {
      return false;
    }
    if (current.innerHTML === incoming.innerHTML) {
      return true;
    }

    var transcriptEl = id === "mc-transcript" ? current.querySelector(".transcript") : null;
    if (transcriptEl && transcriptEl.scrollHeight - transcriptEl.scrollTop - transcriptEl.clientHeight >= 24) {
      return false;
    }

    current.innerHTML = incoming.innerHTML;

    if (id === "mc-transcript") {
      var updatedTranscript = current.querySelector(".transcript");
      if (updatedTranscript) {
        updatedTranscript.scrollTop = updatedTranscript.scrollHeight;
      }
    }
    return true;
  }

  function startLiveRefresh() {
    var shell = document.querySelector("main.app-shell[data-live-refresh='true']");
    if (!shell || typeof window.fetch !== "function" || typeof window.DOMParser !== "function") {
      return;
    }

    var baseInterval = parseInt(shell.getAttribute("data-refresh-interval") || "5000", 10);
    if (!Number.isFinite(baseInterval) || baseInterval < 1500) {
      baseInterval = 5000;
    }

    var transcript = document.querySelector("#mc-transcript .transcript");
    if (transcript) {
      transcript.scrollTop = transcript.scrollHeight;
    }
    var inFlight = false;
    var timer = null;
    var sseTimer = null;
    var sseConnected = false;
    var currentETag = "";

    function currentInterval() {
      return sseConnected ? 15000 : baseInterval;
    }

    function schedule(delay) {
      if (timer !== null) {
        window.clearTimeout(timer);
      }
      timer = window.setTimeout(poll, typeof delay === "number" ? delay : currentInterval());
    }

    function poll() {
      if (inFlight) {
        schedule();
        return;
      }
      if (document.visibilityState === "hidden" || hasActiveSelection()) {
        schedule();
        return;
      }
      inFlight = true;
      var headers = { "X-Buckley-Partial": "1" };
      if (currentETag) {
        headers["If-None-Match"] = currentETag;
      }
      var respETag = "";
      window.fetch(window.location.href, {
        method: "GET",
        credentials: "same-origin",
        cache: "no-store",
        headers: headers,
      }).then(function (resp) {
        if (resp.status === 304) {
          return null;
        }
        if (!resp.ok) {
          return null;
        }
        respETag = resp.headers.get("ETag") || "";
        return resp.text();
      }).then(function (html) {
        if (!html) {
          return;
        }
        if (document.visibilityState === "hidden" || hasActiveSelection()) {
          return;
        }
        var doc = new window.DOMParser().parseFromString(html, "text/html");
        var skipped = false;
        for (var i = 0; i < LIVE_REGIONS.length; i++) {
          if (document.visibilityState === "hidden" || hasActiveSelection()) {
            skipped = true;
            break;
          }
          if (!swapRegion(LIVE_REGIONS[i], doc)) {
            skipped = true;
          }
        }
        if (!skipped && document.visibilityState !== "hidden" && !hasActiveSelection()) {
          currentETag = respETag;
        }
        var nextShell = doc.querySelector("main.app-shell");
        if (!skipped && nextShell && nextShell.getAttribute("data-live-refresh") !== "true") {
          shell.setAttribute("data-live-refresh", "false");
          return;
        }
      }).catch(function () {
        // Ignore transient network errors and retry on next interval.
      }).finally(function () {
        inFlight = false;
        if (shell.getAttribute("data-live-refresh") === "true") {
          schedule();
        }
      });
    }

    if (typeof window.EventSource === "function") {
      try {
        var es = new window.EventSource("/api/ui/events", { withCredentials: true });
        es.onopen = function () {
          sseConnected = true;
          schedule(currentInterval());
        };
        es.addEventListener("refresh", function () {
          if (sseTimer !== null) {
            window.clearTimeout(sseTimer);
          }
          sseTimer = window.setTimeout(function () {
            sseTimer = null;
            poll();
          }, 250);
        });
        es.onerror = function () {
          sseConnected = false;
        };
        window.addEventListener("beforeunload", function () {
          es.close();
        });
      } catch (_e) {
        sseConnected = false;
      }
    }

    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible" && shell.getAttribute("data-live-refresh") === "true") {
        poll();
      }
    });

    schedule();
  }

  function utf8ToBase64(text) {
    if (typeof window.TextEncoder === "function") {
      var bytes = new window.TextEncoder().encode(text);
      var bin = "";
      for (var i = 0; i < bytes.length; i++) {
        bin += String.fromCharCode(bytes[i]);
      }
      return window.btoa(bin);
    }
    return window.btoa(unescape(encodeURIComponent(text)));
  }

  function base64ToUtf8(b64) {
    var bin = window.atob(b64);
    if (typeof window.TextDecoder === "function") {
      var bytes = new Uint8Array(bin.length);
      for (var i = 0; i < bin.length; i++) {
        bytes[i] = bin.charCodeAt(i);
      }
      return new window.TextDecoder("utf-8", { fatal: false }).decode(bytes);
    }
    return decodeURIComponent(escape(bin));
  }

  function initTerminalPane() {
    var root = document.querySelector("[data-term-root='1']");
    if (!root) {
      return;
    }
    var sessionSel = root.querySelector("[data-term-session='1']");
    var modeSel = root.querySelector("[data-term-mode='1']");
    var btnConnect = root.querySelector("[data-term-connect='1']");
    var btnDisconnect = root.querySelector("[data-term-disconnect='1']");
    var btnClear = root.querySelector("[data-term-clear='1']");
    var statusEl = root.querySelector("[data-term-status='1']");
    var viewport = root.querySelector("[data-term-viewport='1']");
    var form = root.querySelector("[data-term-form='1']");
    var input = root.querySelector("[data-term-input='1']");
    var csrf = root.getAttribute("data-csrf") || "";
    var tokenUrl = root.getAttribute("data-token-url") || "/__actions/pty-token";

    var ws = null;
    var activeStyle = "";
    var bufferLen = 0;
    var MAX_TERM_CHARS = 120000;

    function setStatus(text) {
      if (statusEl) {
        statusEl.textContent = text;
      }
    }

    function setConnected(connected) {
      if (btnConnect) {
        btnConnect.disabled = connected;
      }
      if (btnDisconnect) {
        btnDisconnect.disabled = !connected;
      }
    }

    function clearViewport() {
      if (!viewport) {
        return;
      }
      while (viewport.firstChild) {
        viewport.removeChild(viewport.firstChild);
      }
      activeStyle = "";
      bufferLen = 0;
    }

    function appendStyledText(text) {
      if (!viewport || !text) {
        return;
      }
      var clean = text.replace(/\r\n/g, "\n").replace(/\r/g, "");
      if (!clean) {
        return;
      }
      var span = document.createElement("span");
      if (activeStyle) {
        span.className = activeStyle;
      }
      span.textContent = clean;
      viewport.appendChild(span);
      bufferLen += clean.length;
      while (bufferLen > MAX_TERM_CHARS && viewport.firstChild) {
        bufferLen -= (viewport.firstChild.textContent || "").length;
        viewport.removeChild(viewport.firstChild);
      }
      viewport.scrollTop = viewport.scrollHeight;
    }

    function applySGR(codeStr) {
      if (!codeStr || codeStr === "0") {
        activeStyle = "";
        return;
      }
      var parts = codeStr.split(";");
      var classes = [];
      for (var i = 0; i < parts.length; i++) {
        var n = parseInt(parts[i], 10);
        if (n === 0) {
          classes = [];
        } else if (n === 1) {
          classes.push("ansi-bold");
        } else if (n === 31 || n === 91) {
          classes.push("ansi-red");
        } else if (n === 32 || n === 92) {
          classes.push("ansi-green");
        } else if (n === 33 || n === 93) {
          classes.push("ansi-yellow");
        } else if (n === 34 || n === 94) {
          classes.push("ansi-blue");
        } else if (n === 36 || n === 96) {
          classes.push("ansi-cyan");
        }
      }
      activeStyle = classes.join(" ");
    }

    function renderANSI(chunk) {
      var re = /\x1b\[([0-9;?]*)([A-Za-z])/g;
      var last = 0;
      var m;
      while ((m = re.exec(chunk)) !== null) {
        if (m.index > last) {
          appendStyledText(chunk.slice(last, m.index));
        }
        if (m[2] === "m") {
          applySGR(m[1]);
        } else if (m[2] === "J" && (m[1] === "2" || m[1] === "3")) {
          clearViewport();
        }
        last = re.lastIndex;
      }
      if (last < chunk.length) {
        appendStyledText(chunk.slice(last));
      }
    }

    function sendInput(text) {
      if (!ws || ws.readyState !== window.WebSocket.OPEN) {
        return;
      }
      ws.send(JSON.stringify({ type: "input", data: utf8ToBase64(text) }));
    }

    function estimateGrid() {
      if (!viewport) {
        return { rows: 30, cols: 100 };
      }
      var cols = Math.max(40, Math.floor((viewport.clientWidth - 20) / 7.8));
      var rows = Math.max(12, Math.floor((viewport.clientHeight - 16) / 17));
      return { rows: rows, cols: cols };
    }

    function sendResize() {
      if (!ws || ws.readyState !== window.WebSocket.OPEN) {
        return;
      }
      var g = estimateGrid();
      ws.send(JSON.stringify({ type: "resize", rows: g.rows, cols: g.cols }));
    }

    function disconnect() {
      if (ws) {
        try {
          ws.send(JSON.stringify({ type: "close" }));
        } catch (_e) {}
        ws.close();
        ws = null;
      }
      setConnected(false);
    }

    function connect() {
      disconnect();
      var sessionId = sessionSel ? sessionSel.value : "";
      if (!sessionId) {
        setStatus("Select a session first.");
        return;
      }
      var selectedOpt = sessionSel && sessionSel.selectedOptions ? sessionSel.selectedOptions[0] : null;
      var cwd = (selectedOpt && selectedOpt.getAttribute("data-cwd")) || root.getAttribute("data-cwd") || ".";
      var mode = modeSel ? modeSel.value : "shell";
      var g = estimateGrid();
      setStatus("Requesting PTY session token…");

      var body = new window.URLSearchParams();
      body.set("_csrf", csrf);
      body.set("session_id", sessionId);

      window.fetch(tokenUrl, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: body.toString(),
      }).then(function (resp) {
        if (!resp.ok) {
          throw new Error("token request denied (" + resp.status + ")");
        }
        return resp.json();
      }).then(function (payload) {
        var proto = window.location.protocol === "https:" ? "wss://" : "ws://";
        var qs = new window.URLSearchParams();
        qs.set("sessionId", sessionId);
        qs.set("cwd", cwd);
        qs.set("rows", String(g.rows));
        qs.set("cols", String(g.cols));
        if (mode === "tui") {
          qs.set("cmd", "buckley attach " + sessionId + " --tui");
        }
        clearViewport();
        ws = new window.WebSocket(proto + window.location.host + "/ws/pty?" + qs.toString());
        setStatus("Connecting to /ws/pty…");
        ws.onopen = function () {
          ws.send(JSON.stringify({ type: "auth", data: payload.token }));
          setConnected(true);
          setStatus("Connected (" + mode + ") · session " + sessionId);
          if (viewport) {
            viewport.focus();
          }
          sendResize();
        };
        ws.onmessage = function (ev) {
          try {
            var msg = JSON.parse(ev.data);
            if (msg.type === "data" && msg.data) {
              renderANSI(base64ToUtf8(msg.data));
            } else if (msg.type === "exit") {
              setStatus("Session exited (code " + msg.data + ").");
              setConnected(false);
            } else if (msg.type === "error") {
              setStatus("PTY error: " + msg.data);
            }
          } catch (_e) {}
        };
        ws.onerror = function () {
          setStatus("WebSocket error on /ws/pty.");
          setConnected(false);
        };
        ws.onclose = function () {
          setConnected(false);
          if (statusEl && statusEl.textContent.indexOf("Connected") === 0) {
            setStatus("Disconnected.");
          }
        };
      }).catch(function (err) {
        setStatus("Failed to connect: " + (err && err.message ? err.message : "unknown error"));
        setConnected(false);
      });
    }

    if (btnConnect) {
      btnConnect.addEventListener("click", connect);
    }
    if (btnDisconnect) {
      btnDisconnect.addEventListener("click", function () {
        disconnect();
        setStatus("Disconnected.");
      });
    }
    if (btnClear) {
      btnClear.addEventListener("click", clearViewport);
    }
    if (form && input) {
      form.addEventListener("submit", function (ev) {
        ev.preventDefault();
        sendInput(input.value + "\n");
        input.value = "";
      });
    }
    if (viewport) {
      viewport.addEventListener("keydown", function (ev) {
        if (!ws || ws.readyState !== window.WebSocket.OPEN) {
          return;
        }
        if (ev.key === "Enter") {
          sendInput("\r");
          ev.preventDefault();
        } else if (ev.key === "Backspace") {
          sendInput("\x7f");
          ev.preventDefault();
        } else if (ev.key === "Tab") {
          sendInput("\t");
          ev.preventDefault();
        } else if (ev.key === "Escape") {
          sendInput("\x1b");
          ev.preventDefault();
        } else if (ev.key === "ArrowUp") {
          sendInput("\x1b[A");
          ev.preventDefault();
        } else if (ev.key === "ArrowDown") {
          sendInput("\x1b[B");
          ev.preventDefault();
        } else if (ev.key === "ArrowRight") {
          sendInput("\x1b[C");
          ev.preventDefault();
        } else if (ev.key === "ArrowLeft") {
          sendInput("\x1b[D");
          ev.preventDefault();
        } else if (ev.ctrlKey && ev.key.length === 1) {
          var code = ev.key.toLowerCase().charCodeAt(0) - 96;
          if (code >= 1 && code <= 26) {
            sendInput(String.fromCharCode(code));
            ev.preventDefault();
          }
        } else if (!ev.ctrlKey && !ev.metaKey && !ev.altKey && ev.key.length === 1) {
          sendInput(ev.key);
          ev.preventDefault();
        }
      });
    }
    window.addEventListener("resize", sendResize);
    window.addEventListener("beforeunload", disconnect);
  }

  var THEME_KEY = "buckley-mc-theme";

  function preferredTheme() {
    try {
      var saved = window.localStorage && window.localStorage.getItem(THEME_KEY);
      if (saved === "light" || saved === "dark") {
        return saved;
      }
    } catch (_e) {}
    return "light";
  }

  function applyTheme(theme) {
    var next = theme === "dark" ? "dark" : "light";
    document.documentElement.setAttribute("data-theme", next);
    var btns = document.querySelectorAll("[data-theme-toggle]");
    for (var i = 0; i < btns.length; i++) {
      btns[i].textContent = next === "dark" ? "Braun Light" : "Avionics Dark";
      btns[i].setAttribute("aria-pressed", next === "dark" ? "true" : "false");
    }
  }

  function initThemeToggle() {
    applyTheme(preferredTheme());
    document.addEventListener("click", function (ev) {
      var target = ev.target && ev.target.closest ? ev.target.closest("[data-theme-toggle]") : null;
      if (!target) {
        return;
      }
      var cur = document.documentElement.getAttribute("data-theme") === "dark" ? "dark" : "light";
      var next = cur === "dark" ? "light" : "dark";
      applyTheme(next);
      try {
        if (window.localStorage) {
          window.localStorage.setItem(THEME_KEY, next);
        }
      } catch (_e) {}
    });
  }

  applyTheme(preferredTheme());

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () {
      initThemeToggle();
      initTerminalPane();
      startLiveRefresh();
    });
  } else {
    initThemeToggle();
    initTerminalPane();
    startLiveRefresh();
  }
})();
