import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { parseRecording, indexAt } from '../src/replay.js';
import { compose, beatAt, timerValue, createQueue, recorded } from '../src/film.js';

const sample = parseRecording(readFileSync(new URL('../sample/sample.jsonl', import.meta.url), 'utf8')).entries;

// An invented run shaped like a long real one: many nodes and pods, hours of nothing, odd names.
function stress(n = 12) {
  const at = (ms) => ({ at: 1e12 + ms, src: 'api' });
  const state = { cluster: { namespace: 'vx-demo', deployment: 'work', replicas: 0, maxReplicas: n, virtualNode: 'virtax' }, points: [], nodes: [], claims: [], pods: [], services: [], events: [] };
  const entries = [];
  let t = 0;
  const tell = (gap) => { t += gap; entries.push({ at: t, event: 'state', data: { now: 1e12 + t, state: structuredClone(state) } }); };
  tell(0);
  state.cluster.replicas = n;
  tell(3_600_000);
  for (let i = 0; i < n; i++) state.claims.push({ name: `pool-with-a-rather-long-name-${i}`, node: `ip-10-0-${i}-7.internal`, marks: { created: at(t) } });
  tell(500);
  state.claims.forEach((c, i) => { c.marks.ready = at(t + 4000 + i * 10); state.pods.push({ ns: 'vx-demo', name: `work-${i}`, uid: `u${i}`, node: c.node, phase: 'Running', ready: true, actions: true, machine: false, marks: { created: at(t), running: at(t + 6000 + i) } }); });
  tell(6000);
  tell(7_200_000);
  return entries;
}

test('every entry has a time, in order, and every beat holds the clock', () => {
  for (const entries of [sample, stress()]) {
    const film = compose(entries);
    assert.equal(film.times.length, entries.length);
    film.times.forEach((t, i) => assert.ok(i === 0 || t >= film.times[i - 1], `entry ${i}`));
    film.beats.forEach((b, i) => {
      assert.ok(b.hold >= 2000, `${b.kind} is held`);
      assert.ok(b.caption || b.kind === 'end', `${b.kind} has a caption`);
      if (i) assert.ok(b.at >= film.beats[i - 1].at + film.beats[i - 1].hold, `${b.kind} waits for ${film.beats[i - 1].kind}`);
    });
  }
});

test('long idle stretches are compressed', () => {
  const film = compose(stress());
  assert.ok(film.duration < 90_000, `${film.duration}`);
});

test('the caption and shot at any time come from one beat, so scrubbing cannot leave a stale one', () => {
  const film = compose(sample);
  for (let t = 0; t <= film.duration; t += 137) {
    const b = beatAt(film.beats, t);
    if (!b) continue;
    assert.ok(t >= b.at && t < b.at + b.hold);
  }
  assert.equal(beatAt(film.beats, film.beats[0].at).kind, 'intro');
  assert.equal(beatAt(film.beats, film.duration + 10_000).kind, 'end');
});

test('two nodes restored together share one shot, with a timer each at the measured value', () => {
  const restores = compose(sample).beats.filter((b) => b.kind === 'restore');
  assert.equal(restores.length, 1);
  const [beat] = restores;
  assert.deepEqual(beat.timers.map((t) => [t.name, t.seconds]), [['default-sample1', 7.6], ['default-sample2', 8.5]]);
  for (const t of beat.timers) {
    assert.equal(timerValue(t, 0), 0);
    assert.equal(timerValue(t, beat.hold), t.seconds);
  }
});

test('the picture has what the caption says by the end of its beat', () => {
  const film = compose(sample);
  const beat = film.beats.find((b) => b.kind === 'restore');
  const last = indexAt(film.times, beat.at + beat.hold - 1);
  const state = sample[last].data.state;
  assert.ok(state.claims.every((c) => c.marks.ready), 'both nodes are Ready before the shot ends');
  const machine = film.beats.find((b) => b.kind === 'machine-running');
  assert.ok(sample[indexAt(film.times, machine.at)].data.state.pods.some((p) => p.machine && p.phase === 'Running'));
});

test('output is shown as a card', () => {
  const card = compose(sample).beats.find((b) => b.kind === 'exec').card;
  assert.equal(card.title, 'uname -sr; hostname');
  assert.match(card.text, /vm-sample/);
});

test('the end card holds only numbers from the data', () => {
  const end = compose(sample).beats.at(-1);
  assert.equal(end.kind, 'end');
  assert.deepEqual(end.summary.ready.map((r) => r.seconds), [7.6, 8.5]);
  assert.deepEqual(end.summary.pods.map((r) => r.seconds), [9.8, 10.6]);
  assert.deepEqual(end.summary.machines.map((r) => r.seconds), [3.3]);
  const none = compose(sample.slice(0, 1)).beats.at(-1);
  assert.deepEqual(none.summary, { nodes: [], ready: [], pods: [], machines: [] });
});

test('many nodes at once are one shot and one caption', () => {
  const film = compose(stress(12));
  const restore = film.beats.filter((b) => b.kind === 'restore');
  assert.equal(restore.length, 1);
  assert.equal(restore[0].timers.length, 12);
  assert.ok(restore[0].caption.length < 160, restore[0].caption);
  assert.ok(restore[0].hold < 14_000);
});

test('what the recording holds about a pod can be looked up', () => {
  const r = recorded(sample, 'vx-demo/vm-sample');
  assert.equal(r.exec.length, 1);
  assert.equal(r.logs.length, 1);
  assert.equal(r.deletedAt, null);
  assert.ok(recorded(sample, 'vx-demo/work-sample-a').deletedAt > 0);
});

test('live: beats are played one at a time, each with its own caption, and the queue stays short', () => {
  const q = createQueue();
  assert.equal(q.tick(0), null);
  q.push([{ kind: 'scale', caption: 'a', hold: 3000, weight: 3 }], 0);
  q.push([{ kind: 'gateway', caption: 'b', hold: 2000, weight: 1 }], 0);
  assert.equal(q.tick(10).caption, 'a');
  assert.equal(q.tick(2000).caption, 'a');
  assert.equal(q.tick(3100).caption, 'b');
  assert.equal(q.tick(9000), null);
  for (let i = 0; i < 20; i++) q.push([{ kind: 'x', caption: `${i}`, hold: 2000, weight: 1 }], 9000);
  assert.ok(q.length <= 4);
});

test('a time that is only the API’s, to the second, is said to be about', () => {
  const at = (ms) => ({ at: ms, src: 'api' });
  const state = (running) => ({ cluster: { replicas: 0 }, points: [], nodes: [], claims: [], services: [], events: [],
    pods: [{ ns: 'vx-demo', name: 'vm', uid: 'u', node: 'virtax', phase: running ? 'Running' : 'Pending', actions: true, machine: true, marks: { created: at(0), ...(running ? { running: at(3000) } : {}) } }] });
  const entries = [false, false, true].map((r, i) => ({ at: i * 1000, event: 'state', data: { now: i, state: i ? state(r) : { ...state(r), pods: [] } } }));
  const film = compose(entries);
  assert.match(film.beats.find((b) => b.kind === 'machine-running').caption, /≈ 3\.0 s/);
  assert.equal(film.beats.at(-1).summary.machines[0].src, 'api');
});
