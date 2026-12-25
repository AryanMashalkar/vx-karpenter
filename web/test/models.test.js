import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as make from '../src/models.js';

test('what is removed gives back its geometry and materials, and leaves the shared ones', () => {
  for (const object of [make.node('restored'), make.node('server'), make.lantern(), make.machine(), make.beacon(true)]) {
    const own = new Set();
    const shared = new Set();
    object.traverse((o) => {
      for (const r of [o.geometry, ...[o.material].flat()]) if (r) (r.userData.shared ? shared : own).add(r);
    });
    const gone = new Set();
    let wrongly = 0;
    own.forEach((r) => r.addEventListener('dispose', () => gone.add(r)));
    shared.forEach((r) => r.addEventListener('dispose', () => wrongly++));
    make.dispose(object);
    assert.equal(gone.size, own.size);
    assert.equal(wrongly, 0);
  }
});
