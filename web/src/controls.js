// What a press means, and how much the machine can draw. Nothing here touches the page.

// createScaler counts presses from what was last asked for, not from what the cluster has yet answered.
export function createScaler(ask, patience = 5000) {
  let wanted = null;
  let at = 0;
  return {
    by(cluster, delta, now = Date.now()) {
      const from = wanted !== null && now - at < patience ? wanted : cluster.replicas;
      const to = Math.min(cluster.maxReplicas, Math.max(0, from + delta));
      if (to === from) return;
      wanted = to;
      at = now;
      ask(to);
    },
    seen(cluster) { if (cluster.replicas === wanted) wanted = null; },
    failed() { wanted = null; },
  };
}

// createArm makes a press count only if the same thing was pressed shortly before.
export function createArm(window_ = 4000) {
  let key = null;
  let until = 0;
  const armed = (k, now = Date.now()) => k === key && now < until;
  return {
    armed,
    press(k, now = Date.now()) {
      if (armed(k, now)) { key = null; return true; }
      key = k;
      until = now + window_;
      return false;
    },
    clear() { key = null; },
  };
}

// What is given up, in order: sharpness and the reflection's fineness first, the mirror itself last. The sky, the
// ice and the mountains stay.
export const LEVELS = [
  { ratio: 1.5, mirror: 1024, bloom: true },
  { ratio: 1.15, mirror: 512, bloom: true },
  { ratio: 1, mirror: 256, bloom: true },
  { ratio: 0.85, mirror: 256, bloom: false },
  { ratio: 0.75, mirror: 0, bloom: false },
];

// createQuality steps down when frames stay slow. A tour is always drawn in full.
export function createQuality() {
  let level = 0;
  let slow = 0;
  return {
    step(elapsed, tour) {
      if (tour) { slow = 0; return LEVELS[0]; }
      slow = elapsed > 0.04 ? slow + Math.min(elapsed, 0.25) : Math.max(0, slow - elapsed);
      if (slow > 2.5 && level < LEVELS.length - 1) { level++; slow = 0; }
      return LEVELS[level];
    },
  };
}
