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
  assert.equal(data.run, '51770502005');
  assert.equal(data.coldStart, 55.51);
  assert.deepEqual(data.forkedReady, [1.61, 1.63, 1.96]);
  assert.deepEqual(data.warm, { replicas: 4, seconds: 2.24, mib: 71, mibEach: 18 });
  assert.deepEqual(data.cold, { replicas: 4, seconds: 220.69, mib: 1542, mibEach: 386 });
  assert.deepEqual(data.sleep, { after: 20, answered: 1.08, next: 1.04, running: 316 });
  assert.equal(parseResults(text.replace('220.69', '199.5')).cold.seconds, 199.5);
});

test('a results file that lacks a line, or did not pass, is refused', () => {
  assert.throws(() => parseResults(text.replace(/^cold burst: host.*$/m, '')), /what the cold burst took/);
  assert.throws(() => parseResults(text.replace(/^PASSED$/m, 'FAILED: no')), /did not pass/);
});

test('the clock is real time at first, then as many times faster as it says, and ends on the measured value', () => {
  const a = acts(data);
  assert.equal(measured(data, 0), 0);
  assert.equal(measured(data, a.scale + 1), 1);
  assert.ok(Math.abs(measured(data, a.fast + 1) - (NEAR + FAST)) < 1e-9);
  assert.equal(measured(data, a.coldReady), data.cold.seconds);
  assert.equal(frameAt(data, INTRO + 1).speed, 1);
  assert.equal(frameAt(data, a.fast + 1).speed, FAST);
  assert.equal(frameAt(data, a.coldReady + 0.1).speed, null);
});

test('no replica is Ready before its measured time, and each clock stops there', () => {
  const a = acts(data);
  for (let t = 0; t < a.memory; t += 0.05) {
    const f = frameAt(data, t);
    for (const [lane, seconds] of [[f.forked, data.warm.seconds], [f.cold, data.cold.seconds]]) {
      assert.ok(lane.seconds <= seconds);
      assert.equal(lane.ready, lane.seconds === seconds, `${t}`);
    }
  }
  const end = frameAt(data, a.memory - 0.01);
  assert.deepEqual([end.forked.seconds, end.cold.seconds], [2.24, 220.69]);
});

test('memory counts up to the measured amounts, and the cubes add up to them', () => {
  const a = acts(data);
  const f = frameAt(data, a.sleep - 0.01);
  assert.deepEqual([f.cold.mib, f.forked.mib], [1542, 71]);
  assert.match(f.caption, /22× less/);
  for (const mib of [71, 1542, 40]) {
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

test('the race is about 25 seconds, and what follows it is called another run', () => {
  assert.ok(acts(data).duration > 22 && acts(data).duration < 27, `${acts(data).duration}`);
  const next = acts(data, { next: true });
  assert.equal(frameAt(data, next.duration, { next: true }).act, 'next');
  assert.equal(frameAt(data, next.duration).act, 'sleep');
  assert.ok(frameAt(data, next.duration, { next: true }).done);
});

// What e2e/fork.sh prints from now on, over the results that are there.
const newer = text
  .replace(/^the point was removed.*$/m, (line) => `${line}
single replica, cold: median 54.2 s, range 53.9 to 55.51 s over 3 runs (55.51 53.9 54.2)
single replica, forked: median 1.7 s, range 1.6 to 1.9 s over 3 runs (1.6 1.7 1.9)
point cost: host disk used grew by 900 MiB, memory available fell by 12 MiB`)
  .replace(/^request to the sleeping/m, 'awake: median 0.03 s, range 0.02 to 0.05 s over 5 requests, answered by sleepy-1\nrequest to the sleeping')
  .replace(/answered in 1\.08 s:/, 'answered in 1.08 s by sleepy-1:')
  .replace(/^the next request answered in 1\.04 s$/m, 'the next request answered in 1.04 s by sleepy-1')
  + 'petclinic: cold replica Ready after 41 s\nREAL APP FAILED: no\n';

test('the newer lines are read, and the older results still are without them', () => {
  assert.equal(data.single, undefined);
  const d = parseResults(newer);
  assert.deepEqual(d.single, { cold: { median: 54.2, min: 53.9, max: 55.51, runs: 3 }, forked: { median: 1.7, min: 1.6, max: 1.9, runs: 3 } });
  assert.deepEqual(d.awake, { median: 0.03, min: 0.02, max: 0.05, requests: 5 });
  assert.equal(d.sleep.answered, 1.08);
  assert.equal(parseResults(newer.replace('running 316ms', 'running 1.25s')).sleep.running, 1250);
});

test('one replica alone is told beside the burst, and the memory as read idle, without the point', () => {
  const a = acts(data);
  assert.match(frameAt(data, INTRO + 1).note, /One cold start alone took 55\.51 s; .* 1\.61 to 1\.96 s\./);
  assert.match(frameAt(parseResults(newer), INTRO + 1).note, /median of 3\): cold 54\.2 s, forked 1\.7 s/);
  const f = frameAt(data, a.sleep - 0.01);
  assert.match(f.caption, /after the restore, while idle/);
  assert.match(f.note, /Excluding the point/);
});
