// The page: one model, fed by a running console or by a recording, drawn as a world and as plain panels.
import './styles.css';
import { $ } from './dom.js';
import { createModel, apply, describe } from './reducer.js';
import { parseRecording, schedule, indexAt } from './replay.js';
import { takeToken, live } from './source.js';
import { createWorld } from './world.js';
import * as hud from './hud.js';

const params = new URLSearchParams(location.search);
const replay = params.has('replay') || Boolean(window.__VX_RECORDING__);
const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
let model = createModel();
let selected = null;
let call = null;
let sample = false;
let world = null;
let player = null;
let dirty = true;

function toast(text) {
  const el = $('#toast');
  el.textContent = text;
  el.hidden = !text;
  clearTimeout(toast.timer);
  if (text) toast.timer = setTimeout(() => { el.hidden = true; }, 6000);
}

function choose(id) {
  selected = id;
  world?.focus(id);
  dirty = true;
}

// ---- messages

function take(message, animate = true) {
  const happened = apply(model, message);
  model.animate = animate && !reduced && !document.hidden;
  if (message.event === 'state') world?.sync(model);
  if (animate) {
    for (const event of happened) {
      world?.happen(event);
      hud.say(describe(event), event.type);
    }
  }
  dirty = true;
}

function draw() {
  hud.renderRoster(model, selected, choose);
  hud.renderTimeline(model, sample);
  hud.renderDetail(model, selected, { replay });
  hud.renderTop(model, replay);
}

// ---- actions

async function act(path, body) {
  if (!call) return;
  try {
    toast('');
    await call(path, body);
  } catch (error) {
    toast(error.message);
  }
}
const scale = (by) => {
  const c = model.state?.cluster;
  const to = c ? Math.min(c.maxReplicas, Math.max(0, c.replicas + by)) : null;
  if (c && to !== c.replicas) act('api/scale', { replicas: to });
};
const chosenPod = () => model.state?.pods.find((p) => `pod:${p.uid}` === selected && p.actions);
const logs = () => chosenPod() && act(`api/logs?pod=${encodeURIComponent(chosenPod().name)}`);
function remove() {
  const button = $('#delete');
  if (!chosenPod() || button.disabled) return;
  if (!button.dataset.armed) {
    button.dataset.armed = '1';
    button.textContent = 'Press again to delete';
    return;
  }
  button.dataset.armed = '';
  button.textContent = 'Delete pod';
  act('api/delete', { pod: chosenPod().name });
}

// ---- replay

function seek(t) {
  const index = indexAt(player.times, t);
  player.t = t;
  if (index < player.index) {
    model = createModel();
    world?.reset();
    hud.hush();
    player.index = -1;
  }
  while (player.index < index) take(player.entries[++player.index], false);
  dirty = true;
}

function load(text) {
  const { header, entries } = parseRecording(text);
  sample = header.sample;
  model = createModel();
  world?.reset();
  hud.hush();
  const times = schedule(entries);
  player = { entries, times, index: -1, t: 0, playing: false, speed: 1, end: times.at(-1) ?? 0 };
  $('#scrub').max = String(player.end);
  const badge = $('#mode');
  badge.textContent = sample ? 'SAMPLE replay · invented data' : `Replay · recorded ${header.recordedAt?.slice(0, 16).replace('T', ' ') ?? ''} UTC`;
  badge.className = sample ? 'sample' : 'replayed';
  $('#title-note').textContent = sample
    ? 'What follows is a SAMPLE: an invented run that shows what the console does. None of its numbers was measured.'
    : 'What follows was recorded from a real cluster. Long waits are shortened; the times shown are the recorded ones.';
  seek(0);
}

function play(on) {
  if (!player) return;
  if (on && player.t >= player.end) seek(0);
  player.playing = on;
  $('#play').textContent = on ? 'Pause' : 'Play';
  $('#play').setAttribute('aria-pressed', String(on));
}

// ---- the tour: the camera directs itself, the frame narrows like a film's

function tour(on) {
  document.body.classList.toggle('cine', on && Boolean(world));
  $('#tour').setAttribute('aria-pressed', String(on));
  if (on) {
    choose(null);
    setDirector(true);
    if (replay) {
      if (player.t > 1000 && player.t >= player.end) seek(0);
      play(true);
    }
    world?.shot('point', 4);
    const p = model.state?.points[0];
    if (p) hud.say(`This is a point: one node’s memory and disks, captured once. Nodes are restored from it.`, 'intro');
  }
  layout();
}

function setDirector(on) {
  world?.setDirector(on && !reduced);
  $('#director').setAttribute('aria-pressed', String(on && !reduced));
}

function board(on) {
  document.body.classList.toggle('board', on);
  $('#board').setAttribute('aria-pressed', String(on));
  layout();
}

function layout() {
  if (!world) return;
  const wide = window.innerWidth > 900;
  const cine = document.body.classList.contains('cine');
  world.setInset({
    left: wide && !cine ? 260 : 0,
    right: wide && !$('#detail').hidden ? 340 : 0,
    top: 56,
    bottom: cine ? 90 : $('#timeline').offsetHeight,
  });
}

function showTitle(on) {
  $('#title').hidden = !on;
  document.body.classList.toggle('titled', on);
}

function begin() {
  showTitle(false);
  tour(true);
}

// ---- keyboard

