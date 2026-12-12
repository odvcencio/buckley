const test = require('node:test');
const assert = require('node:assert/strict');
const { EventEmitter } = require('node:events');
const { parseBind, formatHost, normalizeURL, waitForBackend } = require('./backend.cjs');

function fakeClock() {
  let now = 0; let seq = 1; const timers = new Map();
  return {
    now: () => now,
    setTimeout: (fn, ms) => { const id = seq++; timers.set(id, { at: now + ms, fn }); return id; },
    clearTimeout: (id) => { timers.delete(id); },
    pending: () => timers.size,
    advance: (ms) => {
      const target = now + ms;
      for (;;) {
        let next = null;
        for (const [id, t] of timers) if (t.at <= target && (!next || t.at < next.t.at)) next = { id, t };
        if (!next) break;
        timers.delete(next.id); now = next.t.at; next.t.fn();
      }
      now = target;
    },
  };
}

function fakeRequest() {
  const calls = [];
  const reqs = [];
  const requestFn = (opts, cb) => {
    calls.push(opts);
    const req = new EventEmitter();
    req.destroyed = false;
    req.destroy = () => { req.destroyed = true; req.emit('error', new Error('destroyed')); };
    req.end = () => {};
    req.respond = (statusCode, body = '') => {
      const res = new EventEmitter();
      res.statusCode = statusCode;
      res.resumed = false;
      res.resume = () => { res.resumed = true; };
      req.lastRes = res;
      cb(res);
      if (body) res.emit('data', Buffer.from(body));
      res.emit('end');
    };
    req.respondHung = (statusCode, body = '') => {
      const res = new EventEmitter();
      res.statusCode = statusCode;
      res.resume = () => { res.resumed = true; };
      req.lastRes = res;
      cb(res);
      if (body) res.emit('data', Buffer.from(body));
    };
    reqs.push(req);
    return req;
  };
  return { calls, reqs, requestFn };
}

async function flush() { await Promise.resolve(); await Promise.resolve(); }

test('parseBind IPv6 wildcard and formatting', () => {
  assert.deepEqual(parseBind('[::]:4488'), { host: '::1', port: '4488' });
  assert.deepEqual(parseBind('0.0.0.0:4488'), { host: '127.0.0.1', port: '4488' });
  assert.equal(formatHost('::1'), '[::1]');
  assert.equal(formatHost('[::1]'), '[::1]');
  assert.equal(formatHost('::'), '[::1]');
  assert.equal(normalizeURL('http://[::]:4488/'), 'http://[::]:4488/');
  assert.equal(normalizeURL('[::1]:4488/foo'), 'http://[::1]:4488/foo');
  assert.equal(normalizeURL('example.com:4488/custom/?a=1#frag'), 'http://example.com:4488/custom/?a=1#frag');
  assert.equal(normalizeURL('https://example.com/custom/'), 'https://example.com/custom/');
});

