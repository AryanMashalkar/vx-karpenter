// The 3D view: it places what the model holds, stages the beat that is playing, and moves the camera to it. Where
// things stand and how they fly is illustration; what exists, its state and every number come from the data.
// What a beat shows depends only on the beat and how old it is, so that scrubbing gives the same picture as playing.
import * as THREE from 'three';
import { OrbitControls } from 'three/examples/jsm/controls/OrbitControls.js';
import { EffectComposer } from 'three/examples/jsm/postprocessing/EffectComposer.js';
import { RenderPass } from 'three/examples/jsm/postprocessing/RenderPass.js';
import { UnrealBloomPass } from 'three/examples/jsm/postprocessing/UnrealBloomPass.js';
import { OutputPass } from 'three/examples/jsm/postprocessing/OutputPass.js';
import * as make from './models.js';
import * as env from './environment.js';
import { podKey } from './reducer.js';
import { FLIGHT } from './film.js';
import { POINT, HARBOR, restoredSlot, serverSlot, machineSlot, serviceSlot, slots } from './layout.js';
import { createQuality, LEVELS } from './controls.js';

const { COLOR, dispose } = make;
const V = (x, y, z) => new THREE.Vector3(x, y, z);
const P = V(...POINT);
const H = V(...HARBOR);
const clamp = (x) => Math.min(1, Math.max(0, x));
const ease = (t) => (t < 0.5 ? 4 * t * t * t : 1 - (-2 * t + 2) ** 3 / 2);
const smooth = (a, b, x) => ease(clamp((x - a) / (b - a)));
const TRAIL = 40;
const CLEAR = 12; // the nearest the camera comes to the middle of the crystal, which is 3.15 wide with rings of 4.5

