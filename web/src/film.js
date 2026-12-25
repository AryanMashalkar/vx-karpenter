// The film: what happened, as a row of beats. A beat is one shot, one caption and the time both are held; the
// replay's clock waits for it, so that the words are always about the picture. Every number in it comes from the data.
import { createModel, apply, describe, podKey } from './reducer.js';

const IDLE = 700; // the longest wait between two entries that nothing is said about
const INTRO = 4200;
const END = 9000;
export const FLIGHT = 3400;
const SETTLE = 1700; // how long a restore is held after the last timer is done
const CLEARING = 5000;
const LAUNCH = 1300; // when the first copy splits off the crystal

export const short = (name) => {
  const n = name.replace(/^[^/]*\//, '');
  return n.length > 30 ? `${n.slice(0, 16)}…${n.slice(-10)}` : n;
};
const called = (e) => e.label ?? short(e.name ?? e.pod ?? '');
const range = (seconds) => {
  const known = seconds.filter((s) => s !== null && s !== undefined);
  if (!known.length) return '';
  const lo = Math.min(...known).toFixed(1);
  const hi = Math.max(...known).toFixed(1);
  return lo === hi ? `${lo} s` : `${lo}–${hi} s`;
};

const WEIGHT = { restore: 4, born: 3, 'machine-running': 3, exec: 3, logs: 3, 'node-gone': 3, pods: 2, scale: 3, 'pod-gone': 1, gateway: 1, 'point-ready': 1, 'point-lost': 2, 'node-ready': 3 };
const beat = (kind, hold, fields) => ({ kind, hold, weight: WEIGHT[kind] ?? 1, nodes: [], pods: [], ...fields });

// The kind of beat an event belongs to. Events with none are told by the picture alone.
function kindOf(e) {
  switch (e.type) {
    case 'restore': return 'restore';
    case 'node-ready': return 'node-ready';
    case 'pod': return e.machine ? 'born' : null;
    case 'pod-running': return e.machine ? 'machine-running' : 'pods';
    case 'pod-gone': return 'pod-gone';
    case 'action': return e.kind === 'exec' || e.kind === 'logs' ? e.kind : null;
    case 'scale': case 'node-gone': case 'gateway': case 'point-ready': case 'point-lost': return e.type;
    default: return null;
  }
}

function caption(kind, list) {
  const names = [...new Set(list.map((e) => e.name ?? e.pod))];
  const n = names.length;
  const labels = [...new Set(list.map(called))];
  if (kind === 'restore') {
    if (n === 1) return `Karpenter claims ${short(names[0])}: a node is restored from the point, not booted.`;
    if (n === 2) return 'Karpenter claims two nodes: both are restored from the point, not booted.';
    return `Karpenter claims ${n} nodes at once: each is restored from the point, not booted.`;
  }
  if (n === 1 || list.length === 1) return describe(list.at(-1));
  const times = `${list.some((e) => e.approx) ? '≈ ' : ''}${range(list.map((e) => e.seconds))}`.replace(/^≈ $/, '');
  switch (kind) {
    case 'born': return `${n} pods ask to be virtax machines of their own.`;
    case 'machine-running': return `${n} pod machines are Running${times && `, ${times} after they were created`}.`;
    case 'pods': return `${n === 2 ? labels.join(' and ') : `${n} pods`} are Running${times && `, ${times} after they were created`}.`;
    case 'pod-gone': return `${n} pods are deleted.`;
    case 'node-gone': return `${n} nodes are empty. Their machines are removed.`;
    case 'node-ready': return `${n} NodeClaims are Ready${times && `, ${times} after they were made`}.`;
    case 'gateway': return `${n} services have a public address.`;
    default: return describe(list.at(-1));
  }
}

function make(kind, list) {
  if (kind === 'exec' || kind === 'logs') {
    const a = list.at(-1);
    const text = a.output ?? '';
    return beat(kind, Math.min(7000, 3800 + text.length * 6), {
      caption: caption(kind, [a]), pods: [a.pod],
      card: { title: kind === 'exec' ? a.command : `logs of ${called(a)}`, text: text.trimEnd() || '(no output)', code: a.code ?? 0, shell: kind === 'exec' },
    });
  }
  const hold = { born: 3400, 'machine-running': 3200, pods: 3600, scale: 3200, 'node-gone': 3800, 'pod-gone': 2600 }[kind] ?? 3000;
  const named = list.map((e) => e.name).filter(Boolean);
  const onNodes = kind === 'node-gone' || kind === 'node-ready';
  return beat(kind, hold, {
    caption: caption(kind, list),
    nodes: onNodes ? named : list.map((e) => e.node).filter(Boolean),
    pods: onNodes || kind === 'scale' ? [] : named,
    down: kind === 'scale' ? list.at(-1).to < list.at(-1).from : undefined,
    to: kind === 'scale' ? list.at(-1).to : undefined,
  });
}

// beatsFor groups events by the beat they belong to, in the order in which they came up.
export function beatsFor(events) {
  const groups = new Map();
  for (const e of events) {
    const kind = kindOf(e);
    if (!kind) continue;
    if (!groups.has(kind)) groups.set(kind, []);
    groups.get(kind).push(e);
  }
  return [...groups].map(([kind, list]) => (kind === 'restore' ? restore(list.map((e) => ({ name: e.name }))) : make(kind, list)));
}

// restore is the set piece: a copy splits off the crystal for each node, flies, lands and thaws, while a timer counts
// up to what was measured.
export function restore(nodes) {
  const n = nodes.length;
  const hold = 9000 + Math.min(n - 1, 4) * 300;
  // One clock for all: from the first launch, fast enough for the longest to be done at settle.
  const full = Math.max(0, ...nodes.map((x) => x.seconds ?? 0)) || null;
  const timers = nodes.map((x, k) => {
    const launch = LAUNCH + Math.min(k, 5) * 300;
    return { name: x.name, seconds: x.seconds ?? null, src: x.src, node: x.node ?? null, full, from: LAUNCH, launch, land: launch + FLIGHT, settle: hold - SETTLE };
  });
  return beat('restore', hold, { caption: caption('restore', nodes), nodes: nodes.map((x) => x.name), timers });
}

// timerValue is what a timer shows age ms into its beat: the time elapsed on the beat's clock, stopping at what was
// measured and never passing it.
export function timerValue(timer, age) {
  if (age <= timer.from || timer.seconds === null) return 0;
  if (age >= timer.settle) return timer.seconds;
  return Math.min(timer.seconds, ((timer.full ?? timer.seconds) * (age - timer.from)) / (timer.settle - timer.from));
}

const tenth = (ms) => Math.round(ms / 100) / 10;

// read runs the whole recording through the model and keeps what each entry brought.
function read(entries) {
  const model = createModel();
  const ready = new Map();
  const nodeReady = new Map();
  const first = new Map();
  const machines = [];
  const happened = entries.map((entry) => {
    const events = apply(model, entry);
    for (const e of events) {
      const row = model.rows.get(e.name);
      if (e.type === 'node-ready') ready.set(e.name, { name: e.name, seconds: e.seconds, src: row.ready.src === 'api' || row.created.src === 'api' ? 'api' : 'seen' });
      if (e.type === 'pod-running' && e.machine && e.seconds !== null) machines.push({ name: e.name, seconds: e.seconds, src: e.approx ? 'api' : 'seen' });
    }
    for (const row of model.rows.values()) {
      if (row.nodeReady) nodeReady.set(row.name, { name: row.name, seconds: tenth(row.nodeReady.at - row.created.at), src: row.nodeReady.src === 'api' || row.created.src === 'api' ? 'api' : 'seen' });
      if (row.pod && row.created) first.set(row.name, { name: row.name, seconds: tenth(row.pod.at - row.created.at), src: row.pod.src });
    }
    return events;
  });
  return { happened, ready, nodeReady, summary: { nodes: [...nodeReady.values()], ready: [...ready.values()], pods: [...first.values()], machines } };
}

const has = (events, type) => events.some((e) => e.type === type);

// compose lays the recording out in film time: times[i] is when entry i is applied, beats say what is shown.
export function compose(entries) {
  const { happened, ready, nodeReady, summary } = read(entries);
  const times = new Array(entries.length).fill(0);
  const beats = [];
  let busy = 0; // the end of the last beat
  let last = 0; // the time of the last entry
  const push = (b) => {
    b.at = Math.max(busy, last);
    beats.push(b);
    busy = b.at + b.hold;
    return b;
  };
  // A machine can answer before the cluster is read to say it is Running. What was asked of it waits for that shot.
  const unsaid = new Set(); // pod machines that will be said to be Running, and have not been
  for (const e of happened.flat()) if (e.type === 'pod-running' && e.machine) unsaid.add(e.name);
  let held = [];
  const add = (b) => {
    if (b.card && unsaid.has(b.pods[0])) { held.push(b); return b; }
    push(b);
    if (b.kind === 'machine-running') {
      for (const name of b.pods) unsaid.delete(name);
      for (const waiting of held.filter((h) => !unsaid.has(h.pods[0]))) push(waiting);
      held = held.filter((h) => unsaid.has(h.pods[0]));
    }
    return b;
  };
  const points = entries[0]?.data?.state?.points ?? [];
  let i = 0;
  if (entries.length) i = 1;
  if (points.length) add(beat('intro', INTRO, { caption: 'This is a point: one node’s memory and disks, captured once. Nodes are restored from it.' }));

  while (i < entries.length) {
    const events = happened[i];
    const gap = Math.min(IDLE, Math.max(0, entries[i].at - entries[i - 1].at));
    const due = Math.max(busy, last + gap);
    if (has(events, 'restore')) {
      // The whole restore is one range: up to the entry in which the last of these nodes is Ready.
      const names = [];
      let end = i;
      for (let k = i; k <= end; k++) {
        for (const e of happened[k]) {
          if (e.type !== 'restore' || entries[k].at - entries[i].at > 12_000) continue;
          names.push(e.name);
          const found = happened.findIndex((list, j) => j >= k && list.some((x) => x.type === 'node-ready' && x.name === e.name));
          end = Math.max(end, found < 0 ? k : found);
        }
      }
      last = due;
      const b = add(restore(names.map((name) => ({ name, seconds: ready.get(name)?.seconds, src: ready.get(name)?.src, node: nodeReady.get(name) }))));
      const settle = b.hold - SETTLE;
      // Entries keep to the timers' clock, so that the picture says Ready when the timer does.
      const span = (b.timers[0].full ?? Math.max(1, entries[end].at - entries[i].at) / 1000) * 1000;
      times[i] = b.at;
      for (let k = i + 1; k <= end; k++) times[k] = b.at + LAUNCH + Math.round((settle - LAUNCH) * Math.min(1, (entries[k].at - entries[i].at) / span));
      last = times[end];
      // What else happened meanwhile is told after, over a picture that already has it.
      const rest = happened.slice(i, end + 1).flat().filter((e) => !['restore', 'node-ready'].includes(e.type) && !(e.type === 'pod' && !e.machine));
      for (const more of beatsFor(rest)) add(more);
      i = end + 1;
      continue;
    }
    times[i] = due;
    const own = beatsFor(events.filter((e) => e.type !== 'node-ready'));
    if (!own.length) {
      last = due;
      i++;
      continue;
    }
    last = due;
    // News of the same kind that follows shortly is told in the same beat.
    const kind = own[0].kind;
    const gathered = events.filter((e) => kindOf(e) === kind);
    let j = i + 1;
    while (own.length === 1 && ['scale', 'pods', 'pod-gone', 'node-gone'].includes(kind) && j < entries.length && entries[j].at - entries[i].at <= 2500) {
      const next = happened[j];
      const fits = next.every((e) => kindOf(e) === kind || kindOf(e) === null) && !(kind === 'scale' && has(next, 'scale'));
      if (!fits) break;
      gathered.push(...next.filter((e) => kindOf(e) === kind));
      j++;
    }
    const first = add(j > i + 1 ? make(kind, gathered) : own[0]);
    const start = first.at ?? due;
    times[i] = start;
    for (let k = i + 1; k < j; k++) times[k] = start + Math.round((first.hold * 0.4 * (k - i)) / (j - i));
    last = times[j - 1];
    for (const more of own.slice(1)) add(more);
    i = j;
  }
  for (const waiting of held) push(waiting);
  clearUp();
  push(beat('end', END, { caption: '', summary }));
  return { times, beats, duration: busy };

  // Everything given up at the end is one short shot, not a shot for each thing.
  function clearUp() {
    const leaving = (b) => b.kind === 'pod-gone' || b.kind === 'node-gone' || (b.kind === 'scale' && b.down);
    let k = beats.length;
    while (k > 0 && leaving(beats[k - 1])) k--;
    const gone = beats.slice(k);
    if (gone.length < 2) return;
    const count = (kind, field) => new Set(gone.filter((b) => b.kind === kind).flatMap((b) => b[field])).size;
    const scaled = gone.filter((b) => b.kind === 'scale').at(-1);
    const pods = count('pod-gone', 'pods');
    const nodes = count('node-gone', 'nodes');
    const parts = [scaled && `the demo is scaled to ${scaled.to}`, pods && `${pods} pod${pods > 1 ? 's are' : ' is'} deleted`, nodes && `${nodes} node${nodes > 1 ? 's are' : ' is'} removed`].filter(Boolean);
    const said = parts.length > 1 ? `${parts.slice(0, -1).join(', ')} and ${parts.at(-1)}` : parts[0];
    const from = gone[0].at;
    const span = Math.max(1, busy - from);
    beats.length = k;
    busy = from;
    last = Math.min(last, from);
    push(beat(nodes ? 'node-gone' : 'pod-gone', CLEARING, {
      caption: `Clearing up: ${said}.`,
      nodes: [...new Set(gone.filter((b) => b.kind === 'node-gone').flatMap((b) => b.nodes))],
      pods: [],
    }));
    const at = beats.at(-1).at;
    for (let n = 0; n < times.length; n++) {
      if (times[n] >= from) times[n] = at + Math.round(Math.min(1, (times[n] - from) / span) * CLEARING * 0.7);
    }
  }
}

// beatAt is the beat that holds time t, if one does. The last one stays.
export function beatAt(beats, t) {
  let found = null;
  for (const b of beats) {
    if (b.at > t) break;
    found = b;
  }
  if (!found || (found.kind !== 'end' && t >= found.at + found.hold)) return null;
  return found;
}

// recorded is what a recording holds about one pod, for a replay to show in place of doing anything.
export function recorded(entries, pod) {
  const out = { exec: [], logs: [], deletedAt: null };
  let seen = false;
  for (const e of entries) {
    if (e.event === 'action') {
      if (e.data.pod === pod && (e.data.kind === 'exec' || e.data.kind === 'logs')) out[e.data.kind].push(e.data);
      continue;
    }
    const found = e.data.state?.pods.find((p) => podKey(p) === pod);
    if (out.deletedAt === null && seen && (!found || found.deleting)) out.deletedAt = e.at;
    seen ||= Boolean(found);
  }
  return out;
}

// createQueue plays beats as they come from a running cluster, one at a time. When they come faster than they can be
// shown, what matters least is left out.
export function createQueue(most = 3, stale = 15_000) {
  let now_ = null;
  let waiting = [];
  return {
    push(beats, now) {
      for (const b of beats) waiting.push({ ...b, queued: now });
      while (waiting.length > most) waiting.splice(waiting.findIndex((b) => b.weight === Math.min(...waiting.map((x) => x.weight))), 1);
    },
    tick(now) {
      if (now_ && now - now_.at >= now_.hold) now_ = null;
      if (!now_) {
        waiting = waiting.filter((b) => now - b.queued < stale);
        const next = waiting.shift();
        if (next) now_ = Object.assign(next, { at: now });
      }
      return now_;
    },
    // find gives a beat that is waiting or playing, to be told more.
    find(test) { return now_ && test(now_) ? now_ : waiting.find(test); },
    clear() { now_ = null; waiting = []; },
    get length() { return waiting.length + (now_ ? 1 : 0); },
  };
}
