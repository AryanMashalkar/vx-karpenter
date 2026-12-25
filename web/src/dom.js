// Elements made from data. Text is only ever set as text: names, events and command output come from the cluster.
export function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...children.flat().filter((c) => c !== null && c !== undefined && c !== false));
  return el;
}

export const $ = (selector) => document.querySelector(selector);

const key = (n) => (n.nodeType === 1 ? n.getAttribute('data-id') : null);

function patch(old, next) {
  if (old.nodeType !== 1) {
    if (old.nodeValue !== next.nodeValue) old.nodeValue = next.nodeValue;
    return;
  }
  for (const { name } of [...old.attributes]) if (!next.hasAttribute(name)) old.removeAttribute(name);
  for (const { name, value } of [...next.attributes]) if (old.getAttribute(name) !== value) old.setAttribute(name, value);
  morph(old, [...next.childNodes]);
}

// morph makes the element's children look like the ones given, keeping those it already has: one with the same
// data-id, or else one of the same kind. What is under the pointer or has the keyboard stays the same element, so a
// press is not lost to an update. Listeners belong on the parent.
export function morph(parent, children) {
  const keyed = new Map();
  const plain = [];
  for (const n of parent.childNodes) {
    if (key(n)) keyed.set(key(n), n);
    else plain.push(n);
  }
  const result = children.map((next) => {
    let old;
    if (key(next)) old = keyed.get(key(next));
    else {
      const i = plain.findIndex((n) => n.nodeName === next.nodeName);
      if (i >= 0) [old] = plain.splice(i, 1);
    }
    if (!old || old.nodeName !== next.nodeName) return next;
    keyed.delete(key(next));
    patch(old, next);
    return old;
  });
  const wanted = new Set(result);
  for (const n of [...parent.childNodes]) if (!wanted.has(n)) parent.removeChild(n);
  result.forEach((n, i) => { if (parent.childNodes[i] !== n) parent.insertBefore(n, parent.childNodes[i] ?? null); });
}

export function replace(parent, ...children) {
  morph(parent, children.flat().filter(Boolean));
}
