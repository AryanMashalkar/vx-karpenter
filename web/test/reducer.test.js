import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createModel, apply, phases, describe } from '../src/reducer.js';
import { parseRecording, schedule, indexAt } from '../src/replay.js';

const base = () => ({
  cluster: { namespace: 'vx-demo', deployment: 'work', replicas: 0, maxReplicas: 4, virtualNode: 'virtax' },
  points: [{ class: 'default', point: 'pnt_1', network: 'n', ready: true }],
  nodes: [{ name: 'server', kind: 'server', ready: true, marks: {} }],
  claims: [], pods: [], services: [], events: [],
});
const msg = (now, change) => { const state = base(); change?.(state); return { event: 'state', data: { now, state } }; };
const mark = (at) => ({ at, src: 'seen' });
const claim = (marks, extra) => ({ name: 'work-a', node: 'work-a', marks: Object.fromEntries(Object.entries(marks).map(([k, v]) => [k, mark(v)])), ...extra });
const pod = (marks, extra) => ({ ns: 'vx-demo', name: 'p', uid: 'u1', node: 'work-a', phase: 'Pending', actions: true, machine: false,
  marks: Object.fromEntries(Object.entries(marks).map(([k, v]) => [k, mark(v)])), ...extra });
const types = (h) => h.map((x) => x.type);

test('the first state sets the scene and announces nothing', () => {
  const m = createModel();
  assert.deepEqual(apply(m, msg(1000, (s) => { s.claims = [claim({ created: 0, ready: 900 })]; })), []);
  assert.equal(m.rows.get('work-a').ready.at, 900);
});

test('a restore is announced step by step, each once, with its time from the claim', () => {
  const m = createModel();
  apply(m, msg(0));
  assert.deepEqual(types(apply(m, msg(1000, (s) => { s.cluster.replicas = 2; }))), ['scale']);
  assert.deepEqual(types(apply(m, msg(1500, (s) => { s.cluster.replicas = 2; s.claims = [claim({ created: 1500 })]; }))), ['restore']);
  const ready = (s) => { s.cluster.replicas = 2; s.claims = [claim({ created: 1500, launched: 2500, registered: 5000, ready: 6400 })]; };
  const h = apply(m, msg(6400, ready));
  assert.deepEqual(types(h), ['launched', 'registered', 'node-ready']);
  assert.equal(h[2].seconds, 4.9);
  assert.match(describe(h[2]), /work-a.*Ready.*4\.9 s/);
  assert.deepEqual(apply(m, msg(6500, ready)), []);
});

test('the first pod to run on a restored node completes its row', () => {
  const m = createModel();
  apply(m, msg(0));
  apply(m, msg(1000, (s) => { s.claims = [claim({ created: 1000, launched: 2000, registered: 3000, ready: 4000 })]; s.pods = [pod({ created: 500 })]; }));
  const h = apply(m, msg(7000, (s) => {
    s.claims = [claim({ created: 1000, launched: 2000, registered: 3000, ready: 4000 })];
    s.pods = [pod({ created: 500, running: 7000 }, { phase: 'Running' })];
  }));
  assert.deepEqual(types(h), ['pod-running']);
  assert.equal(h[0].seconds, 6.5);
  const p = phases(m.rows.get('work-a'));
  assert.deepEqual(p.map((x) => [x.key, x.seconds]), [['launch', 1], ['register', 1], ['ready', 1], ['pod', 3]]);
});

test('a phase with no time for it is left out, not guessed', () => {
  assert.deepEqual(phases({ created: mark(0), ready: mark(3000) }).map((x) => [x.key, x.seconds]), [['ready', 3]]);
  assert.deepEqual(phases({ created: mark(0) }), []);
});

test('removal is announced once, when deletion starts or the object is gone', () => {
  const m = createModel();
  apply(m, msg(0, (s) => { s.claims = [claim({ created: 0 })]; s.pods = [pod({ created: 0 })]; }));
  assert.deepEqual(types(apply(m, msg(1, (s) => { s.claims = [claim({ created: 0 }, { deleting: true })]; }))), ['node-gone', 'pod-gone']);
  assert.deepEqual(apply(m, msg(2)), []);
  assert.ok(m.rows.get('work-a').gone);
});

test('system pods are not news', () => {
  const m = createModel();
  apply(m, msg(0));
  assert.deepEqual(apply(m, msg(1, (s) => { s.pods = [pod({ created: 1 }, { ns: 'kube-system', actions: false })]; })), []);
});

test('actions are kept, newest last, and announced', () => {
  const m = createModel();
  const h = apply(m, { event: 'action', data: { kind: 'exec', pod: 'vx-demo/p', command: 'uname', output: 'Linux', code: 0, at: 5 } });
  assert.deepEqual(types(h), ['action']);
  assert.equal(m.actions[0].output, 'Linux');
});

test('a recording is read, and refused when it is not one', () => {
  const r = parseRecording('{"format":"vx-console-recording","version":1,"sample":true}\n{"at":0,"event":"state","data":{}}\n\n');
  assert.equal(r.header.sample, true);
  assert.equal(r.entries.length, 1);
  assert.throws(() => parseRecording('{"format":"other"}'), /not a vx-console recording/);
  assert.throws(() => parseRecording(''), /empty/);
});

test('playback shortens long waits and keeps the order', () => {
  const times = schedule([{ at: 0 }, { at: 1000 }, { at: 61000 }, { at: 61500 }], 3000);
  assert.deepEqual(times, [0, 1000, 4000, 4500]);
  assert.equal(indexAt(times, -1), -1);
  assert.equal(indexAt(times, 1000), 1);
  assert.equal(indexAt(times, 3999), 1);
  assert.equal(indexAt(times, 99999), 3);
});
