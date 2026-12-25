// Everything drawn over the world: the roster (which is also the whole view without 3D), the details of what is
// chosen, the restore timeline, captions and the names floating over things.
import { $, h, replace } from './dom.js';
import { phases, podKey, podState, tone, nameOf } from './reducer.js';
import { short, timerValue } from './film.js';

const STEP = { launch: 'machine made', register: 'joined', node: 'Node Ready', ready: 'NodeClaim Ready', pod: 'first pod' };
const sec = (n) => (n === null || n === undefined ? '–' : `${n.toFixed(1)} s`);
const between = (marks, a, b) => (marks[a] && marks[b] ? (marks[b].at - marks[a].at) / 1000 : null);
const about = (marks, a, b) => (marks[a]?.src === 'api' || marks[b]?.src === 'api' ? '≈ ' : '');
const nodeAfter = (row) => row?.nodeReady && `${row.nodeReady.src === 'api' || row.created.src === 'api' ? '≈ ' : ''}${sec((row.nodeReady.at - row.created.at) / 1000)}`;
const nodeState = (node, claim) => (claim?.deleting || node?.deleting ? 'removing' : node?.ready ? 'ready' : node ? 'joining' : claim?.marks.launched ? 'restored, joining' : 'restoring');

export function nodesOf(state) {
  const claims = new Map(state.claims.map((c) => [c.node || c.name, c]));
  const out = state.nodes.map((n) => ({ name: n.name, kind: n.kind, node: n, claim: claims.get(n.name) }));
  for (const [name, c] of claims) if (!state.nodes.some((n) => n.name === name)) out.push({ name, kind: 'restored', claim: c });
  const order = { server: 0, restored: 1, virtual: 2 };
  return out.sort((a, b) => order[a.kind] - order[b.kind] || a.name.localeCompare(b.name));
}

export function renderRoster(model, selected) {
  const state = model.state;
  if (!state) return;
  const item = (id, label, note, cls = '', title = label) => h('button', { class: `item ${cls}`, 'data-id': id, 'data-choose': id, 'aria-pressed': String(selected === id), title },
    h('span', { class: 'dot', 'aria-hidden': 'true' }), h('span', { class: 'name' }, label), note && h('span', { class: 'note' }, note));
  const podItem = (p) => item(`pod:${p.uid}`, nameOf(model, podKey(p)), podState(p), `pod ${tone(p)}`, p.name);
  const group = (title, ...children) => h('section', { 'data-id': `group:${title}` }, h('h2', {}, title), ...children);

  const nodes = nodesOf(state).map((n) => {
    const here = state.pods.filter((p) => p.node === n.name);
    const mine = here.filter((p) => p.actions);
    const others = here.length - mine.length;
    const title = n.kind === 'virtual' ? `${n.name} · each pod a machine` : n.name;
    return h('div', { class: `nodecard ${n.kind}`, 'data-id': `card:${n.name}` },
      item(`node:${n.name}`, title, n.kind === 'virtual' ? '' : nodeState(n.node, n.claim), `node ${n.claim?.deleting ? 'quiet' : n.node?.ready ? (n.kind === 'restored' ? 'warm' : 'quiet') : 'ice'}`),
      mine.map(podItem),
      others > 0 && h('p', { class: 'others' }, `and ${others} system pod${others > 1 ? 's' : ''}`));
  });
  const listed = new Set(nodesOf(state).map((n) => n.name));
  // Including one whose node is not to be seen.
  const waiting = state.pods.filter((p) => p.actions && !listed.has(p.node));
  replace($('#roster-body'),
    state.points.length > 0 && group('Point', state.points.map((p) => item('point', p.point, p.ready ? 'ready to restore' : 'not ready', p.ready ? 'ice' : 'bad'))),
    group('Nodes', nodes),
    waiting.length > 0 && group('Not on a node yet', waiting.map(podItem)),
    state.services.length > 0 && group('Services', state.services.filter((s) => s.ingress?.length || s.ns === state.cluster.namespace)
      .map((s) => item(`service:${s.ns}/${s.name}`, s.name, s.ingress?.[0] ?? `${s.pods.length} ready`, 'route'))),
  );
}

