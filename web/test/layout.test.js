import { test } from 'node:test';
import assert from 'node:assert/strict';
import { POINT, HARBOR, restoredSlot, serverSlot, machineSlot, serviceSlot, slots } from '../src/layout.js';

const far = (a, b) => Math.hypot(a[0] - b[0], a[2] - b[2]);

test('however many nodes there are, none stands on another, on the point or in the harbour', () => {
  const all = [...Array(40).keys()].map(restoredSlot).concat([...Array(14).keys()].map(serverSlot));
  all.forEach((a, i) => {
    assert.ok(far(a, POINT) > 8, `${i} is on the point: ${a}`);
    assert.ok(far(a, HARBOR) > 7, `${i} is in the harbour: ${a}`);
    all.slice(i + 1).forEach((b) => assert.ok(far(a, b) >= 5.5, `${a} and ${b}`));
  });
});

test('pod machines have a place each', () => {
  const at = [...Array(30).keys()].map(machineSlot);
  at.forEach((a, i) => at.slice(i + 1).forEach((b) => assert.ok(far(a, b) > 1.8, `${a} ${b}`)));
});

test('services stand in front of the frontmost node', () => {
  assert.ok(serviceSlot(0, 3, restoredSlot(17)[2])[2] > restoredSlot(17)[2] + 4);
});

test('a place is kept while its node lives and given again when it is gone', () => {
  const s = slots();
  assert.equal(s.take('a'), 0);
  assert.equal(s.take('b'), 1);
  assert.equal(s.take('a'), 0);
  s.free('a');
  assert.equal(s.take('c'), 0);
});
