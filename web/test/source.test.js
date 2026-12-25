import { test } from 'node:test';
import assert from 'node:assert/strict';
import { live } from '../src/source.js';

const tick = () => new Promise((r) => setImmediate(r));
function fake() {
  const timers = [];
  return {
    timers,
    setTimeout: (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; },
    clearTimeout: (t) => { const i = timers.indexOf(t); if (i >= 0) timers.splice(i, 1); },
  };
}

test('a stream that goes quiet is dropped and asked for again', async () => {
  const clock = fake();
  const status = [];
  let calls = 0;
  const fetch = async (_, { signal }) => {
    calls++;
    return { ok: true, status: 200, body: new ReadableStream({ start(c) { signal.addEventListener('abort', () => c.error(new Error('aborted'))); c.enqueue(new TextEncoder().encode(': vx-console\n\n')); } }) };
  };
  live('t', () => {}, (s) => status.push(s), { fetch, ...clock });
  for (let i = 0; i < 10; i++) await tick();
  const watchdog = clock.timers.find((t) => t.ms >= 30_000);
  assert.ok(watchdog, 'there is a watchdog');
  watchdog.fn();
  for (let i = 0; i < 10; i++) await tick();
  assert.deepEqual(status, ['open', 'lost']);
  clock.timers.find((t) => t.ms < 30_000).fn();
  await tick();
  assert.equal(calls, 2);
});

test('a refusal is said, with the reason, and not retried in silence', async () => {
  const clock = fake();
  const status = [];
  const fetch = async () => ({ ok: false, status: 403, statusText: 'Forbidden', json: async () => ({ error: 'this console is not served under that name' }) });
  live('t', () => {}, (s, why) => status.push([s, why]), { fetch, ...clock });
  for (let i = 0; i < 10; i++) await tick();
  assert.deepEqual(status, [['refused', 'this console is not served under that name']]);
  assert.equal(clock.timers.length, 0);
});