export function renderTimeline(model, sample) {
  const rows = [...model.rows.values()].slice(-5);
  const longest = Math.max(10, ...rows.map((r) => phases(r).reduce((end, p) => Math.max(end, p.start + p.seconds), 0)));
  replace($('#restores'),
    rows.length === 0 && h('p', { class: 'empty' }, 'No node has been restored yet. Scale the demo up and each step of the restore is timed here.'),
    rows.map((r) => {
      const steps = phases(r);
      const reached = (key) => { const p = steps.find((x) => x.key === key); return p && `${p.src === 'api' || r.created.src === 'api' ? '≈ ' : ''}${sec(p.after)}`; };
      const node = reached('node');
      const claim = reached('ready');
      return h('div', { class: `row${r.gone ? ' gone' : ''}`, 'data-id': `restore:${r.name}` },
        h('button', { class: 'row-name', 'data-id': `row:${r.name}`, 'data-choose': `node:${r.node || r.name}`, title: r.name }, r.name),
        h('div', { class: 'bar', role: 'img', 'aria-label': steps.map((p) => `${STEP[p.key]} after ${sec(p.after)}`).join(', ') || 'starting' },
          steps.map((p) => h('span', { class: `seg ${p.key}`, 'data-id': p.key, style: `left:${(p.start / longest) * 100}%;width:${(p.seconds / longest) * 100}%`, title: `${STEP[p.key]}: ${sec(p.seconds)}` }))),
        h('span', { class: 'total' }, [node && `Node ${node}`, claim && `Claim ${claim}`].filter(Boolean).join(' · ') || (r.gone ? 'removed' : 'restoring')),
        h('span', { class: 'total pod-total' }, r.pod ? `pod ${sec((r.pod.at - r.created.at) / 1000)}` : ''));
    }));
  const every = model.state?.cluster.pollMs;
  $('#timing-note').textContent = sample ? 'SAMPLE: these times are made up, not measured.'
    : `Node: Node Ready. Claim: NodeClaim Ready. Seconds from the NodeClaim’s creation, as seen by reading the cluster${every ? ` every ${(every / 1000).toLocaleString('en')} s` : ''}. ≈: the API’s times, to the second.`;
}

function facts(pairs) {
  return h('dl', {}, pairs.filter(([, v]) => v !== undefined && v !== null && v !== '').flatMap(([k, v]) => [h('dt', {}, k), h('dd', {}, String(v))]));
}

function eventsFor(state, object) {
  const list = state.events.filter((e) => e.object === object).slice(-6).reverse();
  return list.length > 0 && h('div', {}, h('h3', {}, 'Events'), h('ul', { class: 'events' },
    list.map((e) => h('li', { class: e.type === 'Warning' ? 'warn' : '', 'data-id': `event:${e.id}` }, h('b', {}, e.reason), ` ${e.message}`))));
}

