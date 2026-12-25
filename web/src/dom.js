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

// replace swaps the element's children, keeping the keyboard's place on the one with the same data-id.
export function replace(parent, ...children) {
  const held = parent.contains(document.activeElement) ? document.activeElement.dataset.id : null;
  parent.replaceChildren(...children.flat().filter(Boolean));
  if (held) [...parent.querySelectorAll('[data-id]')].find((e) => e.dataset.id === held)?.focus({ preventScroll: true });
}
