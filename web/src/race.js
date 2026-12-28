// The opening act: cold replicas against forked ones, their memory, and a sleeping one woken. It has a canvas
// and words of its own over the page; race-story.js says what is shown when. The flight, the warming glow and the
// request's light are illustration; the numbers are from race-data.json, made from the results files.
import * as THREE from 'three';
import { EffectComposer } from 'three/examples/jsm/postprocessing/EffectComposer.js';
import { RenderPass } from 'three/examples/jsm/postprocessing/RenderPass.js';
import { UnrealBloomPass } from 'three/examples/jsm/postprocessing/UnrealBloomPass.js';
import { OutputPass } from 'three/examples/jsm/postprocessing/OutputPass.js';
import * as make from './models.js';
import * as env from './environment.js';
import { h } from './dom.js';
import data from './race-data.json';
import { acts, frameAt, cubes, FAST } from './race-story.js';

const { COLOR } = make;
const V = (x, y, z) => new THREE.Vector3(x, y, z);
const clamp = (x) => Math.min(1, Math.max(0, x));
const ease = (t) => (t < 0.5 ? 4 * t * t * t : 1 - (-2 * t + 2) ** 3 / 2);
const HOT = new THREE.Color('#ff8a2a');
const CHILL = new THREE.Color('#4f7fd6');

