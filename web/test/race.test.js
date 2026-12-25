import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { parseAi, parseResults } from '../src/race-data.js';
import { acts, frameAt, measured, cubes, CUBE, FAST, NEAR, INTRO } from '../src/race-story.js';
import { raceData, AI_RESULTS, RESULTS } from '../race-data.mjs';

const text = readFileSync(new URL(`../../${RESULTS}`, import.meta.url), 'utf8');
const data = raceData();
const aiText = readFileSync(new URL(`../../${AI_RESULTS}`, import.meta.url), 'utf8');

test('the committed data is what the results file says, and no older', () => {
  const committed = JSON.parse(readFileSync(new URL('../src/race-data.json', import.meta.url), 'utf8'));
  assert.deepEqual(committed, data);
});

test('every number is parsed from the line that says it', () => {
  assert.equal(data.run, '51784570124');
  assert.equal(data.date, '25 December 2026');
  assert.deepEqual(data.single, { cold: { median: 56.82, runs: 3 }, forked: { median: 1.72, runs: 3 } });
  assert.deepEqual(data.warm, { replicas: 4, seconds: 2.8, mib: 58, mibEach: 14 });
  assert.deepEqual(data.cold, { replicas: 4, seconds: 221.42, mib: 1537, mibEach: 384 });
  assert.deepEqual(data.sleep, { after: 20, answered: 1.03, next: 0.01, running: 309 });
  assert.deepEqual(data.awake, { median: 0, requests: 5 });
  assert.equal(parseResults(text.replace('221.42', '199.5')).cold.seconds, 199.5);
});

test('the AI server’s numbers are parsed from its own results file', () => {
  assert.deepEqual(data.ai, { source: AI_RESULTS, run: '51812761646', date: '25 December 2026', cold: { median: 249.79, runs: 3 }, forked: { median: 10.17, runs: 3 } });
  assert.equal(parseAi(aiText.replace('median 249.79', 'median 200.5')).cold.median, 200.5);
  assert.throws(() => parseAi(aiText.replace(/^ai, .*forked: median.*$/m, '')), /forked AI server first answered/);
  assert.throws(() => parseAi(aiText.replace(/^ai first answer: PASSED$/m, '')), /did not pass/);
});

test('a results file that lacks a line, or did not pass, is refused', () => {
  assert.throws(() => parseResults(text.replace(/^cold burst: host.*$/m, '')), /what the cold burst took/);
  assert.throws(() => parseResults(text.replace(/^single replica, forked.*$/m, '')), /one replica took forked/);
  assert.throws(() => parseResults(text.replace(/^PASSED$/m, 'FAILED: no')), /did not pass/);
});

test('the public application is told only when all of it is there and passed', () => {
  assert.deepEqual(data.petclinic, { cold: 37.81, forked: 2.72, vets: 6 });
  const f = frameAt(data, acts(data).app.coldReady + 0.1);
  assert.deepEqual([f.act, f.forked.seconds, f.cold.seconds], ['app', 2.72, 37.81]);
  assert.match(f.note, /same list of 6 vets/);
  for (const bad of [text.replace(/^petclinic: cold.*$/m, ''), `${text}REAL APP FAILED\n`]) {
    const d = parseResults(bad);
    assert.equal(d.petclinic, undefined);
    assert.equal(acts(d).app, undefined);
  }
});

test('it opens on the AI server, its fork answering in real time; then the demo app alone, then several', () => {
  const a = acts(data);
  const opening = frameAt(data, INTRO + 1);
  assert.deepEqual([opening.act, opening.replicas, opening.speed], ['ai', 1, 1]);
  assert.match(opening.note, /Median of 3/);
  const answered = frameAt(data, a.ai.scale + data.ai.forked.median + 0.01);
  assert.deepEqual([answered.forked.ready, answered.cold.ready, answered.speed], [true, false, 1]);
  assert.match(answered.caption, /Forked: answered/);
  const end = frameAt(data, a.ai.coldReady + 0.1);
  assert.deepEqual([end.forked.seconds, end.cold.seconds], [10.17, 249.79]);
  const first = frameAt(data, a.race.scale + 1);
  assert.deepEqual([first.act, first.replicas], ['race', 1]);
  assert.match(first.note, /One replica alone\. Median of 3/);
  const second = frameAt(data, a.burst.scale + 1);
  assert.deepEqual([second.act, second.replicas], ['burst', 4]);
  assert.match(second.note, /Four CPU-bound warm-ups sharing one server/);
});

test('each clock is real time at first, then as many times faster as it says, and ends on the measured value', () => {
  const a = acts(data);
  for (const r of [a.ai, a.race, a.burst]) {
    assert.equal(measured(r, r.start), 0);
    assert.equal(measured(r, r.scale + 1), 1);
    assert.ok(Math.abs(measured(r, r.fast + 1) - (r.near + FAST)) < 1e-9);
    assert.equal(r.near, r === a.ai ? 11 : NEAR);
    assert.equal(measured(r, r.coldReady), r.cold);
    assert.equal(frameAt(data, r.scale + 1).speed, 1);
    assert.equal(frameAt(data, r.coldReady + 0.1).speed, null);
  }
  assert.equal(frameAt(data, a.burst.fast + 1).speed, FAST);
});

test('no replica is Ready before its measured time, and each clock stops there', () => {
  const a = acts(data);
  for (let t = 0; t < a.sleep; t += 0.05) {
    if (frameAt(data, t).act === 'memory') continue;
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
  const f = frameAt(data, a.app.start - 0.01);
  assert.deepEqual([f.cold.mib, f.forked.mib], [1537, 58]);
  assert.match(f.caption, /after the restore, while idle.*27× less/);
  assert.match(f.note, /Excluding the point/);
  for (const mib of [58, 1537, 40]) {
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
  assert.match(done.note, /took under 0\.01 s/);
});

test('the race is about a minute and ends on forking, holding there', () => {
  for (const d of [data, { ...parseResults(`${text}REAL APP FAILED\n`), ai: data.ai }]) {
    const { duration } = acts(d);
    assert.ok(duration > 45 && duration < 65, `${duration}`);
    const end = frameAt(d, duration);
    assert.deepEqual([end.act, end.done], ['sleep', true]);
  }
});
