// What the page says of the recorded real run.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { parseRecording, indexAt } from '../src/replay.js';
import { compose, timerValue } from '../src/film.js';
import { createModel, apply, tone, podState, describe, phases } from '../src/reducer.js';

const run = parseRecording(readFileSync(new URL('../recording/run-2026-12-25.jsonl', import.meta.url), 'utf8')).entries;
const film = compose(run);
const beat = film.beats.find((b) => b.kind === 'restore');

test('Node Ready and NodeClaim Ready are two different times, each told as what it is', () => {
  const { summary } = film.beats.at(-1);
  assert.deepEqual(summary.nodes.map((r) => r.seconds), [13.7, 13.7]);
  assert.deepEqual(summary.ready.map((r) => r.seconds), [14.6, 16.7]);
  assert.deepEqual(beat.timers.map((t) => t.node.seconds), [13.7, 13.7]);
  assert.match(describe({ type: 'node-ready', name: 'a', seconds: 2 }), /NodeClaim a is Ready/);
});

test('timers count one clock: while both run they show the same elapsed time, and each stops at its own value', () => {
  const [a, b] = beat.timers;
  for (let age = 0; age <= beat.hold; age += 100) {
    const [x, y] = [timerValue(a, age), timerValue(b, age)];
    if (x < a.seconds) assert.equal(x, y, `${age}`);
  }
  assert.equal(timerValue(a, beat.hold), 14.6);
  assert.equal(timerValue(b, beat.hold), 16.7);
});

test('the picture is told a NodeClaim is Ready no sooner than its timer says so', () => {
  for (const t of beat.timers) {
    let age = 0;
    while (timerValue(t, age) < t.seconds) age += 10;
    const at = film.times.findIndex((_, i) => run[i].data.state?.claims.find((c) => c.name === t.name)?.marks.ready);
    assert.ok(Math.abs(film.times[at] - (beat.at + age)) < 150, `${t.name}: ${film.times[at] - beat.at} against ${age}`);
  }
});

test('the command and the logs are shown after the machine is said to be Running', () => {
  const kinds = film.beats.map((b) => b.kind);
  const running = kinds.indexOf('machine-running');
  assert.ok(running >= 0 && kinds.indexOf('exec') > running && kinds.indexOf('logs') > kinds.indexOf('exec'), kinds.join(' '));
});

test('the clearing up is one short shot, and the film is under a minute', () => {
  const kinds = film.beats.map((b) => b.kind);
  assert.deepEqual(kinds.slice(kinds.indexOf('logs') + 1), ['node-gone', 'end']);
  const gone = film.beats.at(-2);
  assert.equal(gone.caption, 'Clearing up: the demo is scaled to 0, 3 pods are deleted and 2 nodes are removed.');
  assert.ok(film.duration <= 57_000, `${film.duration}`);
  film.times.forEach((t, i) => assert.ok(t <= film.duration && (i === 0 || t >= film.times[i - 1])));
  const last = run[indexAt(film.times, film.beats.at(-1).at)].data.state;
  assert.equal(last.claims.length, 0, 'the picture has them gone when the end comes');
});

test('pods have friendly names on screen', () => {
  const words = film.beats.map((b) => `${b.caption} ${b.card?.title ?? ''}`).join(' ');
  assert.doesNotMatch(words, /7fff954c6d|vm-be9dae/);
  assert.match(words, /work pod 1 and work pod 2/);
  assert.match(words, /machine pod 1/);
});

test('a pod that is being deleted is not shown as failed', () => {
  const model = createModel();
  let seen = 0;
  for (const e of run) {
    apply(model, e);
    for (const p of model.state?.pods ?? []) {
      if (!p.deleting) continue;
      seen++;
      assert.equal(tone(p), 'quiet');
      assert.equal(podState(p), 'deleting');
    }
  }
  assert.ok(seen > 0);
  assert.equal(tone({ phase: 'Failed' }), 'bad');
});

test('the board gives the same times as the timers', () => {
  const model = createModel();
  const times = {};
  for (const e of run) {
    apply(model, e);
    for (const row of model.rows.values()) for (const p of phases(row)) (times[row.name] ??= {})[p.key] = p.after;
  }
  for (const t of beat.timers) assert.deepEqual([times[t.name].node, times[t.name].ready], [t.node.seconds, t.seconds]);
});