// renderDetail draws what is known of the chosen thing. The command box is kept from one state to the next.
export function renderDetail(model, selected, { replay, shown, armed }) {
  const panel = $('#detail');
  const state = model.state;
  const [kind, ...rest] = (selected ?? '').split(':');
  const key = rest.join(':');
  let title = null;
  let body = [];
  let pod = null;
  if (state && kind === 'point') {
    const p = state.points[0];
    title = 'The point';
    body = [h('p', {}, 'A running node’s memory and disks, captured once, after it had joined, pulled its images and forgotten who it was. Every restored node carries on from here.'),
      p && facts([['id', p.point], ['node class', p.class], ['network', p.network], ['state', p.ready ? 'ready' : p.message || 'not ready']])];
  } else if (state && kind === 'node') {
    const n = nodesOf(state).find((x) => x.name === key);
    if (n) {
      const m = n.claim?.marks ?? {};
      title = n.name;
      body = [facts([['kind', { server: 'server node, booted', restored: 'restored from the point', virtual: 'virtual node (vx-kubelet)' }[n.kind]],
        ['state', nodeState(n.node, n.claim)], ['cpu', n.node?.cpu], ['memory', n.node?.memory],
        ['claim → machine', m.launched && sec(between(m, 'created', 'launched'))], ['claim → joined', m.registered && sec(between(m, 'created', 'registered'))],
        ['claim → Node Ready', nodeAfter(model.rows.get(n.claim?.name))], ['claim → NodeClaim Ready', m.ready && sec(between(m, 'created', 'ready'))], ['pods', state.pods.filter((p) => p.node === n.name).length]]),
      eventsFor(state, `Node/${n.name}`), eventsFor(state, `NodeClaim/${n.claim?.name}`)];
    }
  } else if (state && kind === 'pod') {
    pod = state.pods.find((p) => p.uid === key);
    if (pod) {
      title = nameOf(model, podKey(pod));
      body = [facts([['name', pod.name], ['namespace', pod.ns], ['phase', pod.deleting ? 'deleting' : pod.phase], ['reason', pod.reason], ['runs as', pod.machine ? 'its own virtax machine' : 'a container on a node'],
        ['node', pod.node || 'none yet'], ['address', pod.ip], ['image', pod.image], ['restarts', pod.restarts],
        ['created → Running', pod.marks.running && about(pod.marks, 'created', 'running') + sec(between(pod.marks, 'created', 'running'))]]),
      eventsFor(state, `Pod/${pod.name}`)];
    }
  } else if (state && kind === 'service') {
    const s = state.services.find((x) => `${x.ns}/${x.name}` === key);
    if (s) {
      title = s.name;
      body = [facts([['namespace', s.ns], ['type', s.type], ['ports', s.ports.join(', ')], ['public address', s.ingress?.join(', ')], ['ready pods', s.pods.length]]),
        h('p', { class: 'hint' }, 'The moving lights show which pods the Service sends to. They are not a measure of traffic.'), eventsFor(state, `Service/${s.name}`)];
    }
  }
  panel.hidden = !title;
  if (!title) return;
  $('#detail-title').textContent = title;
  replace($('#detail-facts'), ...body.filter(Boolean));

  const box = $('#detail-pod');
  box.hidden = !pod?.actions;
  if (!pod?.actions) return;
  const name = podKey(pod);
  if (box.dataset.pod !== name) {
    box.dataset.pod = name;
    $('#command').value = '';
  }
  $('#delete').textContent = armed ? 'Press again to delete' : 'Delete pod';
  $('#replay-note').hidden = !replay;
  const output = model.actions.filter((a) => a.pod === name && (a.kind === 'exec' || a.kind === 'logs')).slice(-4);
  const out = $('#output');
  const text = shown ?? output.map(transcript).join('\n');
  if (out.textContent !== text) {
    out.textContent = text;
    out.hidden = !text;
    out.scrollTop = out.scrollHeight;
    // What was just asked for is brought into sight.
    if (text) out.scrollIntoView({ block: 'nearest' });
  }
  out.hidden = !text;
}

export const transcript = (a) => (a.kind === 'exec' ? `$ ${a.command}\n${a.output}${a.code ? `(exit ${a.code})\n` : ''}` : `── logs ──\n${a.output}`);

export function renderTop(model, replay) {
  const state = model.state;
  if (!state) return;
  const { replicas, maxReplicas } = state.cluster;
  $('#replicas').textContent = String(replicas);
  // In a replay they stay pressable, to say that nothing can be done there.
  $('#down').disabled = !replay && replicas <= 0;
  $('#up').disabled = !replay && replicas >= maxReplicas;
  $('#problems').textContent = state.errors?.join(' · ') ?? '';
}

// The names over things. An element is kept for each. A name is put where it covers neither another name, a panel nor
// a thing; in the tour there are at most two, of what the beat is about.
const tags = new Map();
const RANK = { point: 1, restored: 2, virtual: 3, machine: 4, service: 5, server: 6 };
let panels = [];
// measure reads where the panels are: after the layout changes, not for every name on every frame.
export function measure() {
  panels = ['#top .controls', '#mode', 'h1', '#roster', '#detail', '#timeline', '#caption.shown', '#timers:not([hidden])', '#ending:not([hidden])']
    .map((q) => $(q)?.getBoundingClientRect()).filter((r) => r && r.width && r.height)
    .map((r) => ({ x: r.left, y: r.top, w: r.width, h: r.height }));
}

