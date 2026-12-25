// Everything drawn over the world: the roster (which is also the whole view without 3D), the details of what is
// chosen, the restore timeline, captions and the names floating over things.
import { $, h, replace } from './dom.js';
import { phases, podKey } from './reducer.js';

const STEP = { launch: 'machine made', register: 'joined', ready: 'ready', pod: 'first pod' };
const sec = (n) => (n === null || n === undefined ? '–' : `${n.toFixed(1)} s`);
const between = (marks, a, b) => (marks[a] && marks[b] ? (marks[b].at - marks[a].at) / 1000 : null);
const nodeState = (node, claim) => (claim?.deleting || node?.deleting ? 'removing' : node?.ready ? 'ready' : node ? 'joining' : claim?.marks.launched ? 'restored, joining' : 'restoring');
const tone = (p) => (p.deleting || p.phase === 'Failed' ? 'bad' : p.phase === 'Running' ? (p.machine ? 'machine' : 'warm') : p.phase === 'Succeeded' ? 'quiet' : 'ice');

export function nodesOf(state) {
  const claims = new Map(state.claims.map((c) => [c.node || c.name, c]));
  const out = state.nodes.map((n) => ({ name: n.name, kind: n.kind, node: n, claim: claims.get(n.name) }));
  for (const [name, c] of claims) if (!state.nodes.some((n) => n.name === name)) out.push({ name, kind: 'restored', claim: c });
  const order = { server: 0, restored: 1, virtual: 2 };
  return out.sort((a, b) => order[a.kind] - order[b.kind] || a.name.localeCompare(b.name));
}

export function renderRoster(model, selected, choose) {
  const state = model.state;
  if (!state) return;
  const item = (id, label, note, cls = '') => h('button', { class: `item ${cls}`, 'data-id': id, 'aria-pressed': String(selected === id), onclick: () => choose(id) },
    h('span', { class: 'dot', 'aria-hidden': 'true' }), h('span', { class: 'name' }, label), note && h('span', { class: 'note' }, note));
  const podItem = (p) => item(`pod:${p.uid}`, p.name, p.deleting ? 'deleting' : p.reason || (p.phase === 'Running' && !p.ready ? 'not ready' : p.phase.toLowerCase()), `pod ${tone(p)}`);
  const group = (title, ...children) => h('section', {}, h('h2', {}, title), ...children);

  const nodes = nodesOf(state).map((n) => {
    const here = state.pods.filter((p) => p.node === n.name);
    const mine = here.filter((p) => p.actions);
    const others = here.length - mine.length;
    const title = n.kind === 'virtual' ? `${n.name} · each pod a machine` : n.name;
    return h('div', { class: `nodecard ${n.kind}` },
      item(`node:${n.name}`, title, n.kind === 'virtual' ? '' : nodeState(n.node, n.claim), `node ${n.claim?.deleting ? 'bad' : n.node?.ready ? (n.kind === 'restored' ? 'warm' : 'quiet') : 'ice'}`),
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
      const total = steps.filter((p) => p.key !== 'pod').reduce((end, p) => Math.max(end, p.start + p.seconds), 0);
      return h('div', { class: `row${r.gone ? ' gone' : ''}` },
        h('button', { class: 'row-name', 'data-id': `row:${r.name}`, onclick: () => $('#restores').dispatchEvent(new CustomEvent('choose', { detail: `node:${r.node || r.name}` })) }, r.name),
        h('div', { class: 'bar', role: 'img', 'aria-label': steps.map((p) => `${STEP[p.key]} after ${sec(p.start + p.seconds)}`).join(', ') || 'starting' },
          steps.map((p) => h('span', { class: `seg ${p.key}`, style: `left:${(p.start / longest) * 100}%;width:${(p.seconds / longest) * 100}%`, title: `${STEP[p.key]}: ${sec(p.seconds)}` }))),
        h('span', { class: 'total' }, r.ready ? `Ready ${r.ready.src === 'api' ? '≈ ' : ''}${sec(total)}` : r.gone ? 'removed' : 'restoring'),
        h('span', { class: 'total pod-total' }, r.pod ? `pod ${sec((r.pod.at - r.created.at) / 1000)}` : ''));
    }));
  $('#timing-note').textContent = sample ? 'SAMPLE: these times are made up, not measured.' : 'Seconds from the NodeClaim’s creation, as seen by reading the cluster twice a second. ≈: the API’s times, to the second.';
}

function facts(pairs) {
  return h('dl', {}, pairs.filter(([, v]) => v !== undefined && v !== null && v !== '').flatMap(([k, v]) => [h('dt', {}, k), h('dd', {}, String(v))]));
}

function eventsFor(state, object) {
  const list = state.events.filter((e) => e.object === object).slice(-6).reverse();
  return list.length > 0 && h('div', {}, h('h3', {}, 'Events'), h('ul', { class: 'events' },
    list.map((e) => h('li', { class: e.type === 'Warning' ? 'warn' : '' }, h('b', {}, e.reason), ` ${e.message}`))));
}

