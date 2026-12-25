// The page: one model, fed by a running console or by a recording, drawn as a world and as plain panels.
import './styles.css';
import { $ } from './dom.js';
import { createModel, apply, podKey } from './reducer.js';
import { parseRecording, indexAt } from './replay.js';
import { compose, beatAt, beatsFor, restore, createQueue, recorded } from './film.js';
import { createScaler, createArm } from './controls.js';
import { takeToken, live } from './source.js';
import { createWorld } from './world.js';
import * as hud from './hud.js';
import raceData from './race-data.json';
import { createRace } from './race.js';

const params = new URLSearchParams(location.search);
// ?race goes straight to the race. The recorded tour is its second part, played only if asked for.
const replay = params.has('replay') || params.has('race') || Boolean(window.__VX_RECORDING__);
const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
const phone = window.matchMedia('(max-width: 900px), (max-height: 500px)');
let model = createModel();
let selected = null;
let call = null;
let sample = false;
let world = null;
let player = null;
let dirty = true;
let cut = true;
let dismissed = false; // the end card was put away
const queue = createQueue();
const shown = new Map(); // in a replay, what the panel says about a pod that was asked of it

function toast(text) {
  const el = $('#toast');
  el.textContent = text;
  el.hidden = !text;
  clearTimeout(toast.timer);
  if (text) toast.timer = setTimeout(() => { el.hidden = true; }, 6000);
}

const inCine = () => document.body.classList.contains('cine');

function choose(id) {
  selected = id;
  arm.clear();
  shown.clear();
  sheet(false);
  if (id) world?.focus(id);
  else world?.release();
  dirty = true;
}

// ---- messages

function take(message, animate = true) {
  const happened = apply(model, message);
  model.animate = animate && !reduced && !document.hidden;
  if (message.event === 'state') {
    world?.sync(model);
    scaler.seen(model.state.cluster);
  }
  if (animate) for (const event of happened) world?.happen(event);
  if (!replay) narrate(happened);
  dirty = true;
}

// ---- live: the same beats, played as they come

let gathering = [];
function narrate(happened) {
  const now = performance.now();
  for (const e of happened) {
    if (e.type === 'restore') {
      // Nodes claimed together share one shot: wait a moment for the others.
      if (!gathering.length) setTimeout(() => { queue.push([restore(gathering)], performance.now()); gathering = []; }, 1600);
      gathering.push({ name: e.name });
    } else if (e.type === 'node-ready') {
      const row = model.rows.get(e.name);
      const src = row.ready.src === 'api' || row.created.src === 'api' ? 'api' : 'seen';
      const waiting = gathering.find((g) => g.name === e.name);
      const beat = queue.find((b) => b.kind === 'restore' && b.nodes.includes(e.name));
      const seen = row.nodeReady;
      const node = seen && { seconds: Math.round((seen.at - row.created.at) / 100) / 10, src: seen.src === 'api' || row.created.src === 'api' ? 'api' : 'seen' };
      if (waiting) Object.assign(waiting, { seconds: e.seconds, src, node });
      else if (beat) {
        const t = beat.timers.find((x) => x.name === e.name);
        const age = beat.at === undefined ? 0 : now - beat.at;
        // Live, the time has really passed: the measured value is shown at once.
        Object.assign(t, { seconds: e.seconds, src, node, settle: age });
        beat.hold = Math.max(beat.hold, age + 2700);
      } else queue.push(beatsFor([e]), now);
    }
  }
  queue.push(beatsFor(happened.filter((e) => !['restore', 'node-ready'].includes(e.type))), now);
}

function liveBeat(now) {
  const beat = queue.tick(now);
  // A restore is not left before its nodes are Ready, for as long as half a minute.
  if (beat?.kind === 'restore' && beat.timers.some((t) => t.seconds === null) && now - beat.at > beat.hold - 1500 && beat.hold < 30_000) beat.hold += 500;
  return beat;
}

function draw() {
  hud.renderRoster(model, selected);
  hud.renderTimeline(model, sample);
  const pod = chosenPod();
  hud.renderDetail(model, selected, { replay, shown: pod && shown.get(podKey(pod)), armed: arm.armed(selected) });
  hud.renderTop(model, replay);
}

// ---- actions