function createStage(canvas, reduced) {
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, powerPreference: 'high-performance' });
  renderer.toneMapping = THREE.ACESFilmicToneMapping;
  renderer.toneMappingExposure = 1.1;
  const scene = new THREE.Scene();
  scene.fog = new THREE.FogExp2('#163058', 0.0058);
  const camera = new THREE.PerspectiveCamera(34, 1, 0.5, 900);
  const sky = env.sky();
  const snow = env.snow(400);
  scene.add(sky, env.mountains(), env.ice(), snow);
  scene.add(new THREE.HemisphereLight('#8fb8ff', '#0a1224', 1.5));
  const moon = new THREE.DirectionalLight('#bcd6ff', 1.8);
  moon.position.set(-14, 22, 10);
  const dusk = new THREE.DirectionalLight('#ff9a66', 1.3);
  dusk.position.set(10, 4, -30);
  scene.add(moon, dusk);
  const composer = new EffectComposer(renderer, new THREE.WebGLRenderTarget(1, 1, { type: THREE.HalfFloatType, samples: 4 }));
  composer.addPass(new RenderPass(scene, camera));
  composer.addPass(new UnrealBloomPass(new THREE.Vector2(256, 256), 0.42, 0.5, 0.9));
  composer.addPass(new OutputPass());

  const group = (...children) => {
    const g = new THREE.Group();
    g.add(...children);
    scene.add(g);
    return g;
  };
  const glow = (color, k = 2, extra) => new THREE.MeshBasicMaterial({ color: color.clone().multiplyScalar(k), toneMapped: false, ...extra });
  const flat = (geometry, color, k, extra) => {
    const m = new THREE.Mesh(geometry, glow(color, k, { transparent: true, side: THREE.DoubleSide, depthWrite: false, ...extra }));
    m.rotation.x = -Math.PI / 2;
    return m;
  };

  // The line between the lanes.
  const divider = flat(new THREE.PlaneGeometry(0.06, 40), COLOR.ice, 0.8, { opacity: 0.45 });
  divider.position.set(0, 0.03, -6);
  scene.add(divider);

  const n = data.warm.replicas;
  const PODS = Array.from({ length: n }, (_, i) => i);
  const pod = () => {
    const m = make.machine();
    const ring = new THREE.Mesh(new THREE.BufferGeometry(), glow(COLOR.warm, 1.7, { transparent: true, side: THREE.DoubleSide, depthWrite: false }));
    ring.rotation.x = -Math.PI / 2;
    const track = flat(new THREE.RingGeometry(1.18, 1.34, 64), COLOR.slate, 1, { opacity: 0.55 });
    const fill = new THREE.Mesh(new THREE.CylinderGeometry(0.47, 0.47, 1, 24), glow(HOT, 1.1, { transparent: true, opacity: 0.5, depthWrite: false }));
    const wave = flat(new THREE.RingGeometry(0.9, 1, 64), COLOR.warm, 2);
    scene.add(m, ring, track, fill, wave);
    return { m, ring, track, fill, wave, sweep: -1 };
  };
  const cold = PODS.map(pod);
  const forked = PODS.map(pod);

  // The frozen point the clones split from.
  const crystal = make.point();
  crystal.scale.setScalar(0.52);
  scene.add(crystal);
  const trails = forked.map(() => {
    const p = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(36 * 3), 3)),
      new THREE.PointsMaterial({ color: COLOR.ice.clone().multiplyScalar(2), size: 0.22, transparent: true, opacity: 0.8, toneMapped: false, depthWrite: false }));
    p.frustumCulled = false;
    scene.add(p);
    return p;
  });

  // Memory, as cubes.
  const CUBE_GEOMETRY = new THREE.BoxGeometry(0.62, 0.62, 0.62);
  const EDGES = new THREE.EdgesGeometry(CUBE_GEOMETRY);
  const pile = (mib, color, emissive) => {
    const { count, part, whole } = cubes(mib);
    const body = new THREE.InstancedMesh(CUBE_GEOMETRY, new THREE.MeshStandardMaterial({ color, emissive: color, emissiveIntensity: emissive, roughness: 0.35, metalness: 0.3 }), count);
    const lines = Array.from({ length: count }, () => new THREE.LineSegments(EDGES, new THREE.LineBasicMaterial({ color: '#ffffff', transparent: true, opacity: 0.32 })));
    const object = group(body, ...lines);
    return { object, body, lines, count, part, whole, mib };
  };
  const coldPile = pile(data.cold.mib, new THREE.Color('#3f74d9'), 0.28);
  const warmPile = pile(data.warm.mib, new THREE.Color('#ff9a2e'), 0.75);

  // The sleeper, its caller, and the request.
  const sleeper = pod();
  const caller = make.beacon(false);
  scene.add(caller);
  const packet = new THREE.Mesh(new THREE.SphereGeometry(0.28, 20, 14), glow(COLOR.route, 3));
  const wire = new THREE.Line(new THREE.BufferGeometry(), new THREE.LineBasicMaterial({ color: COLOR.route, transparent: true, opacity: 0.45 }));
  wire.frustumCulled = false;
  const halo = flat(new THREE.RingGeometry(0.9, 1, 64), COLOR.warm, 2);
  scene.add(packet, wire, halo);

  let tall = false;
  let short = false;
  let width = 1;
  let height = 1;
  function resize() {
    width = canvas.clientWidth || 1;
    height = canvas.clientHeight || 1;
    tall = width / height < 0.9;
    short = height < 500;
    const ratio = Math.min(window.devicePixelRatio, 1.5);
    renderer.setPixelRatio(ratio);
    renderer.setSize(width, height, false);
    composer.setPixelRatio(ratio);
    composer.setSize(width, height);
    camera.aspect = width / height;
    camera.updateProjectionMatrix();
  }

  // The camera stands so that half a width of `half` and half a height of `rise` are in the picture, and the middle
  // of what it looks at is `drop` of the screen's height below the middle: the words are above.
  function look(half, rise, target, pitch, drop, sway) {
    const tan = Math.tan((camera.fov * Math.PI) / 360);
    const d = Math.max(half / (tan * camera.aspect), rise / tan);
    camera.position.set(target.x + Math.sin(sway) * d * 0.6, target.y + Math.sin(pitch) * d, target.z + Math.cos(pitch) * d);
    camera.lookAt(target);
    camera.setViewOffset(width, height, 0, -drop * height, width, height);
    camera.updateProjectionMatrix();
  }

  const laneX = () => (tall ? 3.5 : 7.4);
  // Where the ith pod of a lane stands: alone in the middle of it, or two by two.
  const slot = (side, i, of) => (of === 1 ? V(side * laneX(), 2.15, -0.4)
    : V(side * laneX() + ((i % 2) - 0.5) * (tall ? 3.1 : 3.9), 2.15, i < 2 ? 1.6 : -2.6));
  const home = () => V(laneX(), tall ? 5.2 : 1.9, tall ? -9.5 : -8.5);

  function draw(p, at, size, warmth, progress, ready, since, clock) {
    p.m.position.copy(at);
    p.m.scale.setScalar(Math.max(0.001, size * (tall ? 1 : 1.15)));
    const color = ready ? COLOR.warm : CHILL;
    p.m.userData.paint(color.clone().lerp(COLOR.warm, warmth), ready ? 2.1 : 0.8 + 0.25 * Math.sin(clock * 5 + at.x));
    p.track.visible = size > 0.5;
    p.track.position.set(at.x, 0.05, at.z);
    p.ring.visible = size > 0.5 && progress > 0;
    p.ring.position.set(at.x, 0.07, at.z);
    const sweep = Math.round(progress * 180) / 180;
    if (p.ring.visible && sweep !== p.sweep) {
      p.sweep = sweep;
      p.ring.geometry.dispose();
      p.ring.geometry = new THREE.RingGeometry(1.18, 1.34, 64, 1, Math.PI / 2, -Math.PI * 2 * Math.max(0.001, sweep));
    }
    // What has been loaded so far rises inside the glass.
    const level = ready ? 0 : progress * 1.3;
    p.fill.visible = level > 0.01 && size > 0.5;
    p.fill.scale.set(1, Math.max(0.001, level), 1);
    p.fill.position.set(at.x, at.y - 0.65 + level / 2, at.z);
    const w = since / 0.9;
    p.wave.visible = !reduced && ready && w > 0 && w < 1;
    p.wave.position.set(at.x, 0.06, at.z);
    p.wave.scale.setScalar(1 + ease(clamp(w)) * 2.4);
    p.wave.material.opacity = 1 - clamp(w);
  }
  const hide = (p) => { for (const x of [p.m, p.ring, p.track, p.fill, p.wave]) x.visible = false; };
  const show = (p) => { p.m.visible = true; };

  function racing(f, clock) {
    const big = f.replicas === 1 ? 1.5 : 1;
    const sway = reduced ? 0 : Math.sin(f.t * 0.16) * 0.06;
    if (tall) look(7.1, 9, V(0, 2.4, -3), 0.5, 0.09, sway);
    else look(13.8, short ? 7 : 7.6, V(0, 2.4, -3), 0.3, short ? 0.04 : 0.1, sway);
    crystal.visible = true;
    crystal.position.copy(home());
    crystal.userData.set(1, clamp(1 - Math.abs(f.local - f.scaleAt) * 2));
    cold.slice(0, f.replicas).forEach((p, i) => {
      show(p);
      const inn = ease(clamp((f.local - 0.3 - i * 0.12) / 0.7));
      // The cold ones appear at the scale, as dark machines that have everything still to load.
      draw(p, slot(-1, i, f.replicas), big * inn * (f.local < f.scaleAt ? 0.8 : 1), 0, f.cold.progress, f.cold.ready, f.local - f.readyAt, clock);
      p.m.userData.spin(f.cold.ready || reduced ? 0.016 : 0.005);
    });
    const from = home().add(V(0, 2.2, 0.5));
    forked.slice(0, f.replicas).forEach((p, i) => {
      const to = slot(1, i, f.replicas);
      const u = f.local < f.scaleAt ? 0 : reduced ? 1 : ease(clamp(f.forked.progress * (1.12 + i * 0.05) - i * 0.04));
      const curve = new THREE.QuadraticBezierCurve3(from, from.clone().lerp(to, 0.4).add(V(0, 5.5, 3)), to);
      const out = f.forked.ready ? 1 : u;
      const at = curve.getPoint(out);
      if (f.local >= f.scaleAt) { show(p); draw(p, at, big * (0.35 + 0.65 * out), 1, 0, f.forked.ready, f.local - f.scaleAt - f.took, clock); } else hide(p);
      if (f.forked.ready) p.ring.visible = false;
      p.track.visible = f.local >= f.scaleAt;
      p.track.position.set(to.x, 0.05, to.z);
      p.m.userData.spin(0.016);
      const trail = trails[i];
      trail.visible = !reduced && f.local >= f.scaleAt && f.local < f.scaleAt + f.took + 0.5;
      const points = trail.geometry.attributes.position;
      for (let k = 0; k < points.count; k++) {
        const v = curve.getPoint(clamp(out - (k / points.count) * 0.45));
        points.setXYZ(k, v.x, v.y, v.z);
      }
      points.needsUpdate = true;
      trail.material.opacity = 0.85 * clamp(1 - (f.local - f.scaleAt - f.took) * 2);
    });
  }

  const m4 = new THREE.Matrix4();
  function stack(pile_, x, since) {
    pile_.object.visible = true;
    const per = 5;
    const step = 0.72;
    for (let i = 0; i < pile_.count; i++) {
      const col = i % per;
      const row = Math.floor(i / per) % per;
      const layer = Math.floor(i / (per * per));
      // Cubes fall in one after another, the whole pile within 2.6 s.
      const u = reduced ? 1 : clamp((since - (i / coldPile.count) * 2.2) / 0.4);
      const part = i >= pile_.whole ? pile_.part : 1;
      const at = V(x + (col - 2) * step, 0.32 + layer * step + (1 - u * u) * 7 - (1 - part) * 0.31, (2 - row) * step - 0.8);
      const s = u > 0 ? 1 : 0;
      m4.makeScale(s, s * part, s).setPosition(at);
      pile_.body.setMatrixAt(i, m4);
      pile_.lines[i].position.copy(at);
      pile_.lines[i].scale.set(s, s * part, s);
      pile_.lines[i].visible = s > 0;
    }
    pile_.body.instanceMatrix.needsUpdate = true;
    pile_.body.computeBoundingSphere();
  }

  function remembering(f, a) {
    const sway = reduced ? 0 : -0.16 + (f.t - a.memory) * 0.04;
    const x = tall ? 2.7 : 5.6;
    if (tall) look(5.9, 9, V(0, 2.2, -1), 0.5, 0.07, sway);
    else look(11, short ? 6 : 6.6, V(0, 2.6, -1), 0.34, short ? 0.08 : 0.11, sway);
    stack(coldPile, -x, f.t - a.memory - 0.4);
    stack(warmPile, x, f.t - a.memory - 0.4);
  }

  function sleeping(f, a, clock) {
    const since = f.t - a.sleep;
    const at = V(tall ? 1.6 : 3.4, 2.6, 0);
    const from = V(tall ? -3 : -6.5, 2.6, 1);
    const sway = reduced ? 0 : Math.sin(since * 0.3) * 0.05;
    if (tall) look(5.2, 8, V(-0.5, 2.6, 0), 0.34, 0.04, sway);
    else look(10, short ? 4.6 : 5.4, V(0, 2.8, 0), 0.24, short ? 0.1 : 0.11, sway);
    const awake = f.sent && f.travel >= 1;
    const woken = awake ? ease(clamp((f.travel - 1) * 3)) : 0;
    show(sleeper);
    draw(sleeper, at, 1.55, awake ? 1 : 0, 0, awake, since - (a.request - a.sleep) - data.sleep.answered / 2, clock);
    // Asleep it is dim and still, and does not move at all.
    if (!awake) sleeper.m.userData.paint(CHILL, 0.3);
    else sleeper.m.userData.spin(0.02 + 0.02 * woken);
    sleeper.track.visible = false;
    caller.visible = true;
    caller.position.set(from.x, 0, from.z);
    const mouth = from.clone().setY(2.6);
    const curve = new THREE.QuadraticBezierCurve3(mouth, mouth.clone().lerp(at, 0.5).add(V(0, 3, 0)), at.clone());
    wire.visible = true;
    wire.geometry.setFromPoints(curve.getPoints(40));
    packet.visible = f.sent && f.travel < 2;
    packet.position.copy(curve.getPoint(f.travel <= 1 ? f.travel : 2 - f.travel));
    const w = (f.travel - 1) * 1.6;
    halo.visible = !reduced && w > 0 && w < 1;
    halo.position.set(at.x, 0.06, at.z);
    halo.scale.setScalar(1.5 + ease(clamp(w)) * 5);
    halo.material.opacity = 1 - clamp(w);
  }

  function frame(f, a, clock, elapsed) {
    if (!reduced) {
      sky.userData.tick(clock);
      snow.userData.tick(elapsed, clock);
      crystal.userData.rings.forEach((r, i) => { r.rotation.z += elapsed * (i ? -0.2 : 0.35); });
    }
    for (const p of [...cold, ...forked, sleeper]) hide(p);
    for (const x of [crystal, caller, packet, wire, halo, coldPile.object, warmPile.object, ...trails]) x.visible = false;
    divider.visible = f.act !== 'sleep';
    if (f.act === 'memory') remembering(f, a);
    else if (f.act === 'sleep') sleeping(f, a, clock);
    else racing(f, clock);
    composer.render();
  }

  function dispose() {
    scene.traverse((o) => {
      o.geometry?.dispose?.();
      for (const x of [o.material].flat()) x?.dispose?.();
    });
    composer.dispose();
    renderer.dispose();
    renderer.forceContextLoss();
  }

  resize();
  return { frame, resize, dispose };
}