function step(by) {
  const items = [...document.querySelectorAll('#roster [data-id]')];
  if (!items.length) return;
  let i = items.findIndex((e) => e.dataset.id === selected);
  i = i < 0 ? (by > 0 ? 0 : items.length - 1) : (i + by + items.length) % items.length;
  choose(items[i].dataset.id);
  draw();
  const next = [...document.querySelectorAll('#roster [data-id]')].find((e) => e.dataset.id === selected);
  next?.focus();
}

const keys = {
  ArrowDown: () => step(1), ArrowUp: () => step(-1),
  Escape: () => { if (!$('#help').hidden) $('#help').hidden = true; else if (!$('#title').hidden) begin(); else if (selected) choose(null); else if (document.body.classList.contains('cine')) tour(false); },
  '+': () => scale(1), '=': () => scale(1), '-': () => scale(-1),
  m: () => act('api/machines', {}), l: logs, x: remove,
  e: () => { if (chosenPod()) $('#command').focus(); },
  v: () => board(!document.body.classList.contains('board')),
  c: () => setDirector(!world?.director),
  t: () => { showTitle(false); tour(!document.body.classList.contains('cine')); },
  ' ': () => replay && play(!player.playing),
  '?': () => { $('#help').hidden = !$('#help').hidden; },
};

addEventListener('keydown', (e) => {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  if (e.target.matches('input[type=text]')) { if (e.key === 'Escape') e.target.blur(); return; }
  // Space and the arrows keep their own meaning on a control that has one.
  if (e.key === ' ' && e.target.matches('button, input')) return;
  if (e.target.matches('input[type=range]') && e.key.startsWith('Arrow')) return;
  const run = keys[e.key] ?? keys[e.key.toLowerCase()];
  if (run) { e.preventDefault(); run(); }
});

// ---- start

$('#up').addEventListener('click', () => scale(1));
$('#down').addEventListener('click', () => scale(-1));
$('#machine').addEventListener('click', () => act('api/machines', {}));
$('#tour').addEventListener('click', () => keys.t());
$('#board').addEventListener('click', () => keys.v());
$('#director').addEventListener('click', () => keys.c());
$('#help-button').addEventListener('click', () => keys['?']());
$('#close-help').addEventListener('click', () => keys['?']());
$('#close').addEventListener('click', () => choose(null));
$('#logs').addEventListener('click', logs);
$('#delete').addEventListener('click', remove);
$('#exec').addEventListener('submit', (e) => {
  e.preventDefault();
  const command = $('#command').value.trim();
  if (command && chosenPod()) act('api/exec', { pod: chosenPod().name, command });
});
$('#restores').addEventListener('choose', (e) => choose(e.detail));
$('#begin').addEventListener('click', begin);

try {
  world = createWorld($('#world'), { reduced, keepQuality: params.has('hq'), onPick: choose });
} catch (error) {
  console.warn('no 3D here:', error.message);
  board(true);
  $('#board').hidden = $('#tour').hidden = $('#director').hidden = true;
}
setDirector(true);

if (replay) {
  document.body.classList.add('replaying');
  $('#player').hidden = false;
  $('#play').addEventListener('click', () => play(!player.playing));
  $('#scrub').addEventListener('input', (e) => { play(false); seek(Number(e.target.value)); });
  $('#speed').addEventListener('click', (e) => {
    player.speed = player.speed >= 4 ? 1 : player.speed * 2;
    e.target.textContent = `${player.speed}×`;
  });
  $('#open').addEventListener('change', async (e) => {
    try { load(await e.target.files[0].text()); play(true); } catch (error) { toast(error.message); }
  });
  try {
    load(window.__VX_RECORDING__ ?? await (await fetch('replay.jsonl')).text());
    showTitle(true);
  } catch (error) {
    toast(`The recording could not be read: ${error.message}`);
  }
} else {
  const badge = $('#mode');
  const token = takeToken();
  const status = (s) => {
    badge.textContent = { open: 'Live', lost: 'Reconnecting…', token: 'No access' }[s];
    badge.className = s;
    if (s === 'token') toast('Open the address vx-console printed: it carries this run’s token.');
  };
  badge.textContent = 'Connecting…';
  call = live(token, (message) => take(message), status);
}

addEventListener('resize', layout);
let last = performance.now();
let detailShown = false;
function loop(now) {
  // The replay keeps real time however slowly the frames come; the world's motion takes smaller steps.
  const elapsed = Math.min(1, Math.max(0, (now - last) / 1000));
  last = now;
  if (player?.playing) {
    const t = Math.min(player.end, player.t + elapsed * 1000 * player.speed);
    const index = indexAt(player.times, t);
    player.t = t;
    while (player.index < index) take(player.entries[++player.index]);
    if (t >= player.end) {
      play(false);
      world?.shot('wide', 1e9);
    }
  }
  if (player) {
    $('#scrub').value = String(player.t);
    $('#clock').textContent = `${(player.t / 1000).toFixed(0)} / ${(player.end / 1000).toFixed(0)} s`;
  }
  if (dirty) {
    dirty = false;
    draw();
    if (detailShown !== !$('#detail').hidden) { detailShown = !$('#detail').hidden; layout(); }
  }
  hud.captions(now);
  if (world && !document.body.classList.contains('board')) {
    world.frame(elapsed);
    hud.renderLabels(world.labels(), model, selected, choose, sample);
  }
  requestAnimationFrame(loop);
}
layout();
requestAnimationFrame(loop);
