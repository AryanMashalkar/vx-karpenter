import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { parseResults } from '../src/race-data.js';
import { acts, frameAt, measured, cubes, CUBE, FAST, NEAR, INTRO } from '../src/race-story.js';
import { raceData, RESULTS } from '../race-data.mjs';

const text = readFileSync(new URL(`../../${RESULTS}`, import.meta.url), 'utf8');
const data = raceData();

test('the committed data is what the results file says, and no older', () => {
  const committed = JSON.parse(readFileSync(new URL('../src/race-data.json', import.meta.url), 'utf8'));
  assert.deepEqual(committed, data);
});

test('every number is parsed from the line that says it', () => {
  assert.equal(data.run, '51779916678');
  assert.equal(data.date, '25 December 2026');
  assert.deepEqual(data.single, { cold: { median: 55.58, runs: 3 }, forked: { median: 1.65, runs: 3 } });
  assert.deepEqual(data.warm, { replicas: 4, seconds: 3.12, mib: 79, mibEach: 20 });
  assert.deepEqual(data.cold, { replicas: 4, seconds: 219.47, mib: 1550, mibEach: 387 });
  assert.deepEqual(data.sleep, { after: 20, answered: 1.06, next: 0.01, running: 352 });
  assert.deepEqual(data.awake, { median: 0.01, requests: 5 });
  assert.equal(parseResults(text.replace('219.47', '199.5')).cold.seconds, 199.5);
});

test('a results file that lacks a line, or did not pass, is refused', () => {
  assert.throws(() => parseResults(text.replace(/^cold burst: host.*$/m, '')), /what the cold burst took/);
  assert.throws(() => parseResults(text.replace(/^single replica, forked.*$/m, '')), /one replica took forked/);
  assert.throws(() => parseResults(text.replace(/^PASSED$/m, 'FAILED: no')), /did not pass/);
});

// The public application's lines, as they are when its part of the script passes.
const passed = text.replace(/^FAILED: petclinic.*\nREAL APP FAILED.*$/m,
  'petclinic: petclinic-a and petclinic-b give the same list of 6 vets\nreal app: PASSED');

test('the public application is told only when all of it is there and passed', () => {
  // The committed run timed it, but its comparison failed: nothing of it is shown.
  assert.match(text, /^petclinic: forked replica Ready after/m);
  assert.equal(data.petclinic, undefined);
  assert.equal(acts(data).app, undefined);
  assert.deepEqual(parseResults(passed).petclinic, { cold: 37.52, forked: 2.14, vets: 6 });
  assert.equal(parseResults(passed.replace(/^petclinic: cold.*$/m, '')).petclinic, undefined);
  const d = parseResults(passed);
  const f = frameAt(d, acts(d).app.coldReady + 0.1);
  assert.deepEqual([f.act, f.forked.seconds, f.cold.seconds], ['app', 2.14, 37.52]);
  assert.match(f.note, /same list of 6 vets/);
});

test('it opens on one replica against one, and the several come second, as warm-ups sharing a server', () => {
  const a = acts(data);
  const first = frameAt(data, INTRO + 1);
  assert.deepEqual([first.act, first.replicas], ['race', 1]);
  assert.match(first.note, /One replica alone\. Median of 3/);
  const second = frameAt(data, a.burst.scale + 1);
  assert.deepEqual([second.act, second.replicas], ['burst', 4]);
  assert.match(second.note, /Four CPU-bound warm-ups sharing one server/);
});

test('each clock is real time at first, then as many times faster as it says, and ends on the measured value', () => {
  const a = acts(data);
  for (const r of [a.race, a.burst]) {
    assert.equal(measured(r, r.start), 0);
    assert.equal(measured(r, r.scale + 1), 1);
    assert.ok(Math.abs(measured(r, r.fast + 1) - (NEAR + FAST)) < 1e-9);
    assert.equal(measured(r, r.coldReady), r.cold);
    assert.equal(frameAt(data, r.scale + 1).speed, 1);
    assert.equal(frameAt(data, r.coldReady + 0.1).speed, null);
  }
  assert.equal(frameAt(data, a.burst.fast + 1).speed, FAST);
});

test('no replica is Ready before its measured time, and each clock stops there', () => {
  const a = acts(data);
  for (let t = 0; t < a.memory; t += 0.05) {
    const f = frameAt(data, t);
    const r = a[f.act];
    for (const [lane, seconds] of [[f.forked, r.forked], [f.cold, r.cold]]) {
      assert.ok(lane.seconds <= seconds);
      assert.equal(lane.ready, lane.seconds === seconds, `${t}`);
    }
  }
});

test('memory counts up to the measured amounts, and the cubes add up to them', () => {
  const a = acts(data);
  const f = frameAt(data, a.sleep - 0.01);
  assert.deepEqual([f.cold.mib, f.forked.mib], [1550, 79]);
  assert.match(f.caption, /after the restore, while idle.*20× less/);
  assert.match(f.note, /Excluding the point/);
  for (const mib of [79, 1550, 40]) {
    const { whole, part } = cubes(mib);
    assert.ok(Math.abs((whole + part) * CUBE - mib) < 1e-9);
  }
  assert.equal(cubes(40).count, 4);
});

test('the sleeping pod answers after the measured time, on a real-time clock', () => {
  const a = acts(data);
  assert.equal(frameAt(data, a.request - 0.1).sent, false);
  const half = frameAt(data, a.request + 0.5);
  assert.ok(half.sent && !half.answered && Math.abs(half.seconds - 0.5) < 1e-9 && half.speed === 1);
  const done = frameAt(data, a.answered + 0.01);
  assert.deepEqual([done.answered, done.seconds], [true, data.sleep.answered]);
});

test('the race is under a minute and ends on forking, holding there', () => {
  for (const d of [data, parseResults(passed)]) {
    const { duration } = acts(d);
    assert.ok(duration > 25 && duration < 45, `${duration}`);
    const end = frameAt(d, duration);
    assert.deepEqual([end.act, end.done], ['sleep', true]);
  }
});
