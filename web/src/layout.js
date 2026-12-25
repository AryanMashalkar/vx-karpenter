// Where things stand. Pure arithmetic, so that any number of nodes and machines keep clear of one another.
export const POINT = [0, 0, -10];
export const HARBOR = [19, 0, 0];

const COLUMNS = [-3.4, 3.4, -10.2, 10.2];
export const restoredSlot = (i) => [COLUMNS[i % 4], 0, 1 + Math.floor(i / 4) * 6.4];
export const serverSlot = (i) => [-18 - Math.floor(i / 5) * 6, 0, -6 + (i % 5) * 6];

// Rings about the harbour, each wider one holding more.
export function machineSlot(i) {
  let ring = 0;
  let size = 8;
  while (i >= size) { i -= size; ring++; size += 6; }
  const r = 3.2 + ring * 2.3;
  const a = (i / size) * Math.PI * 2 + 0.6 + ring * 0.3;
  return [HARBOR[0] + Math.cos(a) * r, 2.1, HARBOR[2] + Math.sin(a) * r];
}

export const serviceSlot = (i, n, front) => [(i - (n - 1) / 2) * 7, 0, front + 9.5];

// A place is a number kept for as long as its holder lives.
export function slots() {
  const held = new Map();
  return {
    take(key) {
      if (held.has(key)) return held.get(key);
      const used = new Set(held.values());
      let i = 0;
      while (used.has(i)) i++;
      held.set(key, i);
      return i;
    },
    free(key) { held.delete(key); },
    clear() { held.clear(); },
  };
}