// ---- the words

const lane = (side, name) => {
  const big = h('p', { class: 'r-big' });
  const sub = h('p', { class: 'r-sub' });
  const title = h('h3', {}, name);
  return { el: h('div', { class: `r-lane ${side}` }, title, big, sub), title, big, sub };
};

const set = (el, text) => { if (el.textContent !== text) el.textContent = text; };
// A number with its unit written small.
const figure = (el, value, unit) => {
  if (el.dataset.value === value + unit) return;
  el.dataset.value = value + unit;
  el.replaceChildren(value, ...(unit ? [h('span', {}, unit)] : []));
};

export function createRace({ reduced = false, onTour, onClose }) {
  const canvas = h('canvas', { 'aria-hidden': true });
  const left = lane('left', 'Cold start');
  const right = lane('right', 'Forked');
  const middle = lane('middle', 'Sleeping pod');
  const speed = h('p', { class: 'r-speed' });
  const caption = h('p', { class: 'r-caption', role: 'status' });
  const note = h('p', { class: 'r-note' });
  const skip = h('button', { class: 'r-skip', onclick: () => finish() }, 'Skip');
  const again = h('button', { onclick: () => seek(0) }, 'Watch again');
  const look = h('button', { class: 'r-primary', onclick: () => onClose() }, 'Look around');
  const tour = h('button', { onclick: () => onTour() }, 'Second part: a recorded console tour');
  const buttons = h('div', { class: 'r-buttons', hidden: true }, again, look, tour);
  const what = h('span', {});
  const which = h('b', {});
  const run = h('p', { class: 'r-run' }, which, what);
  const root = h('section', { id: 'race', 'aria-label': 'Cold starts against forked replicas' },
    canvas, run, left.el, right.el, middle.el, speed, h('div', { class: 'r-words' }, caption, note, buttons), skip);
  document.body.append(root);

  let stage = null;
  try { stage = createStage(canvas, reduced); } catch (error) { console.warn('no 3D for the race:', error.message); }
  let t = 0;
  let clock = 0;
  let paused = false;
  const times = () => acts(data);

  function words(f) {
    root.dataset.act = f.act;
    left.el.hidden = right.el.hidden = f.act === 'sleep';
    middle.el.hidden = f.act !== 'sleep';
    const from = f.act === 'ai' ? data.ai : data;
    set(which, `Headstart · measured · run ${from.run} · ${from.date}`);
    const app = { ai: 'AI text-to-speech server (Kokoro-FastAPI)', app: 'Spring PetClinic REST' }[f.act] ?? 'demo app';
    set(what, ` one-server virtax on a GitHub runner${f.act === 'ai' ? '' : ', 8 GB'} · ${app}`);
    if (f.act !== 'sleep' && f.act !== 'memory') {
      const done = f.act === 'ai' ? 'first answer' : 'Ready';
      for (const [l, x, name] of [[left, f.cold, 'Cold start'], [right, f.forked, 'Forked']]) {
        set(l.title, name);
        figure(l.big, x.seconds.toFixed(x.ready ? 2 : 1), 's');
        const doing = l === left ? 'warming up' : 'restoring';
        set(l.sub, f.replicas === 1 ? (x.ready ? done : doing) : x.ready ? `${f.replicas} of ${f.replicas} Ready` : `0 of ${f.replicas} Ready · ${doing}`);
        l.el.classList.toggle('done', x.ready);
      }
    } else if (f.act === 'memory') {
      for (const [l, x, name] of [[left, f.cold, 'Cold: host memory'], [right, f.forked, 'Forked: host memory']]) {
        set(l.title, name);
        figure(l.big, String(x.mib), 'MiB');
        set(l.sub, `${x.each} MiB a replica`);
        l.el.classList.toggle('done', f.grow >= 1);
      }
    } else if (f.act === 'sleep') {
      set(middle.title, f.answered ? 'Woken by the request' : f.sent ? 'Waking' : 'Asleep');
      figure(middle.big, f.sent ? f.seconds.toFixed(2) : 'zzz', f.sent ? 's' : '');
      set(middle.sub, f.answered ? 'request to answer' : f.sent ? 'request on its way' : 'hibernated, still Ready');
      middle.el.classList.toggle('done', f.answered);
    }
    speed.hidden = !f.speed;
    if (f.speed) set(speed, f.speed === 1 ? '1× real time' : `▶▶ ${FAST}× time-lapse`);
    speed.classList.toggle('fast', f.speed === FAST);
    set(caption, f.caption);
    set(note, f.note);
    buttons.hidden = !f.done;
    skip.hidden = f.done;
    root.classList.toggle('over', f.done);
  }

  function render(elapsed) {
    const f = frameAt(data, t);
    words(f);
    stage?.frame(f, times(), clock, elapsed);
  }
  function seek(to) {
    t = to;
    render(0);
  }
  const finish = () => seek(times().duration);
  const resize = () => stage?.resize();
  addEventListener('resize', resize);
  seek(0);

  return {
    frame(elapsed) {
      clock += elapsed;
      if (!paused) t = Math.min(times().duration, t + elapsed);
      render(Math.min(elapsed, 0.25));
    },
    seek(to) { paused = true; seek(to); },
    play() { paused = false; },
    pause() { paused = !paused; },
    // Once to the end of the race, and again to put it away.
    skip() { if (t < times().duration) finish(); else onClose(); },
    times,
    destroy() {
      removeEventListener('resize', resize);
      stage?.dispose();
      root.remove();
    },
  };
}

