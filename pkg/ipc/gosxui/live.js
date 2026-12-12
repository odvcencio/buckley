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
      // Keep the reader's window stable until they scroll back to the latest message.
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

    var interval = parseInt(shell.getAttribute("data-refresh-interval") || "5000", 10);
    if (!Number.isFinite(interval) || interval < 1500) {
      interval = 5000;
    }

    var transcript = document.querySelector("#mc-transcript .transcript");
    if (transcript) {
      transcript.scrollTop = transcript.scrollHeight;
    }
    var inFlight = false;
    var timer = null;
    var currentETag = "";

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