export function createWorld(canvas, { reduced, keepQuality, onPick }) {
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, powerPreference: 'high-performance' });
  renderer.toneMapping = THREE.ACESFilmicToneMapping;
  renderer.toneMappingExposure = 1.15;
  const scene = new THREE.Scene();
  scene.fog = new THREE.FogExp2('#163058', 0.0058);
  const camera = new THREE.PerspectiveCamera(36, 1, 0.5, 900);
  camera.position.set(0, 17, 36);

  const sky = env.sky();
  const floor = env.ice();
  const snow = env.snow();
  // Under the mirror, for when the mirror is given up.
  const solid = env.flatIce();
  scene.add(sky, env.mountains(), solid, floor, snow);
  scene.add(new THREE.HemisphereLight('#8fb8ff', '#0a1224', 1.5));
  const moon = new THREE.DirectionalLight('#bcd6ff', 1.8);
  moon.position.set(-14, 22, 10);
  const dusk = new THREE.DirectionalLight('#ff9a66', 1.3);
  dusk.position.set(10, 4, -30);
  scene.add(moon, dusk);

  const crystal = make.point();
  crystal.position.copy(P);
  scene.add(crystal);

  const harbor = new THREE.Mesh(new THREE.TorusGeometry(4.4, 0.05, 8, 100), new THREE.MeshBasicMaterial({ color: COLOR.machine.clone().multiplyScalar(0.8), toneMapped: false }));
  harbor.rotation.x = Math.PI / 2;
  harbor.position.copy(H).setY(0.05);
  harbor.visible = false;
  scene.add(harbor);

  const composer = new EffectComposer(renderer, new THREE.WebGLRenderTarget(1, 1, { type: THREE.HalfFloatType, samples: 4 }));
  composer.addPass(new RenderPass(scene, camera));
  const bloom = new UnrealBloomPass(new THREE.Vector2(256, 256), 0.55, 0.55, 0.88);
  composer.addPass(bloom);
  composer.addPass(new OutputPass());

  const controls = new OrbitControls(camera, canvas);
  controls.enableDamping = !reduced;
  controls.maxPolarAngle = Math.PI * 0.48;
  controls.minDistance = 5;
  controls.maxDistance = 320; // a tall screen needs to stand far back
  controls.target.set(0, 2, -1);
  let handsOn = 0; // until when the camera is the viewer's
  controls.addEventListener('start', () => { handsOn = Infinity; });
  controls.addEventListener('end', () => { handsOn = clock + 10; });

  const nodes = new Map(); // key (claim name, or node name) -> entry
  const alias = new Map(); // node name -> key
  const pods = new Map(); // uid -> entry
  const services = new Map();
  const effects = new Set();
  const places = { restored: slots(), server: slots(), machine: slots() };
  const flights = new Map(); // node key -> {ghost, ribbon, ring}
  const lastSeen = new Map(); // ns/name -> where a pod was
  let directing = !reduced;
  let chosen = null;
  let clock = 0;
  let pointLit = 1;
  let inset = { left: 0, right: 0, top: 0, bottom: 0 };
  let staged = null;

  // ---- what there is

  function nodeEntry(key, kind) {
    let e = nodes.get(key);
    if (e) {
      if (e.leaving !== null) { e.leaving = null; e.object.scale.setScalar(1); e.object.position.copy(e.at); }
      return e;
    }
    const at = kind === 'virtual' ? H.clone() : V(...(kind === 'server' ? serverSlot(places.server.take(key)) : restoredSlot(places.restored.take(key))));
    const object = kind === 'virtual' ? new THREE.Group() : make.node(kind);
    object.position.copy(at);
    object.userData.id = `node:${key}`;
    scene.add(object);
    e = { key, name: key, kind, object, at, thaw: 1, target: 1, pods: 0, leaving: null };
    nodes.set(key, e);
    return e;
  }

  function dropNode(key) {
    const e = nodes.get(key);
    scene.remove(e.object);
    dispose(e.object);
    nodes.delete(key);
    places.restored.free(key);
    places.server.free(key);
    dropFlight(key);
  }

  function dropPod(uid) {
    const e = pods.get(uid);
    scene.remove(e.object);
    dispose(e.object);
    pods.delete(uid);
    places.machine.free(uid);
  }

  const cued = () => new Set(staged?.kind === 'restore' ? staged.nodes : []);

  function sync(model) {
    const state = model.state;
    if (!state) return;
    pointLit = state.points.length === 0 || state.points.some((p) => p.ready) ? 1 : 0;

    const byNode = new Map(state.claims.map((c) => [c.node || c.name, c]));
    const wanted = new Map();
    for (const c of state.claims) wanted.set(c.name, { kind: 'restored', claim: c, name: c.node || c.name });
    for (const n of state.nodes) {
      const claim = byNode.get(n.name);
      const key = claim?.name ?? alias.get(n.name) ?? n.name;
      wanted.set(key, { kind: n.kind, node: n, claim: claim ?? wanted.get(key)?.claim, name: n.name });
    }
    for (const [key, w] of wanted) {
      alias.set(w.name, key);
      const e = nodeEntry(key, w.kind);
      const c = w.claim;
      e.name = w.name;
      e.node = w.node;
      e.claim = c;
      e.deleting = c?.deleting || w.node?.deleting;
      // How far it has thawed says how far the restore has come.
      e.target = w.node?.ready ? 1 : c?.marks.registered ? 0.62 : c?.marks.launched ? 0.35 : c ? 0.1 : 0.4;
      if (e.deleting) e.target = 0.15;
    }
    const keep = cued();
    for (const [key, e] of [...nodes]) {
      if (wanted.has(key) || keep.has(key)) continue;
      if (!model.animate) dropNode(key);
      else if (e.leaving === null) {
        e.leaving = 0;
        burst(e.at, COLOR.ice, 140, P.clone().setY(4));
      }
    }
    harbor.visible = state.nodes.some((n) => n.kind === 'virtual') || state.pods.some((p) => p.machine);

    const counts = new Map();
    const seen = new Set();
    // Demo pods first, so that they are never the ones left out.
    const ordered = [...state.pods].sort((a, b) => Number(b.actions) - Number(a.actions));
    let waiting = 0;
    for (const p of ordered) {
      seen.add(p.uid);
      let e = pods.get(p.uid);
      if (e && e.machine !== p.machine) { dropPod(p.uid); e = undefined; }
      if (!e) {
        e = { object: p.machine ? make.machine() : make.lantern(), machine: p.machine, to: V(0, 0, 0), born: (clock + pods.size) % 7, fresh: true };
        e.object.userData.id = `pod:${p.uid}`;
        scene.add(e.object);
        pods.set(p.uid, e);
      }
      e.pod = p;
      const host = nodes.get(alias.get(p.node));
      let visible = true;
      if (p.machine) e.to.set(...machineSlot(places.machine.take(p.uid)));
      else if (host && host.kind !== 'virtual') {
        const i = counts.get(host.key) ?? 0;
        counts.set(host.key, i + 1);
        visible = i < 6;
        e.to.copy(host.at).add(V(((i % 3) - 1) * 0.72, 1.18, 0.3 + Math.floor(i / 3) * 0.72));
      } else {
        // Waiting for a node: in a line before the point.
        visible = p.actions && waiting < 16;
        e.to.set(P.x - 3.5 + (waiting % 8), 1.6 + Math.floor(waiting / 8) * 0.9, P.z + 6.5);
        waiting++;
      }
      e.waiting = !p.node;
      e.shown = visible;
      e.size = p.actions || p.machine ? 1 : 0.6;
      e.color = p.deleting ? COLOR.server : p.phase === 'Failed' ? COLOR.error : p.phase === 'Running' ? (p.machine ? COLOR.machine : COLOR.warm) : p.phase === 'Succeeded' ? COLOR.server : COLOR.ice;
      e.strength = !p.actions && !p.machine ? 0.55 : p.phase === 'Running' && p.ready ? 1.8 : 1.1;
      if (e.fresh) e.object.position.copy(p.machine || !model.animate ? e.to : P.clone().setY(8));
      e.fresh = false;
      lastSeen.set(podKey(p), e.to.clone());
    }
    for (const [uid, e] of [...pods]) {
      if (seen.has(uid)) continue;
      if (model.animate) burst(e.object.position, e.color ?? COLOR.ice, 30, null);
      dropPod(uid);
    }
    for (const e of nodes.values()) e.pods = counts.get(e.key) ?? 0;

    syncServices(state);
    if (!model.animate) for (const e of nodes.values()) e.thaw = e.target;
  }

  function syncServices(state) {
    const byKey = new Map(state.pods.map((p) => [podKey(p), p.uid]));
    // Those with a public address, or in the demo namespace: the rest would be noise. Public ones first.
    const shown = state.services.filter((s) => s.ingress?.length || s.ns === state.cluster.namespace)
      .sort((a, b) => Number(Boolean(b.ingress?.length)) - Number(Boolean(a.ingress?.length))).slice(0, 4);
    const names = new Set();
    const front = Math.max(1, ...[...nodes.values()].filter((n) => n.kind === 'restored').map((n) => n.at.z));
    shown.forEach((s, i) => {
      const id = `${s.ns}/${s.name}`;
      names.add(id);
      const gateway = Boolean(s.ingress?.length);
      let e = services.get(id);
      if (e && e.gateway !== gateway) { removeService(id); e = undefined; }
      if (!e) {
        e = { object: make.beacon(gateway), gateway, routes: new Map() };
        e.object.userData.id = `service:${id}`;
        scene.add(e.object);
        services.set(id, e);
      }
      e.service = s;
      e.object.position.set(...serviceSlot(i, shown.length, front));
      const targets = s.pods.map((k) => byKey.get(k)).filter(Boolean).slice(0, 8);
      for (const uid of targets) {
        if (e.routes.has(uid)) continue;
        const line = new THREE.Line(new THREE.BufferGeometry(), new THREE.LineBasicMaterial({ color: COLOR.route, transparent: true, opacity: 0.3 }));
        const dots = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(15), 3)),
          new THREE.PointsMaterial({ color: COLOR.route.clone().multiplyScalar(2), size: 0.2, toneMapped: false }));
        line.frustumCulled = dots.frustumCulled = false;
        scene.add(line, dots);
        e.routes.set(uid, { line, dots, curve: new THREE.QuadraticBezierCurve3(V(0, 0, 0), V(0, 0, 0), V(0, 0, 0)) });
      }
      for (const [uid, r] of [...e.routes]) if (!targets.includes(uid)) { removeRoute(r); e.routes.delete(uid); }
    });
    for (const id of [...services.keys()]) if (!names.has(id)) removeService(id);
  }

  function removeRoute(r) {
    scene.remove(r.line, r.dots);
    dispose(r.line);
    dispose(r.dots);
  }

  function removeService(id) {
    const e = services.get(id);
    for (const r of e.routes.values()) removeRoute(r);
    scene.remove(e.object);
    dispose(e.object);
    services.delete(id);
  }

  // ---- effects that play once

  function once(object, life, step) {
    scene.add(object);
    let age = 0;
    const fx = (dt) => {
      age += dt;
      step(dt, age);
      if (age < life) return false;
      scene.remove(object);
      dispose(object);
      return true;
    };
    fx.end = () => fx(life);
    effects.add(fx);
  }

  function burst(from, color, count, home) {
    if (reduced) return;
    const positions = new Float32Array(count * 3);
    const velocity = [];
    for (let i = 0; i < count; i++) {
      positions.set([from.x + (Math.random() - 0.5) * 3, from.y + Math.random() * 2, from.z + (Math.random() - 0.5) * 2], i * 3);
      velocity.push(V((Math.random() - 0.5) * 5, Math.random() * 4, (Math.random() - 0.5) * 5));
    }
    const g = new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(positions, 3));
    const points = new THREE.Points(g, new THREE.PointsMaterial({ color: color.clone().multiplyScalar(1.8), size: 0.16, transparent: true, toneMapped: false, depthWrite: false }));
    points.frustumCulled = false;
    const p = V(0, 0, 0);
    const pull = V(0, 0, 0);
    once(points, 2.4, (dt, age) => {
      for (let i = 0; i < count; i++) {
        p.fromArray(positions, i * 3);
        velocity[i].multiplyScalar(1 - Math.min(1, dt * 1.4));
        if (home && age > 0.5) velocity[i].add(pull.copy(home).sub(p).multiplyScalar(dt * 4));
        p.addScaledVector(velocity[i], dt);
        p.toArray(positions, i * 3);
      }
      g.attributes.position.needsUpdate = true;
      points.material.opacity = Math.max(0, 1 - age / 2.4);
    });
  }

  const ringMesh = (color) => {
    const ring = new THREE.Mesh(new THREE.RingGeometry(0.9, 1, 72), new THREE.MeshBasicMaterial({ color: color.clone().multiplyScalar(2), transparent: true, toneMapped: false, side: THREE.DoubleSide, depthWrite: false }));
    ring.rotation.x = -Math.PI / 2;
    return ring;
  };

  function ripple(at, color, reach = 8) {
    if (reduced) return;
    const ring = ringMesh(color);
    ring.position.copy(at).setY(0.03);
    once(ring, 1.6, (_, age) => {
      ring.scale.setScalar(1 + ease(Math.min(1, age / 1.6)) * reach);
      ring.material.opacity = Math.max(0, 1 - age / 1.6);
    });
  }

  function happen(h) {
    if (h.type === 'node-ready') {
      const e = nodes.get(h.name);
      if (e) ripple(e.at, COLOR.warm, 5);
    } else if (h.type === 'pod-running') {
      const at = lastSeen.get(h.name);
      if (at) ripple(at, h.machine ? COLOR.machine : COLOR.warm, 2.5);
    } else if (h.type === 'action' && h.kind === 'exec') {
      const at = lastSeen.get(h.pod);
      if (at) ripple(at, COLOR.route, 2);
    }
  }

  // ---- the set piece: a copy of the point's node flies to where the new node will stand

  const beamMaterial = () => new THREE.ShaderMaterial({
    transparent: true, blending: THREE.AdditiveBlending, depthWrite: false, side: THREE.DoubleSide,
    uniforms: { color: { value: COLOR.ice.clone() }, strength: { value: 0 } },
    vertexShader: 'varying float y; varying vec3 n; varying vec3 v; void main(){ y = uv.y; n = normalize(normalMatrix*normal); vec4 p = modelViewMatrix*vec4(position,1.); v = -p.xyz; gl_Position = projectionMatrix*p; }',
    fragmentShader: 'uniform vec3 color; uniform float strength; varying float y; varying vec3 n; varying vec3 v; void main(){ float edge = pow(abs(dot(normalize(n), normalize(v))), 2.); gl_FragColor = vec4(color, strength*edge*pow(1.-y, 1.6)); }',
  });
  const column = (top, bottom, height) => new THREE.Mesh(new THREE.CylinderGeometry(top, bottom, height, 40, 1, true), beamMaterial());

  function flight(key, at) {
    let f = flights.get(key);
    if (f) return f;
    const from = P.clone().setY(3.4);
    const curve = new THREE.CubicBezierCurve3(from, from.clone().add(V(0, 8, 5)), at.clone().add(V(0, 11, -1)), at.clone());
    const ghost = make.node();
    ghost.userData.thaw(0);
    const geometry = new THREE.BufferGeometry();
    geometry.setAttribute('position', new THREE.BufferAttribute(new Float32Array(TRAIL * 6), 3));
    const fade = new Float32Array(TRAIL * 6);
    for (let i = 0; i < TRAIL; i++) for (let s = 0; s < 2; s++) fade.set([0.55, 0.9, 1].map((c) => c * (i / TRAIL) ** 2), (i * 2 + s) * 3);
    geometry.setAttribute('color', new THREE.BufferAttribute(fade, 3));
    geometry.setIndex([...Array(TRAIL - 1).keys()].flatMap((i) => [i * 2, i * 2 + 1, i * 2 + 2, i * 2 + 1, i * 2 + 3, i * 2 + 2]));
    const ribbon = new THREE.Mesh(geometry, new THREE.MeshBasicMaterial({ vertexColors: true, transparent: true, blending: THREE.AdditiveBlending, side: THREE.DoubleSide, depthWrite: false, toneMapped: false }));
    ribbon.frustumCulled = false;
    const ring = ringMesh(COLOR.ice);
    ring.position.copy(at).setY(0.04);
    const flash = column(1.6, 3.2, 14);
    flash.position.copy(at).setY(7);
    scene.add(ghost, ribbon, ring, flash);
    f = { ghost, ribbon, ring, flash, curve, parts: [ghost, ribbon, ring, flash] };
    flights.set(key, f);
    return f;
  }

  function dropFlight(key) {
    const f = flights.get(key);
    if (!f) return;
    for (const part of f.parts) { scene.remove(part); dispose(part); }
    flights.delete(key);
  }

  const along = V(0, 0, 0);
  const side = V(0, 0, 0);
  const tail = V(0, 0, 0);
  function flyFrame(f, timer, age) {
    const u = clamp((age - timer.launch) / FLIGHT);
    const t = ease(u);
    const flying = age > timer.launch && age < timer.land;
    f.ghost.visible = flying;
    f.curve.getPoint(t, f.ghost.position);
    f.ghost.scale.setScalar(0.55 + 0.45 * t);
    f.ghost.rotation.y = (1 - t) * Math.PI;
    f.ghost.rotation.z = Math.sin(t * Math.PI) * -0.18;
    // The ribbon lies along the way already flown, and runs out after landing.
    const gone = clamp((age - timer.land) / 900);
    f.ribbon.visible = !reduced && age > timer.launch && gone < 1;
    if (f.ribbon.visible) {
      const p = f.ribbon.geometry.attributes.position;
      const newest = ease(u);
      const oldest = ease(clamp(u - 0.42 + gone * 0.42));
      for (let i = 0; i < TRAIL; i++) {
        const w = oldest + (newest - oldest) * (i / (TRAIL - 1));
        f.curve.getPoint(w, tail);
        f.curve.getTangent(clamp(w), along);
        side.copy(camera.position).sub(tail).cross(along).normalize().multiplyScalar((i / TRAIL) * 0.75 * (1 - gone));
        p.setXYZ(i * 2, tail.x + side.x, tail.y + 1 + side.y, tail.z + side.z);
        p.setXYZ(i * 2 + 1, tail.x - side.x, tail.y + 1 - side.y, tail.z - side.z);
      }
      p.needsUpdate = true;
    }
    const since = (age - timer.land) / 1300;
    f.ring.visible = !reduced && since > 0 && since < 1;
    f.ring.scale.setScalar(2 + (1 - (1 - clamp(since)) ** 3) * 7);
    f.ring.material.opacity = (1 - clamp(since)) * 0.9;
    f.flash.visible = !reduced && since > 0 && since < 1;
    f.flash.material.uniforms.strength.value = (1 - clamp(since)) ** 2 * 0.9;
    return flying;
  }

  // A beam that brings a pod machine into being.
  const birth = column(0.45, 1.15, 13);
  birth.visible = false;
  scene.add(birth);

  // ---- the card: output, standing in the world beside the pod it came from

  const paper = document.createElement('canvas');
  paper.width = 1024;
  paper.height = 576;
  const texture = new THREE.CanvasTexture(paper);
  texture.colorSpace = THREE.SRGBColorSpace;
  texture.anisotropy = 4;
  const card = new THREE.Mesh(new THREE.PlaneGeometry(7.2, 7.2), new THREE.MeshBasicMaterial({ map: texture, transparent: true, depthTest: false, depthWrite: false, fog: false, toneMapped: false }));
  card.renderOrder = 10;
  card.visible = false;
  const leader = new THREE.Line(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(6), 3)),
    new THREE.LineBasicMaterial({ color: COLOR.machine, transparent: true, opacity: 0.7 }));
  leader.frustumCulled = false;
  leader.visible = false;
  scene.add(card, leader);
  let painted = '';

  const wrap = (text, width) => text.split('\n').flatMap((line) => (line.length ? line.match(new RegExp(`.{1,${width}}`, 'g')) : ['']));

  const LINE = 48;
  const shape = () => (portrait() ? [700, 29] : [1024, 44]);
  const cardPixels = (data) => 150 + wrap(data.text, shape()[1]).slice(-9).length * LINE + (data.code ? LINE : 0);
  let tall = 576; // the height of the card in pixels of its canvas, 1024 wide
  function paint(data, chars) {
    const [wide, cols] = shape();
    const stamp = `${data.title}|${data.text}|${chars}|${wide}`;
    if (stamp === painted) return;
    painted = stamp;
    const height_ = cardPixels(data);
    if (height_ !== tall || wide !== paper.width) {
      tall = height_;
      paper.width = wide;
      paper.height = tall;
      texture.dispose(); // a canvas of a new size is a new texture to the GPU
    }
    const g = paper.getContext('2d');
    g.clearRect(0, 0, wide, tall);
    g.fillStyle = 'rgba(4,9,23,.94)';
    g.beginPath();
    g.roundRect(2, 2, wide - 4, tall - 4, 22);
    g.fill();
    g.strokeStyle = '#b98ae8';
    g.lineWidth = 3;
    g.stroke();
    g.fillStyle = '#d9a0ff';
    // The whole command, however narrow the card: smaller letters before letters left out.
    const title = `${data.shell ? '$ ' : ''}${data.title}`;
    let size = 38;
    do g.font = `600 ${size}px ui-monospace, Menlo, Consolas, monospace`; while (g.measureText(title).width > wide - 68 && --size > 22);
    g.fillText(title, 34, 64, wide - 68);
    g.fillStyle = 'rgba(185,138,232,.35)';
    g.fillRect(34, 88, wide - 68, 2);
    g.fillStyle = '#dbe8f8';
    g.font = '36px ui-monospace, Menlo, Consolas, monospace';
    const shown = wrap(data.text.slice(0, chars), cols).slice(-9);
    shown.forEach((line, i) => g.fillText(line, 34, 140 + i * LINE));
    if (chars < data.text.length) {
      g.fillRect(34 + g.measureText(shown.at(-1) ?? '').width + 4, 110 + (shown.length - 1) * LINE, 18, 38);
    } else if (data.code) {
      g.fillStyle = '#ff9a9a';
      g.fillText(`exit ${data.code}`, 34, 140 + shown.length * LINE);
    }
    texture.needsUpdate = true;
  }

  const portrait = () => camera.aspect < 0.9;
  function cardPlace(at) {
    return portrait() ? at.clone().add(V(0, 4.4, 0)) : at.clone().add(V(5.8, 1.1, 0));
  }

  // ---- the beat

  const podsOf = (beat) => beat.pods.map((k) => lastSeen.get(k)).filter(Boolean);
  const nodesOfBeat = (beat) => beat.nodes.map((k) => nodes.get(k) ?? nodes.get(alias.get(k))).filter(Boolean);

  function stage(beat, age) {
    if (beat !== staged) {
      const left = staged;
      staged = beat;
      if (beat?.kind === 'node-gone') beat.where ??= nodesOfBeat(beat).map((n) => n.at.clone());
      if (left?.kind === 'restore') for (const key of [...flights.keys()]) dropFlight(key);
    }
    const restoring = beat?.kind === 'restore' ? new Map(beat.timers.map((t) => [t.name, t])) : null;
    let pulse = 0;
    for (const e of nodes.values()) if (e.leaving === null && e.kind !== 'virtual') e.object.visible = true;
    if (restoring) {
      for (const [key, timer] of restoring) {
        const e = nodeEntry(key, 'restored');
        const f = flight(key, e.at);
        flyFrame(f, timer, age);
        e.object.visible = age >= timer.land;
        if (age < timer.land) e.thaw = 0;
        pulse = Math.max(pulse, age < timer.launch - 500 ? 0 : clamp(1 - Math.abs(age - timer.launch) / 500));
      }
    }
    // A pod machine is born out of a beam of light.
    const born = beat?.kind === 'born' ? new Set(beat.pods) : null;
    birth.visible = false;
    for (const e of pods.values()) {
      let size = e.size;
      e.object.visible = e.shown;
      if (born?.has(podKey(e.pod))) {
        size *= smooth(700, 1900, age);
        birth.visible = !reduced && age < 2600;
        birth.position.copy(e.to).setY(e.to.y + 4.4);
        birth.material.uniforms.color.value.copy(COLOR.machine);
        birth.material.uniforms.strength.value = smooth(0, 600, age) * (1 - smooth(1500, 2600, age)) * 0.6;
      }
      e.object.scale.setScalar(Math.max(0.001, size));
    }
    const data = beat?.card;
    const at = data && podsOf(beat)[0];
    card.visible = leader.visible = Boolean(at) && age > 500;
    if (card.visible) {
      paint(data, reduced ? data.text.length : Math.floor(data.text.length * clamp((age - 900) / Math.min(2600, beat.hold * 0.55))));
      card.position.copy(cardPlace(at));
      card.quaternion.copy(camera.quaternion);
      const grow = 0.85 + 0.15 * smooth(500, 1000, age);
      card.scale.set((grow * paper.width) / 1024, (grow * tall) / 1024, 1);
      card.material.opacity = smooth(500, 900, age);
      const p = leader.geometry.attributes.position;
      p.setXYZ(0, at.x, at.y, at.z);
      const to = portrait() ? card.position.clone().add(V(0, -(card.scale.y * 3.6), 0)) : card.position.clone().add(V(-3.6, 0, 0));
      p.setXYZ(1, to.x, to.y, to.z);
      p.needsUpdate = true;
    }
    return pulse;
  }

  // ---- the camera

  // fit gives a view from the given direction that holds every one of the balls, in what the page leaves free.
  const forward = V(0, 0, 0);
  const right = V(0, 0, 0);
  const up = V(0, 0, 0);
  function fit(balls, dir, margin = 1.1, headroom = 0) {
    const target = V(0, 0, 0);
    const lo = V(Infinity, Infinity, Infinity);
    const hi = V(-Infinity, -Infinity, -Infinity);
    for (const [p, r] of balls) { lo.min(p.clone().subScalar(r * 0.6)); hi.max(p.clone().addScalar(r * 0.6)); }
    target.addVectors(lo, hi).multiplyScalar(0.5);
    const back = dir.clone().normalize();
    forward.copy(back).negate();
    right.crossVectors(forward, camera.up).normalize();
    up.crossVectors(right, forward);
    const tan = Math.tan((camera.fov * Math.PI) / 360);
    const freeH = Math.max(0.35, (height - inset.top - inset.bottom - headroom) / height);
    const freeW = Math.max(0.5, (width - inset.left - inset.right) / width);
    let distance = 6;
    const rel = V(0, 0, 0);
    for (const [p, r] of balls) {
      rel.subVectors(p, target);
      const x = Math.abs(rel.dot(right)) + r;
      const y = Math.abs(rel.dot(up)) + r * 0.75;
      distance = Math.max(distance, rel.dot(back) + Math.max((x * margin) / (tan * camera.aspect * freeW), (y * margin) / (tan * freeH)));
    }
    const position = target.clone().addScaledVector(back, distance);
    // Room above for what is written over the picture.
    target.addScaledVector(up, (headroom / height) * distance * tan);
    position.addScaledVector(up, (headroom / height) * distance * tan);
    return { target, position };
  }

  const ballOfNode = (n) => [n.at.clone().setY(n.kind === 'virtual' ? 2 : 1.6), n.kind === 'virtual' ? 4.2 : 2.7];
  const theCrystal = () => [P.clone().setY(4.6), 5.2];
  function everything() {
    const balls = [theCrystal()];
    for (const n of nodes.values()) if (n.kind !== 'virtual' && n.leaving === null) balls.push(ballOfNode(n));
    for (const e of pods.values()) if (e.machine) balls.push([e.to.clone(), 1.5]);
    for (const s of services.values()) balls.push([s.object.position.clone().setY(1.6), 2]);
    return balls;
  }

  const mix = (a, b, t) => ({ target: a.target.lerp(b.target, t), position: a.position.lerp(b.position, t) });

  function view(beat, age) {
    const sway = reduced ? 0 : 1;
    switch (beat?.kind) {
      case 'intro': {
        const v = fit([theCrystal()], V(0.55 - age * 0.00007 * sway, 0.2, 1), 1.35);
        return v;
      }
      case 'scale': {
        const waiting = [...pods.values()].filter((e) => e.waiting && e.shown).map((e) => [e.to.clone(), 1]);
        // Scaling down has no one waiting: what is to be given up is shown instead.
        const spare = waiting.length ? waiting : [...nodes.values()].filter((n) => n.kind === 'restored').map(ballOfNode);
        return fit([theCrystal(), ...spare], V(-0.45, 0.34, 1), 1.08);
      }
      case 'restore': {
        const lands = beat.timers.map((t) => nodes.get(t.name)).filter(Boolean).map(ballOfNode);
        if (!lands.length) break;
        const first = beat.timers[0];
        const lastLand = Math.max(...beat.timers.map((t) => t.land));
        const push = fit([theCrystal()], V(0.21, 0.15, 1), 1.3 - smooth(0, first.launch, age) * 0.25);
        const headroom = Math.min(170, height * 0.22);
        // Seen from the side, the way from the crystal to the ice is an arc; a tall screen looks along it instead.
        const arc = fit([theCrystal(), ...lands, [P.clone().lerp(lands[0][0], 0.5).setY(7.5), 1.5]], portrait() ? V(0.45, 0.42, 1) : V(1, 0.24, 0.42), 0.86, headroom);
        const landed = fit([theCrystal(), ...lands], V(0.3 - smooth(lastLand, beat.hold, age) * 0.22 * sway, 0.46, 1), 1.04, headroom);
        const v = mix(mix(push, arc, smooth(first.launch - 100, first.launch + 1500, age)), landed, smooth(lastLand - 1100, lastLand + 700, age));
        const since = age - first.land;
        if (sway && since > 0 && since < 500) v.position.y += Math.sin(since * 0.07) * 0.28 * (1 - since / 500);
        return v;
      }
      case 'pods': {
        const hosts = nodesOfBeat(beat).map(ballOfNode);
        if (hosts.length) return fit([theCrystal(), ...hosts], V(-0.45 + age * 0.00003 * sway, 0.46, 1), 1.08);
        break;
      }
      case 'born':
      case 'machine-running': {
        const at = podsOf(beat);
        if (!at.length) break;
        return fit(at.flatMap((p) => [[p.clone(), 1.5], [p.clone().setY(0.6), 1.2]]), V(-0.3, 0.3, 1), 1.38 - smooth(0, beat.hold, age) * 0.18 * sway);
      }
      case 'exec':
      case 'logs': {
        const at = podsOf(beat)[0];
        if (!at) break;
        const c = cardPlace(at);
        const sides = portrait() ? [V(-1, 0, 0), V(1, 0, 0)] : [V(-2.6, 0, 0), V(2.6, 0, 0)];
        const half = (cardPixels(beat.card) * 3.6) / 1024;
        const ends = [V(0, half, 0), V(0, -half, 0)].map((v) => [c.clone().add(v), 0.6]);
        return fit([[at.clone(), 1.4], ...ends, ...sides.map((s) => [c.clone().add(s), portrait() ? 1.5 : 2.1])], V(-0.06, 0.12, 1), 1.04);
      }
      case 'node-gone': {
        const balls = (beat.where ?? []).map((p) => [p.clone().setY(1.6), 2.7]);
        if (balls.length) return fit([...balls, theCrystal()], V(-0.35, 0.5, 1), 1.05);
        break;
      }
      case 'pod-gone': {
        const at = podsOf(beat);
        if (at.length) return fit(at.map((p) => [p, 2.6]), V(0.2, 0.5, 1), 1.3);
        break;
      }
      case 'end':
        return fit(everything(), V(Math.sin(age * 0.00007 * sway) * 0.6, 0.36 + smooth(0, 5000, age) * 0.08, 1), 1.02 + smooth(0, 3500, age) * 0.22);
      default:
    }
    return fit(everything(), V(Math.sin(clock * 0.05) * 0.22 * sway, 0.5, 1), 1.08);
  }

  function chosenView() {
    const [kind, ...rest] = chosen.split(':');
    const key = rest.join(':');
    if (kind === 'point') return fit([theCrystal()], V(0.45, 0.3, 1), 1.3);
    if (kind === 'pod' && pods.has(key)) return fit([[pods.get(key).object.position.clone(), 1.8]], V(-0.25, 0.3, 1), 1.9);
    if (kind === 'node') {
      const n = nodes.get(key) ?? nodes.get(alias.get(key));
      if (n) return fit([ballOfNode(n)], V(0.35, 0.45, 1), 1.5);
    }
    if (kind === 'service' && services.has(key)) return fit([[services.get(key).object.position.clone().setY(1.5), 2.5]], V(0, 0.35, 1), 1.5);
    return null;
  }

  function direct(dt, beat, age, cut) {
    if (clock < handsOn) return;
    const want = (chosen && chosenView()) || (directing ? view(beat, age) : null);
    if (!want) return;
    const k = cut || reduced ? 1 : 1 - Math.exp(-dt * (beat?.kind === 'restore' ? 6 : 2.4));
    camera.position.lerp(want.position, k);
    controls.target.lerp(want.target, k);
    // A move from one shot to the next must not pass through the crystal.
    away.copy(camera.position).sub(heart);
    if (away.length() < CLEAR) camera.position.copy(heart).addScaledVector(away.normalize(), CLEAR);
  }
  const heart = P.clone().setY(4.6);
  const away = V(0, 0, 0);

  // ---- each frame

  let width = 1;
  let height = 1;
  let level = LEVELS[0];
  function resize() {
    width = canvas.clientWidth || 1;
    height = canvas.clientHeight || 1;
    const ratio = Math.min(window.devicePixelRatio, level.ratio);
    renderer.setPixelRatio(ratio);
    renderer.setSize(width, height, false);
    composer.setPixelRatio(ratio);
    composer.setSize(width, height);
    camera.aspect = width / height;
    // The panels cover parts of the canvas: the middle of the view is the middle of what is left.
    camera.setViewOffset(width, height, (inset.right - inset.left) / 2, (inset.bottom - inset.top) / 2, width, height);
    camera.updateProjectionMatrix();
  }

  function degrade(next) {
    if (next === level) return;
    level = next;
    bloom.enabled = level.bloom;
    floor.visible = level.mirror > 0;
    if (level.mirror) floor.userData.resize(level.mirror);
    resize();
  }

  const quality = createQuality();
  // elapsed is the real time since the last frame: the camera and what happens keep to it however slow the frames.
  function frame(elapsed, { beat = null, age = 0, tour = false, cut = false } = {}) {
    const dt = Math.min(elapsed, 0.25);
    clock += elapsed;
    if (!keepQuality) degrade(quality.step(elapsed, tour));
    if (cut) for (const fx of [...effects]) { fx.end(); effects.delete(fx); }
    for (const fx of [...effects]) if (fx(dt)) effects.delete(fx);

    for (const [key, e] of [...nodes]) {
      if (e.leaving === null) continue;
      e.leaving += elapsed;
      const left = 1 - clamp(e.leaving / 1.1);
      e.object.scale.setScalar(Math.max(0.001, left));
      e.object.position.y = e.at.y + (1 - left) * 1.5;
      if (!left) dropNode(key);
    }

    const pulse = stage(beat, age);
    crystal.userData.set(pointLit, pulse * 0.35);
    // The launch is bright of itself: the bloom gives way to it, and more so where the screen is small.
    bloom.strength = (portrait() ? 0.35 : 0.55) * (beat?.kind === 'restore' ? 0.45 + 0.55 * smooth(5200, 7000, age) : 1);
    if (!reduced) {
      sky.userData.tick(clock);
      snow.userData.tick(dt, clock);
      crystal.userData.rings.forEach((r, i) => { r.rotation.z += dt * (i ? -0.12 : 0.2); });
      crystal.userData.held.rotation.y += dt * 0.15;
      crystal.userData.held.position.y = 2.4 + Math.sin(clock * 0.8) * 0.15;
    }
    const restoring = beat?.kind === 'restore' ? beat : null;
    for (const e of nodes.values()) {
      if (e.kind === 'virtual') continue;
      const timer = restoring?.timers.find((t) => t.name === e.key);
      // In the set piece the thaw waits for the landing, and runs as the timer counts.
      const target = timer ? Math.min(e.target, smooth(timer.land, timer.settle, age) * 0.92 + 0.08) : e.target;
      e.thaw += (target - e.thaw) * (reduced || cut ? 1 : 1 - Math.exp(-dt * 3));
      e.object.userData.thaw(e.thaw);
    }
    for (const e of pods.values()) {
      e.object.position.lerp(e.to, reduced || cut ? 1 : 1 - Math.exp(-dt * 2.6));
      if (!reduced) {
        e.object.position.y += Math.sin(clock * 1.6 + e.born * 7) * dt * 0.1;
        e.object.userData.spin?.(dt);
      }
      const flicker = e.pod.phase === 'Pending' && !reduced ? 0.7 + 0.3 * Math.sin(clock * 7) : 1;
      e.object.userData.paint(e.color, e.strength * flicker);
    }
    for (const e of services.values()) {
      if (!reduced) e.object.userData.head.rotation.y += dt;
      for (const [uid, r] of e.routes) {
        const to = pods.get(uid)?.object.position;
        if (!to) continue;
        r.curve.v0.copy(e.object.position).add(V(0, 2.6, 0));
        r.curve.v2.copy(to);
        r.curve.v1.copy(r.curve.v0).add(r.curve.v2).multiplyScalar(0.5).add(V(0, 3.2, 0));
        r.line.geometry.setFromPoints(r.curve.getPoints(24));
        const p = r.dots.geometry.attributes.position;
        for (let i = 0; i < 5; i++) {
          const v = r.curve.getPoint(((reduced ? 0 : clock * 0.35) + i / 5) % 1);
          p.setXYZ(i, v.x, v.y, v.z);
        }
        p.needsUpdate = true;
      }
    }
    direct(elapsed, beat, age, cut);
    controls.update();
    composer.render();
  }

  // ---- for the page

  const screen = V(0, 0, 0);
  const reach = V(0, 0, 0);
  // project says where a thing is on the screen: its middle, how large it looks, and where its top is.
  function project(middle, radius, top) {
    screen.copy(middle).project(camera);
    const x = (screen.x * 0.5 + 0.5) * width;
    const y = (-screen.y * 0.5 + 0.5) * height;
    const seen = screen.z < 1 && x > 0 && x < width && y > 0 && y < height;
    reach.copy(middle).addScaledVector(right.setFromMatrixColumn(camera.matrixWorld, 0), radius).project(camera);
    const r = Math.abs((reach.x * 0.5 + 0.5) * width - x);
    screen.copy(middle).setY(top).project(camera);
    return { cx: x, cy: y, r, x: (screen.x * 0.5 + 0.5) * width, y: (-screen.y * 0.5 + 0.5) * height, seen, depth: camera.position.distanceTo(middle) };
  }

  // labels says what there is on the screen to be named.
  function labels() {
    const out = [{ id: 'point', kind: 'point', ...project(P.clone().setY(4.6), 3.1, 9.4) }];
    for (const e of nodes.values()) {
      if (e.leaving !== null) continue;
      const virtual = e.kind === 'virtual';
      const f = flights.get(e.key);
      const at = f?.ghost.visible ? f.ghost.position : e.at;
      const top = virtual ? 4.2 : at.y + make.TOP[e.kind];
      out.push({ id: `node:${e.name}`, key: e.key, kind: e.kind, entry: e, ...project(at.clone().setY(virtual ? 0.2 : at.y + 1.4), virtual ? 0.5 : 2.2, top) });
    }
    for (const e of pods.values()) {
      if (e.machine && e.object.visible) out.push({ id: `pod:${e.pod.uid}`, key: podKey(e.pod), kind: 'machine', entry: e, ...project(e.object.position.clone(), 1, e.object.position.y + 1.45) });
    }
    for (const [id, e] of services) out.push({ id: `service:${id}`, kind: 'service', entry: e, ...project(e.object.position.clone().setY(1.4), 1.2, 3.2) });
    return out;
  }

  const ray = new THREE.Raycaster();
  let pressed = null;
  canvas.addEventListener('pointerdown', (e) => { pressed = [e.clientX, e.clientY]; });
  canvas.addEventListener('pointerup', (e) => {
    if (!pressed || Math.hypot(e.clientX - pressed[0], e.clientY - pressed[1]) > 5) return;
    const box = canvas.getBoundingClientRect();
    ray.setFromCamera(new THREE.Vector2(((e.clientX - box.left) / box.width) * 2 - 1, -((e.clientY - box.top) / box.height) * 2 + 1), camera);
    const things = [...pods.values(), ...nodes.values(), ...services.values()].map((x) => x.object).concat(crystal);
    for (const hit of ray.intersectObjects(things, true)) {
      let o = hit.object;
      while (o && !o.userData.id && o !== crystal) o = o.parent;
      if (o) { onPick(o === crystal ? 'point' : o.userData.id); return; }
    }
  });

  function reset() {
    staged = null;
    for (const key of [...flights.keys()]) dropFlight(key);
    for (const key of [...nodes.keys()]) dropNode(key);
    for (const uid of [...pods.keys()]) dropPod(uid);
    for (const id of [...services.keys()]) removeService(id);
    for (const fx of [...effects]) { fx.end(); effects.delete(fx); }
    alias.clear();
    lastSeen.clear();
    for (const p of Object.values(places)) p.clear();
    card.visible = leader.visible = birth.visible = false;
  }

  resize();
  return {
    sync, happen, frame, labels, reset, resize,
    focus(id) {
      chosen = id;
      handsOn = 0;
      // With the camera not directing itself, a choice still turns it there, once.
      if (!directing && id) {
        const want = chosenView();
        if (want) { camera.position.copy(want.position); controls.target.copy(want.target); }
        chosen = null;
      }
    },
    // release gives the camera back to the film after the viewer has moved it.
    release() { handsOn = 0; chosen = null; },
    setInset(next) { inset = next; resize(); },
    setDirector(on) { directing = on; handsOn = 0; },
    info: () => ({ ...renderer.info.memory, level: LEVELS.indexOf(level) }),
    // Where the camera is, and whether the whole crystal is in the picture.
    view: () => {
      const corners = [[3.15, 3.2, 0], [-3.15, 3.2, 0], [0, 9.2, 0], [0, 0, 0]].map(([x, y, z]) => V(x, y, z).add(P).project(camera));
      return { away: camera.position.distanceTo(heart), whole: corners.every((c) => Math.abs(c.x) <= 1 && Math.abs(c.y) <= 1) };
    },
    get director() { return directing; },
  };
}
