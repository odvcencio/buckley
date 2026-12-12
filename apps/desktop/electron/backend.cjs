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
    maxBodyBytes = 8192,
    requestFn = http.request,
    setTimeoutFn = setTimeout,
    clearTimeoutFn = clearTimeout,
    nowFn = Date.now,
  } = options;
  if (!enabled) return Promise.resolve({ status: 'disabled' });
  const host = hostname === '::' ? '::1' : hostname === '0.0.0.0' ? '127.0.0.1' : String(hostname).replace(/^\[(.*)\]$/, '$1');
  return new Promise((resolve) => {
    const start = nowFn();
    const deadline = start + timeoutMs;
    let settled = false;
    let retryTimer = null;
    let deadlineTimer = null;
    let req = null;
    let sawWrong200 = false;
    const finishDeadline = () => { if (sawWrong200) finish({ status: 'unexpected', statusCode: 200 }, true); else finish({ status: 'timeout' }, true); };
    const drain = (res) => {
      if (res && typeof res.resume === 'function') res.resume();
      else if (res && typeof res.destroy === 'function') res.destroy();
      else if (req && typeof req.destroy === 'function') { try { req.destroy(); } catch {} }
    };
    const clearTimers = () => {
      if (retryTimer !== null) { clearTimeoutFn(retryTimer); retryTimer = null; }
      if (deadlineTimer !== null) { clearTimeoutFn(deadlineTimer); deadlineTimer = null; }
    };
    const finish = (result, destroyPending = false) => {
      if (settled) return;
      settled = true;
      clearTimers();
      const pending = req;
      req = null;
      if (destroyPending && pending && typeof pending.destroy === 'function') {
        try { pending.destroy(); } catch {}
      }
      resolve(result);
    };
    const schedule = () => {
      if (settled) return;
      const remaining = deadline - nowFn();
      if (remaining <= 0) { finishDeadline(); return; }
      if (retryTimer !== null) clearTimeoutFn(retryTimer);
      retryTimer = setTimeoutFn(() => { retryTimer = null; tick(); }, Math.min(retryMs, remaining));
    };
    const tick = () => {
      if (settled) return;
      const remaining = deadline - nowFn();
      if (remaining <= 0) { finishDeadline(); return; }
      sawWrong200 = false;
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
        if (kind === 'unexpected' && res) { finish({ status: 'unexpected', statusCode: res.statusCode }); return; }
        if (kind === 'wrong200') sawWrong200 = true;
        if (nowFn() >= deadline) finishDeadline(); else schedule();
      };
      try {
        currentReq = requestFn({ method: 'GET', hostname: host, port, path: '/healthz', timeout: Math.min(requestTimeoutMs, remaining) }, (res) => {
          const statusCode = res && res.statusCode;
          if (statusCode === 429 || (statusCode >= 500 && statusCode < 600)) {
            drain(res);
            settleAttempt('error');
            return;
          }
          if (statusCode !== 200) {
            drain(res);
            settleAttempt('unexpected', res); return;
          }
          if (!res || typeof res.on !== 'function') { settleAttempt('error'); return; }
          const chunks = [];
          let size = 0;
          res.on('data', (chunk) => {
            if (attemptSettled || settled) return;
            const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk));
            size += buf.length;
            if (size > maxBodyBytes) {
              if (currentReq && typeof currentReq.destroy === 'function') { try { currentReq.destroy(); } catch {} }
              settleAttempt('wrong200');
              return;
            }
            chunks.push(buf);
          });
          res.on('end', () => {
            if (attemptSettled || settled) return;
            let parsed;
            try { parsed = JSON.parse(Buffer.concat(chunks).toString('utf8')); } catch { settleAttempt('wrong200'); return; }
            if (parsed && parsed.status === 'ok') { attemptSettled = true; if (req === currentReq) req = null; finish({ status: 'ready', statusCode: 200 }); }
            else settleAttempt('wrong200');
          });
          res.on('error', () => settleAttempt('error'));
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
    if (timeoutMs <= 0) { finish({ status: 'timeout' }); return; }
    deadlineTimer = setTimeoutFn(() => { deadlineTimer = null; finishDeadline(); }, timeoutMs);
    tick();
  });
}

module.exports = { parseBind, formatHost, normalizeURL, waitForBackend };