async function act(path, body) {
  if (!call) return false;
  try {
    toast('');
    await call(path, body);
    return true;
  } catch (error) {
    toast(error.message);
    return false;
  }
}
const scaler = createScaler(async (replicas) => { if (!await act('api/scale', { replicas })) scaler.failed(); });
const arm = createArm(4000);
const readOnly = 'This is a replay, so it is read-only: nothing is scaled, made or deleted.';
const scale = (by) => {
  if (replay) return toast(readOnly);
  const c = model.state?.cluster;
  if (c) scaler.by(c, by);
};
const newMachine = () => (replay ? toast(readOnly) : act('api/machines', {}));
const chosenPod = () => model.state?.pods.find((p) => `pod:${p.uid}` === selected && p.actions);

// In a replay the panel shows what was recorded of the pod instead of doing anything.
function answer(pod, ask) {
  const name = podKey(pod);
  const held = recorded(player.entries, name);
  if (ask === 'logs') {
    shown.set(name, held.logs.length ? `Read-only replay. The logs as they were recorded:\n\n${hud.transcript(held.logs.at(-1))}` : `Read-only replay: this recording holds no logs of ${pod.name}.`);
  } else if (ask === 'exec') {
    shown.set(name, `Read-only replay: your command was not run.\n${held.exec.length ? `What was run in ${pod.name} while recording:\n\n${held.exec.map(hud.transcript).join('\n')}` : `No command was run in ${pod.name} while recording.`}`);
  } else {
    shown.set(name, `Read-only replay: nothing was deleted.\n${held.deletedAt === null ? `The recording ends with ${pod.name} still there.` : `In the recording ${pod.name} is deleted later on.`}`);
  }
  dirty = true;
}

function logs() {
  const pod = chosenPod();
  if (!pod) return;
  if (replay) answer(pod, 'logs');
  else act(`api/logs?pod=${encodeURIComponent(pod.name)}`);
}

function remove() {
  const pod = chosenPod();
  if (!pod) return;
  if (replay) return answer(pod, 'delete');
  if (arm.press(selected)) act('api/delete', { pod: pod.name });
  else setTimeout(() => { dirty = true; }, 4100);
  dirty = true;
}

// ---- replay

function seek(t) {
  const index = indexAt(player.film.times, t);
  player.t = t;
  if (index < player.index) {
    model = createModel();
    world?.reset();
    player.index = -1;
  }
  while (player.index < index) take(player.entries[++player.index], false);
  cut = true;
  dismissed = false;
  dirty = true;
}

function load(text) {
  const { header, entries } = parseRecording(text);
  sample = header.sample;
  model = createModel();
  world?.reset();
  shown.clear();
  const film = compose(entries);
  player = { entries, film, index: -1, t: 0, playing: false, speed: 1, end: film.duration };
  $('#scrub').max = String(player.end);
  hud.ending(film.beats.at(-1).summary, sample, raceData);
  const badge = $('#mode');
  badge.textContent = sample ? 'SAMPLE replay · invented data' : `Replay · recorded ${header.recordedAt?.slice(0, 16).replace('T', ' ') ?? ''} UTC`;
  badge.className = sample ? 'sample' : 'replayed';
  $('#title-note').textContent = sample
    ? 'The optional second part is a SAMPLE: an invented run that shows what the console does. None of its numbers was measured.'
    : 'The optional second part is a recording of the console on a real cluster. Long waits are shortened; the times shown are the recorded ones.';
  seek(0);
}

function play(on) {
  if (!player) return;
  if (on && player.t >= player.end) seek(0);
  if (on) { world?.release(); dismissed = false; }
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
      if (player.t >= player.end - 1) seek(0);
      play(true);
    }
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
  sheet(false);
  layout();
}

// On a narrow screen the list of the cluster is a sheet that comes up from below.
function sheet(on) {
  document.body.classList.toggle('sheet', on);
  $('#sheet').setAttribute('aria-expanded', String(on));
}

