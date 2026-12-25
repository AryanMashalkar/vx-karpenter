import { test } from 'node:test';
import assert from 'node:assert/strict';
import { morph } from '../src/dom.js';

// Just enough of an element to see that what is there is kept.
class El {
  constructor(tag, attrs = {}, ...kids) { this.nodeName = tag.toUpperCase(); this.nodeType = 1; this.a = new Map(Object.entries(attrs)); this.childNodes = []; kids.forEach((k) => this.appendChild(typeof k === 'string' ? new Text(k) : k)); }
  get attributes() { return [...this.a].map(([name, value]) => ({ name, value })); }
  getAttribute(k) { return this.a.get(k) ?? null; }
  setAttribute(k, v) { this.a.set(k, v); }
  removeAttribute(k) { this.a.delete(k); }
  hasAttribute(k) { return this.a.has(k); }
  appendChild(n) { return this.insertBefore(n, null); }
  insertBefore(n, ref) { n.parentNode?.removeChild(n); const i = ref ? this.childNodes.indexOf(ref) : this.childNodes.length; this.childNodes.splice(i, 0, n); n.parentNode = this; return n; }
  removeChild(n) { this.childNodes.splice(this.childNodes.indexOf(n), 1); n.parentNode = null; return n; }
  get textContent() { return this.childNodes.map((c) => c.textContent).join(''); }
}
class Text { constructor(t) { this.nodeType = 3; this.nodeName = '#text'; this.nodeValue = t; } get textContent() { return this.nodeValue; } }

test('an update keeps the elements that are still wanted, so a press on one is not lost', () => {
  const root = new El('div', {}, new El('button', { 'data-id': 'a' }, 'one'), new El('button', { 'data-id': 'b' }, 'two'));
  const [a, b] = root.childNodes;
  morph(root, [new El('button', { 'data-id': 'z' }, 'new'), new El('button', { 'data-id': 'a', class: 'x' }, 'uno'), new El('button', { 'data-id': 'b' }, 'two')]);
  assert.equal(root.childNodes[1], a);
  assert.equal(root.childNodes[2], b);
  assert.equal(a.textContent, 'uno');
  assert.equal(a.getAttribute('class'), 'x');
  morph(root, [new El('button', { 'data-id': 'b' }, 'two')]);
  assert.deepEqual(root.childNodes, [b]);
});