// renderDetail draws what is known of the chosen thing. The command box is kept from one state to the next.
export function renderDetail(model, selected, actions) {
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
        ['claim → Ready', m.ready && sec(between(m, 'created', 'ready'))], ['pods', state.pods.filter((p) => p.node === n.name).length]]),
      eventsFor(state, `Node/${n.name}`), eventsFor(state, `NodeClaim/${n.claim?.name}`)];
    }
  } else if (state && kind === 'pod') {
    pod = state.pods.find((p) => p.uid === key);
    if (pod) {
      title = pod.name;
      body = [facts([['namespace', pod.ns], ['phase', pod.deleting ? 'deleting' : pod.phase], ['reason', pod.reason], ['runs as', pod.machine ? 'its own virtax machine' : 'a container on a node'],
        ['node', pod.node || 'none yet'], ['address', pod.ip], ['image', pod.image], ['restarts', pod.restarts],
        ['created → Running', pod.marks.running && sec(between(pod.marks, 'created', 'running'))]]),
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
    $('#delete').dataset.armed = '';
    $('#delete').textContent = 'Delete pod';
  }
  for (const el of box.querySelectorAll('button, input')) el.disabled = actions.replay;
  $('#replay-note').hidden = !actions.replay;
  const output = model.actions.filter((a) => a.pod === name && (a.kind === 'exec' || a.kind === 'logs')).slice(-4);
  const out = $('#output');
  const text = output.map((a) => (a.kind === 'exec' ? `$ ${a.command}\n${a.output}${a.code ? `(exit ${a.code})\n` : ''}` : `── logs ──\n${a.output}`)).join('\n');
  if (out.textContent !== text) {
    out.textContent = text;
    out.scrollTop = out.scrollHeight;
  }
  out.hidden = !text;
}

export function renderTop(model, replay) {
  const state = model.state;
  if (!state) return;
  const { replicas, maxReplicas } = state.cluster;
  $('#replicas').textContent = String(replicas);
  $('#down').disabled = replay || replicas <= 0;
  $('#up').disabled = replay || replicas >= maxReplicas;
  $('#machine').disabled = replay;
  $('#problems').textContent = state.errors?.join(' · ') ?? '';
}

// The names over things. An element is kept for each, and one that would cover another more important is hidden.
const tags = new Map();
export function renderLabels(labels, model, selected, choose, sample) {
  const layer = $('#labels');
  const seen = new Set();
  const placed = [];
  const rank = (l) => (l.id === selected ? 0 : { point: 1, restored: 2, virtual: 3, machine: 5, service: 4, server: 6 }[l.kind]);
  for (const l of [...labels].sort((a, b) => rank(a) - rank(b))) {
    let el = tags.get(l.id);
    if (!el) {
      el = h('button', { class: 'tag', tabindex: '-1', onclick: () => choose(l.id.startsWith('pod:') || l.id !== 'point' ? l.id : 'point') }, h('b'), h('span'));
      tags.set(l.id, el);
      layer.append(el);
    }
    seen.add(l.id);
    let head = '';
    let sub = '';
    let cls = l.kind;
    if (l.kind === 'point') { head = 'the point'; sub = model.state?.points[0]?.point ?? ''; }
    else if (l.kind === 'service') { const s = l.entry.service; head = s.name; sub = s.ingress?.[0] ?? `sends to ${s.pods.length}`; }
    else if (l.kind === 'machine') { const p = l.entry.pod; head = p.name; sub = p.phase === 'Running' ? `its own machine${p.marks.running ? ` · ${sec(between(p.marks, 'created', 'running'))}` : ''}` : p.reason || p.phase; }
    else {
      const e = l.entry;
      head = l.kind === 'virtual' ? 'virtax' : e.name;
      if (l.kind === 'virtual') sub = 'pods as machines';
      else if (l.kind === 'server') sub = 'server';
      else {
        const m = e.claim?.marks ?? {};
        if (e.deleting) sub = 'removing';
        else if (e.node?.ready) { sub = m.ready ? `Ready in ${sec(between(m, 'created', 'ready'))}${sample ? ' (sample)' : ''}` : 'Ready'; cls += ' done'; }
        else sub = m.registered ? 'joined, getting ready' : m.launched ? 'machine made, joining' : 'restoring from the point';
        if (e.pods > 9) sub += ` · ${e.pods} pods`;
      }
    }
    if (el.children[0].textContent !== head) el.children[0].textContent = head;
    if (el.children[1].textContent !== sub) el.children[1].textContent = sub;
    el.className = `tag ${cls}${l.id === selected ? ' chosen' : ''}`;
    const w = Math.max(head.length * 8, sub.length * 6.6) + 22;
    const box = { x: l.x - w / 2, y: l.y - 20, w, h: 40 };
    // Not under the header, or under the film's bars.
    const top = $('#top').getBoundingClientRect();
    const roof = top.bottom;
    const hidden = !l.seen || box.y < roof || placed.some((p) => box.x < p.x + p.w && box.x + box.w > p.x && box.y < p.y + p.h && box.y + box.h > p.y);
    el.style.visibility = hidden ? 'hidden' : '';
    if (!hidden) {
      placed.push(box);
      el.style.transform = `translate(-50%,-50%) translate(${l.x.toFixed(1)}px,${l.y.toFixed(1)}px)`;
    }
  }
  for (const [id, el] of tags) if (!seen.has(id)) { el.remove(); tags.delete(id); }
}

// Captions: each stays long enough to be read; what matters less gives way when there is a queue.
const queue = [];
let until = 0;
const weight = { 'node-ready': 3, restore: 3, scale: 3, action: 2, 'pod-running': 2, pod: 1, 'node-gone': 3, gateway: 2, intro: 4 };
export function say(text, type) {
  if (!text || queue.at(-1)?.text === text) return;
  queue.push({ text, w: weight[type] ?? 0 });
  while (queue.length > 3) queue.splice(queue.findIndex((q) => q.w === Math.min(...queue.map((x) => x.w))), 1);
}
export function captions(now) {
  const el = $('#caption');
  if (now < until) return;
  const next = queue.shift();
  if (next) {
    el.textContent = next.text;
    el.classList.add('shown');
    until = now + (queue.length ? 2200 : 4200);
  } else el.classList.remove('shown');
}
export function hush() {
  queue.length = 0;
  until = 0;
}