// layout tells the world what the panels cover, and puts the caption above what is docked at the bottom.
function layout() {
  const narrow = phone.matches;
  const titled = !$('#title').hidden;
  const bars = inCine() && !narrow ? window.innerHeight * 0.07 : 0;
  const dock = $('#timeline').offsetHeight + bars + 10;
  document.documentElement.style.setProperty('--dock', `${Math.round(dock)}px`);
  if (world) {
    world.setInset(titled
      ? { left: narrow ? 0 : window.innerWidth * 0.42, right: 0, top: 0, bottom: narrow ? window.innerHeight * 0.5 : 0 }
      : {
        left: !narrow && !inCine() ? 260 : 0,
        right: !narrow && !$('#detail').hidden ? 340 : 0,
        top: bars + $('#top').offsetHeight,
        bottom: dock + (narrow ? 56 : 70),
      });
  }
  hud.measure();
}

function showTitle(on) {
  $('#title').hidden = !on;
  document.body.classList.toggle('titled', on);
  layout();
}

// ---- the race that opens the replay

let race = null;
function endRace(then) {
  if (!race) return;
  race.destroy();
  race = null;
  document.body.classList.remove('racing');
  showTitle(false);
  tour(then);
}
// It holds its last frame, on forking, until something is chosen.
function startRace() {
  race?.destroy();
  play(false);
  showTitle(false);
  document.body.classList.add('racing');
  race = createRace({ reduced, onTour: () => endRace(true), onClose: () => endRace(false) });
}

function begin() {
  seek(0);
  startRace();
}

// ---- keyboard

function step(by) {
  const items = [...document.querySelectorAll('#roster [data-choose]')];
  if (!items.length) return;
  let i = items.findIndex((e) => e.dataset.choose === selected);
  i = i < 0 ? (by > 0 ? 0 : items.length - 1) : (i + by + items.length) % items.length;
  choose(items[i].dataset.choose);
  draw();
  items[i].focus();
}

const keys = {
  ArrowDown: () => step(1), ArrowUp: () => step(-1),
  Escape: () => {
    if (!$('#help').hidden) $('#help').hidden = true;
    else if (!$('#title').hidden) begin();
    else if (document.body.classList.contains('sheet')) sheet(false);
    else if (selected) choose(null);
    else if (inCine()) tour(false);
  },
  '+': () => scale(1), '=': () => scale(1), '-': () => scale(-1),
  m: newMachine, l: logs, x: remove,
  e: () => { if (chosenPod()) $('#command').focus(); },
  v: () => board(!document.body.classList.contains('board')),
  c: () => setDirector(!world?.director),
  t: () => { showTitle(false); tour(!inCine()); },
  ' ': () => replay && play(!player.playing),
  '?': () => { $('#help').hidden = !$('#help').hidden; },
};
const once = new Set([scale, newMachine, logs, remove]);

addEventListener('keydown', (e) => {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  // During the race the page behind it is not steered.
  if (race) {
    if (e.key === 'Escape') race.skip();
    else if (e.key === ' ' && !e.target.matches('button')) { e.preventDefault(); race.pause(); }
    return;
  }
  if (e.target.matches('input[type=text]')) { if (e.key === 'Escape') e.target.blur(); return; }
  // Space and the arrows keep their own meaning on a control that has one.
  if (e.key === ' ' && e.target.matches('button, input')) return;
  if (e.target.matches('input[type=range]') && e.key.startsWith('Arrow')) return;
  const key = keys[e.key] ? e.key : e.key.toLowerCase();
  const run = keys[key];
  if (!run) return;
  e.preventDefault();
  // A key held down is one press where a press does something to the cluster.
  if (e.repeat && ('+=-mlx '.includes(key) || once.has(run))) return;
  run();
});

// ---- start