const overlap = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
const onDisc = (box, d) => Math.hypot(Math.max(box.x - d.cx, 0, d.cx - box.x - box.w), Math.max(box.y - d.cy, 0, d.cy - box.y - box.h)) < d.r * 0.8;

function words(l, model, sample) {
  if (l.kind === 'point') return ['the point', model.state?.points[0]?.point ?? '', ''];
  if (l.kind === 'service') { const s = l.entry.service; return [s.name, s.ingress?.[0] ?? `sends to ${s.pods.length}`, '']; }
  if (l.kind === 'machine') {
    const p = l.entry.pod;
    const ran = between(p.marks, 'created', 'running');
    return [nameOf(model, podKey(p)), p.deleting ? 'deleting' : p.phase === 'Running' ? `its own machine${ran !== null ? ` · ${about(p.marks, 'created', 'running')}${sec(ran)}${sample ? ' (sample)' : ''}` : ''}` : p.reason || p.phase, ''];
  }
  const e = l.entry;
  if (l.kind === 'virtual') return ['virtax', 'pods as machines', ''];
  if (l.kind === 'server') return [e.name, 'server', ''];
  const m = e.claim?.marks ?? {};
  const more = e.pods > 6 ? ` · ${e.pods} pods` : '';
  if (e.deleting) return [e.name, `removing${more}`, ''];
  if (e.node?.ready) {
    const node = nodeAfter(model.rows.get(e.key));
    return [e.name, `Node Ready${node ? ` ${node}` : ''}${m.ready ? ` · Claim Ready ${about(m, 'created', 'ready')}${sec(between(m, 'created', 'ready'))}` : ''}${sample ? ' (sample)' : ''}${more}`, ' done'];
  }
  return [e.name, m.registered ? 'joined, getting ready' : m.launched ? 'machine made, joining' : 'restoring from the point', ''];
}

export function renderLabels(labels, { model, selected, choose, sample, only }) {
  const layer = $('#labels');
  const seen = new Set();
  const placed = [];
  const rank = (l) => (l.id === selected ? 0 : RANK[l.kind]);
  const wanted = only ? labels.filter((l) => l.id === selected || only.has(l.key ?? l.id)) : labels;
  const most = only ? 2 : Infinity;
  for (const l of [...wanted].sort((a, b) => rank(a) - rank(b) || a.depth - b.depth)) {
    let el = tags.get(l.id);
    if (!el) {
      el = h('button', { class: 'tag', tabindex: '-1', onclick: () => choose(l.id) }, h('b'), h('span'));
      tags.set(l.id, el);
      layer.append(el);
    }
    seen.add(l.id);
    const [head, sub, extra] = words(l, model, sample);
    const text = `${head}\n${sub}`;
    el.className = `tag ${l.kind}${extra}${l.id === selected ? ' chosen' : ''}`;
    if (el.dataset.text !== text) {
      el.dataset.text = text;
      el.children[0].textContent = head.length > 30 ? short(head) : head;
      el.children[1].textContent = sub;
      el.size = null;
    }
    el.size ??= [el.offsetWidth, el.offsetHeight];
    const [w, ht] = el.size;
    let at = null;
    if (l.seen && placed.length < most) {
      const spots = [[l.x, l.y - ht / 2 - 6], [l.x, l.y - ht * 1.6 - 6], [l.cx + l.r + w / 2 + 8, l.cy], [l.cx - l.r - w / 2 - 8, l.cy]];
      for (const [x, y] of spots) {
        const box = { x: x - w / 2, y: y - ht / 2, w, h: ht };
        if (box.x < 4 || box.y < 4 || box.x + w > innerWidth - 4 || box.y + ht > innerHeight - 4) continue;
        if (panels.some((p) => overlap(box, p)) || placed.some((p) => overlap(box, p))) continue;
        if (labels.some((o) => o.id !== l.id && o.seen && onDisc(box, o))) continue;
        at = [x, y, box];
        break;
      }
    }
    el.style.visibility = at ? '' : 'hidden';
    if (at) {
      placed.push(at[2]);
      el.style.transform = `translate(-50%,-50%) translate(${at[0].toFixed(1)}px,${at[1].toFixed(1)}px)`;
    }
  }
  for (const [id, el] of tags) if (!seen.has(id)) { el.remove(); tags.delete(id); }
}