test('timeout then error schedules exactly one retry and success stops polling', async () => {
  const clock = fakeClock(); const fake = fakeRequest(); let resolved = false;
  const p = waitForBackend({ timeoutMs: 5000, retryMs: 300, hostname: '::', port: '4488', requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  p.then(() => { resolved = true; });
  assert.equal(fake.calls.length, 1);
  assert.equal(fake.calls[0].hostname, '::1');
  fake.reqs[0].emit('timeout');
  assert.equal(fake.reqs[0].destroyed, true);
  assert.equal(fake.calls.length, 1);
  clock.advance(299); assert.equal(fake.calls.length, 1);
  clock.advance(1); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(200, '{"status":"ok"}'); await flush();
  assert.equal(resolved, true);
  assert.deepEqual(await p, { status: 'ready', statusCode: 200 });
  clock.advance(10000);
  assert.equal(fake.calls.length, 2);
  assert.equal(clock.pending(), 0);
  await p;
});

test('error then success stops polling', async () => {
  const clock = fakeClock(); const fake = fakeRequest(); let resolved = false;
  const p = waitForBackend({ timeoutMs: 5000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  p.then(() => { resolved = true; });
  fake.reqs[0].emit('error', new Error('nope'));
  clock.advance(300); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(404); await flush(); assert.equal(resolved, true); assert.equal(fake.reqs[1].lastRes.resumed, true);
  assert.deepEqual(await p, { status: 'unexpected', statusCode: 404 });
  clock.advance(10000); assert.equal(fake.calls.length, 2); assert.equal(clock.pending(), 0);
  await p;
});

test('deadline destroys pending request and stops work', async () => {
  const clock = fakeClock(); const fake = fakeRequest(); let resolved = false;
  const p = waitForBackend({ timeoutMs: 1000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  p.then(() => { resolved = true; });
  assert.equal(fake.calls[0].timeout, 1000);
  clock.advance(999); assert.equal(resolved, false); assert.equal(fake.reqs[0].destroyed, false);
  clock.advance(1); await flush();
  assert.equal(resolved, true); assert.equal(fake.reqs[0].destroyed, true);
  clock.advance(10000); assert.equal(fake.calls.length, 1); assert.equal(clock.pending(), 0);
  await p;
});

test('429, bad JSON and oversized bodies retry until valid ok', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 10000, maxBodyBytes: 16, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respond(429);
  clock.advance(300); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(200, 'not json');
  clock.advance(300); assert.equal(fake.calls.length, 3);
  fake.reqs[2].respond(200, '{"status":"ok","pad":"0123456789"}');
  assert.equal(fake.reqs[2].destroyed, true);
  clock.advance(300); assert.equal(fake.calls.length, 4);
  fake.reqs[3].respond(200, '{"status":"ok"}');
  assert.deepEqual(await p, { status: 'ready', statusCode: 200 });
});

test('hung body is cut off by overall deadline', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 1000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respondHung(200, '{"status":"ok"');
  clock.advance(1000);
  assert.deepEqual(await p, { status: 'timeout' });
  assert.equal(fake.reqs[0].destroyed, true);
  assert.equal(clock.pending(), 0);
});

test('invalid JSON 200 retries until deadline then unexpected 200, hung body after wrong 200 is timeout', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 600, retryMs: 300, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respond(200, 'not json');
  clock.advance(300); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(200, '{"status":"no"}');
  clock.advance(300);
  assert.deepEqual(await p, { status: 'unexpected', statusCode: 200 });
  assert.equal(clock.pending(), 0);
  const clock2 = fakeClock(); const fake2 = fakeRequest();
  const p2 = waitForBackend({ timeoutMs: 1000, retryMs: 300, requestFn: fake2.requestFn, setTimeoutFn: clock2.setTimeout, clearTimeoutFn: clock2.clearTimeout, nowFn: clock2.now });
  fake2.reqs[0].respond(200, 'not json');
  clock2.advance(300); assert.equal(fake2.calls.length, 2);
  fake2.reqs[1].respondHung(200, '{"status":"ok"');
  clock2.advance(700);
  assert.deepEqual(await p2, { status: 'timeout' });
  assert.equal(clock2.pending(), 0);
});

test('valid fake 200 ready resolves ready', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 5000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respond(200, '{"status":"ok"}');
  assert.deepEqual(await p, { status: 'ready', statusCode: 200 });
  assert.equal(fake.calls.length, 1);
  assert.equal(clock.pending(), 0);
});

test('disabled backend resolves without requests', async () => {
  const fake = fakeRequest();
  assert.deepEqual(await waitForBackend({ enabled: false, requestFn: fake.requestFn }), { status: 'disabled' });
  assert.equal(fake.calls.length, 0);
});

test('non-success status retries once per response', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 5000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respond(500);
  clock.advance(300); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(200, '{"status":"ok"}'); assert.deepEqual(await p, { status: 'ready', statusCode: 200 });
  clock.advance(5000); assert.equal(fake.calls.length, 2);
});