$('#up').addEventListener('click', () => scale(1));
$('#down').addEventListener('click', () => scale(-1));
$('#machine').addEventListener('click', newMachine);
$('#tour').addEventListener('click', () => keys.t());
$('#board').addEventListener('click', () => keys.v());
$('#director').addEventListener('click', () => keys.c());
$('#sheet').addEventListener('click', () => sheet(!document.body.classList.contains('sheet')));
$('#help-button').addEventListener('click', () => keys['?']());
$('#close-help').addEventListener('click', () => keys['?']());
$('#close').addEventListener('click', () => choose(null));
$('#logs').addEventListener('click', logs);
$('#delete').addEventListener('click', remove);
$('#exec').addEventListener('submit', (e) => {
  e.preventDefault();
  const command = $('#command').value.trim();
  const pod = chosenPod();
  if (!command || !pod) return;
  if (replay) answer(pod, 'exec');
  else act('api/exec', { pod: pod.name, command });
});
for (const list of ['#roster', '#restores']) {
  $(list).addEventListener('click', (e) => {
    const item = e.target.closest('[data-choose]');
    if (item) choose(item.dataset.choose);
    draw();
  });
}
$('#begin').addEventListener('click', begin);
$('#again').addEventListener('click', begin);
$('#explore').addEventListener('click', () => { dismissed = true; tour(false); });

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
  $('#scrub').addEventListener('input', (e) => { play(false); world?.release(); seek(Number(e.target.value)); });
  $('#speed').addEventListener('click', (e) => {
    player.speed = player.speed >= 4 ? 1 : player.speed * 2;
    e.target.textContent = `${player.speed}×`;
  });
  $('#open').addEventListener('change', async (e) => {
    try { load(await e.target.files[0].text()); play(true); } catch (error) { toast(error.message); }
  });
  try {
    load(window.__VX_RECORDING__ ?? await (await fetch('replay.jsonl')).text());
    if (params.has('race')) startRace();
    else showTitle(true);
  } catch (error) {
    toast(`The recording could not be read: ${error.message}`);
  }
} else {
  const badge = $('#mode');
  const token = takeToken();
  const status = (s, why) => {
    badge.textContent = { open: 'Live', lost: 'Reconnecting…', token: 'No access', refused: 'Refused' }[s];
    badge.className = s;
    if (s === 'token') toast('Open the address vx-console printed: it carries this run’s token.');
    if (s === 'refused') toast(`The console refused this page: ${why}.`);
  };
  badge.textContent = 'Connecting…';
  call = live(token, (message) => take(message), status);
}

addEventListener('resize', layout);
let last = performance.now();
let detailShown = false;
let playing = null;
function loop(now) {
  // The replay keeps real time however slowly the frames come; the world's motion takes smaller steps.
  const elapsed = Math.min(1, Math.max(0, (now - last) / 1000));
  last = now;
  if (player?.playing) {
    const t = Math.min(player.end, player.t + elapsed * 1000 * player.speed);
    const index = indexAt(player.film.times, t);
    player.t = t;
    while (player.index < index) take(player.entries[++player.index]);
    if (t >= player.end) play(false);
  }
  if (player) {
    $('#scrub').value = String(player.t);
    $('#clock').textContent = `${(player.t / 1000).toFixed(0)} / ${(player.end / 1000).toFixed(0)} s`;
  }
  const titled = !$('#title').hidden;
  const beat = player ? beatAt(player.film.beats, player.t) : liveBeat(now);
  const age = beat ? (player ? player.t - beat.at : now - beat.at) : 0;
  let moved = false;
  if (dirty) {
    dirty = false;
    draw();
    moved = true;
    if (detailShown !== !$('#detail').hidden) { detailShown = !$('#detail').hidden; layout(); }
  }
  moved = hud.caption(titled ? '' : beat?.caption ?? '') || moved;
  moved = hud.timers(titled ? null : beat, age, sample, player?.speed) || moved;
  const end = beat?.kind === 'end' && !titled && !dismissed && age > 1500;
  if ($('#ending').hidden === end) {
    $('#ending').hidden = !end;
    document.body.classList.toggle('ended', end);
    moved = true;
  }
  if (beat !== playing) { playing = beat; moved = true; }
  if (moved) hud.measure();
  race?.frame(elapsed);
  if (world && !race && !document.body.classList.contains('board')) {
    world.frame(elapsed, { beat, age, tour: inCine(), cut });
    cut = false;
    // In the tour only what the beat is about is named; over a card, a timer or the end, nothing is.
    let only = null;
    if (inCine()) only = new Set(!beat || ['restore', 'exec', 'logs', 'end'].includes(beat.kind) ? [] : beat.kind === 'intro' ? ['point'] : [...beat.pods, ...(['born', 'machine-running'].includes(beat.kind) ? [] : beat.nodes)]);
    hud.renderLabels(world.labels(), { model, selected, choose, sample, only });
  }
  requestAnimationFrame(loop);
}
// For looking at it from outside: what is held, and which beat is on screen.
window.__vx = { race: () => race, info: () => world?.info(), view: () => world?.view(), beats: () => player?.film.beats, seek: (t) => { play(false); world?.release(); seek(t); }, play };
layout();
requestAnimationFrame(loop);