// The caption is the one of the beat that is playing, and no other.
export function caption(text) {
  const el = $('#caption');
  if (el.dataset.text === text) return false;
  el.dataset.text = text;
  if (text) el.textContent = text;
  el.classList.toggle('shown', Boolean(text));
  return true;
}

// The big timers of a restore: each counts up to what was measured for that node. With many nodes, the quickest and
// the slowest are shown.
export function timers(beat, age, sample, speed) {
  const box = $('#timers');
  const list = beat?.kind === 'restore' && age >= beat.timers[0].launch ? beat.timers : [];
  const was = box.hidden;
  box.hidden = !list.length;
  if (!list.length) return was !== box.hidden;
  let shown = list;
  let rest = 0;
  if (list.length > 2) {
    const sorted = [...list].sort((a, b) => (a.seconds ?? Infinity) - (b.seconds ?? Infinity));
    shown = [sorted[0], sorted.at(-1)];
    rest = list.length - 2;
  }
  replace(box, shown.map((t) => {
    const value = t.seconds !== null ? timerValue(t, age) : Math.max(0, age - t.from) / 1000;
    const done = t.seconds !== null && value >= t.seconds;
    const rough = done && t.src === 'api';
    // While it counts it is only the time gone by, and says how much faster than it happened.
    const rate = t.seconds !== null && speed ? ((t.full ?? t.seconds) * 1000 * speed) / (t.settle - t.from) : null;
    const note = done ? `NodeClaim Ready${rough ? ', ≈ to the second' : ''}${sample ? ' · SAMPLE' : ''}`
      : `elapsed${rate ? ` · replay at ${rate.toFixed(1)}×` : ''}${sample ? ' · SAMPLE' : ''}`;
    const node = t.node && value >= t.node.seconds ? `Node Ready ${t.node.src === 'api' ? '≈ ' : ''}${sec(t.node.seconds)}` : '\u00a0';
    return h('div', { class: `timer${done ? ' done' : ''}`, 'data-id': t.name },
      h('p', { class: 'big' }, `${rough ? '≈' : ''}${value.toFixed(1)}`, h('span', {}, 's')),
      h('p', { class: 'who' }, short(t.name)), h('p', { class: 'what' }, note), h('p', { class: 'node-ready' }, node));
  }), rest > 0 && h('p', { class: 'rest', 'data-id': 'rest' }, `and ${rest} more`));
  return was !== box.hidden;
}

const range = (list) => {
  const s = list.map((x) => x.seconds);
  const lo = Math.min(...s);
  const hi = Math.max(...s);
  return lo === hi ? sec(lo) : `${lo.toFixed(1)}–${sec(hi)}`;
};

// The end card holds what the recording measured, and says so when it measured nothing.
export function ending(summary, sample, race) {
  // The end is about forking; what this recording timed is kept, folded away.
  $('#ending-race').textContent = `Measured in run ${race.run}, ${race.date}: one more replica Ready in ${race.single.forked.median} s forked, ${race.single.cold.median} s cold (median of ${race.single.cold.runs} runs).`;
  const rows = [['Node Ready', summary.nodes, 'after its NodeClaim was made'], ['NodeClaim Ready', summary.ready, 'after it was made'], ['First pod Running on it', summary.pods, 'after that claim'], ['A pod as its own machine', summary.machines, 'from created to Running']]
    .filter(([, list]) => list.length);
  replace($('#ending-numbers'), rows.map(([what, list, from]) => h('div', { 'data-id': what },
    h('dt', {}, what), h('dd', {}, h('b', {}, `${list.some((x) => x.src === 'api') ? '≈ ' : ''}${range(list)}`), h('span', {}, `${from}${list.length > 1 ? ` (${list.length} of them)` : ''}`)))),
    rows.length === 0 && h('p', { 'data-id': 'none' }, 'This recording holds no complete restore, so there is no time to report.'));
  $('#ending-note').textContent = sample ? 'SAMPLE run: these numbers are invented, not measured.' : 'Measured on the cluster this was recorded from. No booted node was timed in this run, so these show no speed-up over booting.';
}
