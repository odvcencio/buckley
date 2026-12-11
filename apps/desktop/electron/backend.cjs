const http = require('node:http');

function parseBind(bind) {
  try {
    const parsed = new URL(`http://${bind}`);
    let host = parsed.hostname || '';
    if (host.startsWith('[') && host.endsWith(']')) host = host.slice(1, -1);
    if (host === '0.0.0.0') host = '127.0.0.1';
    if (host === '::') host = '::1';
    return { host, port: parsed.port || '80' };
  } catch {
    return { host: '127.0.0.1', port: '4488' };
  }
}

function formatHost(host) {
  const value = String(host || '');
  const bare = value.startsWith('[') && value.endsWith(']') ? value.slice(1, -1) : value;
  if (bare === '::') return '[::1]';
  if (bare.includes(':')) return `[${bare}]`;
  return bare;
}

function normalizeURL(raw) {
  if (!raw) return raw;
  return /^https?:\/\//i.test(raw) ? raw : `http://${raw}`;
}

function waitForBackend(options = {}) {
  const {
    timeoutMs = 15000,
    retryMs = 300,
    requestTimeoutMs = 1000,
    hostname = '127.0.0.1',
    port = '4488',
    enabled = true,
    requestFn = http.request,
    setTimeoutFn = setTimeout,
    clearTimeoutFn = clearTimeout,
    nowFn = Date.now,
  } = options;
  if (!enabled) return Promise.resolve();
  const host = hostname === '::' ? '::1' : hostname === '0.0.0.0' ? '127.0.0.1' : String(hostname).replace(/^\[(.*)\]$/, '$1');
  return new Promise((resolve) => {
    const start = nowFn();
    const deadline = start + timeoutMs;
    let settled = false;
    let retryTimer = null;
    let deadlineTimer = null;
    let req = null;
    const clearTimers = () => {
      if (retryTimer !== null) { clearTimeoutFn(retryTimer); retryTimer = null; }
      if (deadlineTimer !== null) { clearTimeoutFn(deadlineTimer); deadlineTimer = null; }
    };
    const finish = (destroyPending = false) => {
      if (settled) return;
      settled = true;
      clearTimers();
      const pending = req;
      req = null;
      if (destroyPending && pending && typeof pending.destroy === 'function') {
        try { pending.destroy(); } catch {}
      }
      resolve();
    };
    const schedule = () => {
      if (settled) return;
      const remaining = deadline - nowFn();
      if (remaining <= 0) { finish(true); return; }
      if (retryTimer !== null) clearTimeoutFn(retryTimer);
      retryTimer = setTimeoutFn(() => { retryTimer = null; tick(); }, Math.min(retryMs, remaining));
    };
    const tick = () => {
      if (settled) return;
      const remaining = deadline - nowFn();
      if (remaining <= 0) { finish(true); return; }
      let attemptSettled = false;
      let currentReq;
      const settleAttempt = (kind, res) => {
        if (attemptSettled || settled) return;
        attemptSettled = true;
        if (req === currentReq) req = null;
        if (kind === 'timeout' && currentReq && typeof currentReq.destroy === 'function') {
          try { currentReq.destroy(); } catch {}
        }
        if (settled) return;
        if (kind === 'response' && res && res.statusCode && res.statusCode >= 200 && res.statusCode < 500) { finish(); return; }
        if (nowFn() >= deadline) finish(); else schedule();
      };
      try {
        currentReq = requestFn({ method: 'GET', hostname: host, port, path: '/healthz', timeout: Math.min(requestTimeoutMs, remaining) }, (res) => {
          if (res && typeof res.resume === 'function') res.resume();
          settleAttempt('response', res);
        });
      } catch {
        currentReq = null;
        settleAttempt('error');
        return;
      }
      req = currentReq;
      currentReq.on('error', () => settleAttempt('error'));
      currentReq.on('timeout', () => settleAttempt('timeout'));
      currentReq.end();
    };
    if (timeoutMs <= 0) { finish(); return; }
    deadlineTimer = setTimeoutFn(() => { deadlineTimer = null; finish(true); }, timeoutMs);
    tick();
  });
}

module.exports = { parseBind, formatHost, normalizeURL, waitForBackend };
