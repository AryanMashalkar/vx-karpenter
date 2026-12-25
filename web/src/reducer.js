// The page's model of the cluster, built from the stream, and what changed between one state and the next.
// Nothing here touches the DOM or invents a number: every duration is the difference of two marks in the data.

export function createModel() {
  return { state: null, now: 0, rows: new Map(), actions: [], claims: new Map(), pods: new Map(), aliases: new Map() };
}

const seconds = (from, to) => (from && to ? Math.max(0, Math.round((to.at - from.at) / 100) / 10) : null);
const newsworthy = (p) => p.actions || p.machine;
export const podKey = (p) => `${p.ns}/${p.name}`;

// The name a demo pod goes by on screen, given when it is first seen. Its real name stays in the details.
export const nameOf = (model, key) => model.aliases.get(key) ?? key.replace(/^[^/]*\//, '');
function christen(model, p, deployment) {
  const key = podKey(p);
  if (model.aliases.has(key)) return;
  const kind = p.machine ? 'machine pod' : p.actions && deployment && p.name.startsWith(`${deployment}-`) ? 'work pod' : null;
  if (kind) model.aliases.set(key, `${kind} ${[...model.aliases.values()].filter((a) => a.startsWith(kind)).length + 1}`);
}

// How a pod is said to be, and in what tone. One that is being deleted is not a failure, whatever phase it passes through.
export const podState = (p) => (p.deleting ? 'deleting' : p.reason || (p.phase === 'Running' && !p.ready ? 'not ready' : p.phase.toLowerCase()));
export const tone = (p) => (p.deleting ? 'quiet' : p.phase === 'Failed' ? 'bad' : p.phase === 'Running' ? (p.machine ? 'machine' : 'warm') : p.phase === 'Succeeded' ? 'quiet' : 'ice');

export function apply(model, message) {
  if (message.event === 'action') {
    model.actions.push(message.data);
    if (model.actions.length > 30) model.actions.shift();
    return [{ type: 'action', ...message.data, label: model.aliases.get(message.data.pod) }];
  }
  if (message.event !== 'state') return [];
  const { state, now } = message.data;
  const first = model.state === null;
  const happened = [];
  const say = (h) => { if (!first) happened.push(h); };

  if (!first && state.cluster.replicas !== model.state.cluster.replicas) {
    say({ type: 'scale', from: model.state.cluster.replicas, to: state.cluster.replicas });
  }
  for (const p of state.points) {
    const was = model.state?.points.find((x) => x.class === p.class);
    if (was && was.ready !== p.ready) say({ type: p.ready ? 'point-ready' : 'point-lost', name: p.class, point: p.point });
  }

  const claims = new Map();
  for (const c of state.claims) {
    const was = model.claims.get(c.name);
    let row = model.rows.get(c.name);
    if (!row || (!was && row.gone)) {
      row = { name: c.name, node: c.node };
      model.rows.delete(c.name);
      model.rows.set(c.name, row);
      say({ type: 'restore', name: c.name });
    }
    row.node = c.node || row.node;
    for (const [key, type] of [['created'], ['launched', 'launched'], ['registered', 'registered'], ['initialized'], ['ready', 'node-ready']]) {
      if (c.marks[key] && !row[key]) {
        row[key] = c.marks[key];
        if (type) say({ type, name: c.name, seconds: seconds(row.created, row[key]), approx: rough(row.created, row[key]) });
      }
    }
    if (c.deleting && !row.gone) {
      row.gone = true;
      say({ type: 'node-gone', name: c.name });
    }
    claims.set(c.name, c);
  }
  for (const name of model.claims.keys()) {
    const row = model.rows.get(name);
    if (!claims.has(name) && row && !row.gone) {
      row.gone = true;
      say({ type: 'node-gone', name });
    }
  }
  model.claims = claims;
  // The Node object's Ready is its own time, earlier than the NodeClaim's.
  for (const row of model.rows.values()) {
    const node = state.nodes.find((n) => n.name === (row.node || row.name));
    if (!row.gone && row.created && !row.nodeReady && node?.ready && node.marks.ready?.at >= row.created.at) row.nodeReady = node.marks.ready;
  }

  const pods = new Map();
  for (const p of state.pods) {
    const was = model.pods.get(p.uid);
    const entry = { ...p, told: was?.told ?? {} };
    const told = entry.told;
    pods.set(p.uid, entry);
    christen(model, p, state.cluster.deployment);
    const label = model.aliases.get(podKey(p));
    if (!was && newsworthy(p)) say({ type: 'pod', name: podKey(p), label, machine: p.machine });
    if (p.marks.running && !told.running) {
      told.running = true;
      if (newsworthy(p)) say({ type: 'pod-running', name: podKey(p), label, machine: p.machine, node: p.node, seconds: seconds(p.marks.created, p.marks.running), approx: rough(p.marks.created, p.marks.running) });
    }
    if (p.deleting && !told.gone) {
      told.gone = true;
      if (newsworthy(p)) say({ type: 'pod-gone', name: podKey(p), label, machine: p.machine });
    }
    // The first pod to run on a restored node ends that node's row.
    for (const row of model.rows.values()) {
      const at = p.marks.running;
      if (!p.actions || row.gone || row.node !== p.node || !at || !row.created || at.at < row.created.at) continue;
      if (!row.pod || at.at < row.pod.at) row.pod = at;
    }
  }
  for (const [uid, p] of model.pods) {
    if (!pods.has(uid) && !p.told.gone && newsworthy(p)) say({ type: 'pod-gone', name: podKey(p), label: model.aliases.get(podKey(p)), machine: p.machine });
  }
  model.pods = pods;

  for (const s of state.services) {
    const was = model.state?.services.find((x) => x.ns === s.ns && x.name === s.name);
    if (s.ingress?.length && !was?.ingress?.length) say({ type: 'gateway', name: `${s.ns}/${s.name}`, address: s.ingress[0] });
  }

  // Rows of nodes long gone make way.
  for (const [name, row] of model.rows) {
    if (model.rows.size <= 8) break;
    if (row.gone) model.rows.delete(name);
  }
  model.state = state;
  model.now = now;
  return happened;
}

// phases of one restore, in order. A step whose time is not known is left out, and the next starts where the last
// known one ended.
export function phases(row) {
  const out = [];
  let from = row.created;
  if (!from) return out;
  for (const [key, field] of [['launch', 'launched'], ['register', 'registered'], ['node', 'nodeReady'], ['ready', 'ready'], ['pod', 'pod']]) {
    const to = row[field];
    if (!to) continue;
    out.push({ key, start: seconds(row.created, from), seconds: seconds(from, to), after: seconds(row.created, to), src: to.src });
    if (to.at > from.at) from = to;
  }
  return out;
}

const s = (n) => (n === null || n === undefined ? '' : `${n.toFixed(1)} s`);
// A time taken from the API's own marks is only good to the second.
const rough = (...marks) => marks.some((m) => m?.src === 'api');
// A time that is not known is left unsaid.
const after = (h, what) => (h.seconds === null || h.seconds === undefined ? '' : `, ${h.approx ? '≈ ' : ''}${s(h.seconds)} after ${what}`);
const short = (name) => name.replace(/^[^/]*\//, '');
const called = (h) => h.label ?? short(h.name ?? h.pod ?? '');

export function describe(h) {
  switch (h.type) {
    case 'scale': return h.to > h.from ? `Demo scaled to ${h.to}. Pods are waiting for room.` : `Demo scaled to ${h.to}. Capacity is no longer needed.`;
    case 'restore': return `Karpenter claims ${h.name}: a node is restored from the point, not booted.`;
    case 'launched': return `${h.name}: virtax made the machine${after(h, 'the claim')}.`;
    case 'registered': return `${h.name} joined the cluster${after(h, 'the claim')}.`;
    case 'node-ready': return `NodeClaim ${h.name} is Ready${after(h, 'it was made')}.`;
    case 'node-gone': return `${h.name} is empty. Its machine is removed.`;
    case 'pod': return h.machine ? `${called(h)} asks to be a virtax machine of its own.` : `${called(h)} is waiting for a node.`;
    case 'pod-running': return `${called(h)} is Running${after(h, 'it was created')}.`;
    case 'pod-gone': return `${called(h)} is deleted.`;
    case 'gateway': return `${called(h)} has a public address: ${h.address}.`;
    case 'point-ready': return `The point ${h.point} is ready to restore from.`;
    case 'point-lost': return `The point ${h.point} is not usable now.`;
    case 'action': return h.kind === 'exec' ? `A command is run inside ${called(h)}.` : h.kind === 'logs' ? `Reading the logs of ${called(h)}.` : '';
    default: return '';
  }
}
