(function () {
  "use strict";

  var LIVE_REGIONS = [
    "mc-transcript",
    "mc-evidence",
    "mc-reviews",
    "mc-sidebar-workspaces",
    "mc-sidebar-agents",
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
      return;
    }
    if (hasFocusedControlInside(current)) {
      return;
    }
    if (current.innerHTML === incoming.innerHTML) {
      return;
    }

    var transcriptEl = id === "mc-transcript" ? current.querySelector(".transcript") : null;
    var savedScrollTop = 0;
    var wasAtBottom = true;
    if (transcriptEl) {
      savedScrollTop = transcriptEl.scrollTop;
      wasAtBottom = transcriptEl.scrollHeight - transcriptEl.scrollTop - transcriptEl.clientHeight < 24;
    }

    current.innerHTML = incoming.innerHTML;

    if (id === "mc-transcript") {
      var updatedTranscript = current.querySelector(".transcript");
      if (updatedTranscript) {
        updatedTranscript.scrollTop = wasAtBottom ? updatedTranscript.scrollHeight : savedScrollTop;
      }
    }
  }

  function startLiveRefresh() {
    var shell = document.querySelector("main.app-shell[data-live-refresh='true']");
    if (!shell || typeof window.fetch !== "function" || typeof window.DOMParser !== "function") {
      return;
    }

    var interval = parseInt(shell.getAttribute("data-refresh-interval") || "5000", 10);
    if (!Number.isFinite(interval) || interval < 1500) {
      interval = 5000;
    }

    var inFlight = false;
    var timer = null;

    function schedule() {
      if (timer !== null) {
        window.clearTimeout(timer);
      }
      timer = window.setTimeout(poll, interval);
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
      window.fetch(window.location.href, {
        method: "GET",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "X-Buckley-Partial": "1" },
      }).then(function (resp) {
        if (!resp.ok) {
          return null;
        }
        return resp.text();
      }).then(function (html) {
        if (!html) {
          return;
        }
        var doc = new window.DOMParser().parseFromString(html, "text/html");
        for (var i = 0; i < LIVE_REGIONS.length; i++) {
          swapRegion(LIVE_REGIONS[i], doc);
        }
        var nextShell = doc.querySelector("main.app-shell");
        if (nextShell && nextShell.getAttribute("data-live-refresh") !== "true") {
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

    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible" && shell.getAttribute("data-live-refresh") === "true") {
        poll();
      }
    });

    schedule();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", startLiveRefresh);
  } else {
    startLiveRefresh();
  }
})();
