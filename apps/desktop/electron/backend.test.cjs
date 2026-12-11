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
    req.respond = (statusCode) => cb({ statusCode, resume() {} });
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
  fake.reqs[1].respond(200); await flush();
  assert.equal(resolved, true);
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
  fake.reqs[1].respond(499); await flush(); assert.equal(resolved, true);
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

test('non-success status retries once per response', async () => {
  const clock = fakeClock(); const fake = fakeRequest();
  const p = waitForBackend({ timeoutMs: 5000, requestFn: fake.requestFn, setTimeoutFn: clock.setTimeout, clearTimeoutFn: clock.clearTimeout, nowFn: clock.now });
  fake.reqs[0].respond(500);
  clock.advance(300); assert.equal(fake.calls.length, 2);
  fake.reqs[1].respond(200); await p;
  clock.advance(5000); assert.equal(fake.calls.length, 2);
});
