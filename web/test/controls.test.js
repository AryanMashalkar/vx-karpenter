import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createScaler, createArm, createQuality } from '../src/controls.js';

test('two presses of + before the cluster answers ask for two more', () => {
  const asked = [];
  const scale = createScaler((n) => asked.push(n));
  const cluster = { replicas: 0, maxReplicas: 4 };
  scale.by(cluster, 1);
  scale.by(cluster, 1);
  assert.deepEqual(asked, [1, 2]);
  scale.seen({ replicas: 2 });
  scale.by({ replicas: 2, maxReplicas: 4 }, -1);
  assert.deepEqual(asked, [1, 2, 1]);
  scale.failed();
  scale.by({ replicas: 2, maxReplicas: 4 }, 1);
  assert.deepEqual(asked, [1, 2, 1, 3]);
});

test('the delete button stays armed for a few seconds and for one pod only', () => {
  const arm = createArm(4000);
  assert.equal(arm.press('a', 0), false);
  assert.equal(arm.press('a', 1000), true);
  assert.equal(arm.press('a', 2000), false);
  assert.equal(arm.press('a', 7000), false, 'it had expired');
  assert.equal(arm.press('b', 7100), false, 'another pod');
  assert.equal(arm.armed('b', 7200), true);
  assert.equal(arm.armed('b', 12000), false);
});

test('quality gives way in steps, the sky and ice last, and not during the tour', () => {
  const q = createQuality();
  const run = (seconds, tour = false) => { let l; for (let i = 0; i < seconds * 10; i++) l = q.step(0.1, tour); return l; };
  assert.equal(run(1).ratio, 1.5);
  const first = run(4);
  assert.ok(first.ratio < 1.5 && first.mirror > 0 && first.bloom);
  const last = run(60);
  assert.equal(last.mirror, 0);
  assert.equal(run(1, true).ratio, 1.5);
});
