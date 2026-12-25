// The 3D view: it places what the model holds, plays what happened, and moves the camera to what matters.
// Where things stand and how they fly is illustration; what exists, its state and every number come from the data.
import * as THREE from 'three';
import { OrbitControls } from 'three/examples/jsm/controls/OrbitControls.js';
import { EffectComposer } from 'three/examples/jsm/postprocessing/EffectComposer.js';
import { RenderPass } from 'three/examples/jsm/postprocessing/RenderPass.js';
import { UnrealBloomPass } from 'three/examples/jsm/postprocessing/UnrealBloomPass.js';
import { OutputPass } from 'three/examples/jsm/postprocessing/OutputPass.js';
import * as make from './models.js';
import * as env from './environment.js';
import { podKey } from './reducer.js';

const { COLOR } = make;
const V = (x, y, z) => new THREE.Vector3(x, y, z);
const POINT = V(0, 0, -9);
const HARBOR = V(12.5, 0, -2);
const SERVER = V(-12.5, 0, -6);
const SLOTS = [V(-4, 0, 1.5), V(4, 0, 2), V(-9.5, 0, 1), V(2, 0, 8.5), V(-5.5, 0, 8.5), V(9, 0, 8), V(-12.5, 0, 8), V(8, 0, -8)];
const FLIGHT = 2.6;
const ease = (t) => (t < 0.5 ? 4 * t * t * t : 1 - (-2 * t + 2) ** 3 / 2);

export function createWorld(canvas, { reduced, keepQuality, onPick }) {
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, powerPreference: 'high-performance' });
  renderer.toneMapping = THREE.ACESFilmicToneMapping;
  renderer.toneMappingExposure = 1.15;
  const scene = new THREE.Scene();
  scene.fog = new THREE.FogExp2('#10264a', 0.0065);
  const camera = new THREE.PerspectiveCamera(38, 1, 0.5, 900);
  camera.position.set(0, 17, 36);

  const sky = env.sky();
  const floor = env.ice();
  const snow = env.snow();
  // Under the mirror, for when the mirror is given up.
  const solid = new THREE.Mesh(new THREE.CircleGeometry(200, 64), new THREE.MeshBasicMaterial({ color: '#0a1d36' }));
  solid.rotation.x = -Math.PI / 2;
  solid.position.y = -0.3;
  scene.add(sky, env.mountains(), solid, floor, snow);
  scene.add(new THREE.HemisphereLight('#8fb8ff', '#0a1224', 1.5));
  const moon = new THREE.DirectionalLight('#bcd6ff', 1.6);
  moon.position.set(-14, 22, 10);
  const dusk = new THREE.DirectionalLight('#ff9a66', 1.0);
  dusk.position.set(10, 4, -30);
  scene.add(moon, dusk);

  const crystal = make.point();
  crystal.position.copy(POINT);
  scene.add(crystal);

  const harbor = new THREE.Mesh(new THREE.TorusGeometry(4.4, 0.05, 8, 100), new THREE.MeshBasicMaterial({ color: COLOR.machine.clone().multiplyScalar(0.8), toneMapped: false }));
  harbor.rotation.x = Math.PI / 2;
  harbor.position.copy(HARBOR).setY(0.05);
  scene.add(harbor);

  const composer = new EffectComposer(renderer, new THREE.WebGLRenderTarget(1, 1, { type: THREE.HalfFloatType, samples: 4 }));
  composer.addPass(new RenderPass(scene, camera));
  const bloom = new UnrealBloomPass(new THREE.Vector2(256, 256), 0.48, 0.5, 0.9);
  composer.addPass(bloom);
  composer.addPass(new OutputPass());

  const controls = new OrbitControls(camera, canvas);
  controls.enableDamping = !reduced;
  controls.maxPolarAngle = Math.PI * 0.47;
  controls.minDistance = 6;
  controls.maxDistance = 140;
  controls.target.set(0, 2, -1);
  let handsOn = 0; // until when the camera is the viewer's
  controls.addEventListener('start', () => { handsOn = clock + 1e9; director.shot = null; });
  controls.addEventListener('end', () => { handsOn = clock + 12; });

  const nodes = new Map(); // name -> {object, at, thaw, target, ...}
  const pods = new Map(); // uid -> {object, pod}
  const services = new Map();
  const effects = new Set();
  const director = { on: !reduced, shot: null, queue: [] };
  let clock = 0;
  let pulse = 0;
  let pointLit = 1;
  let selected = null;
  let inset = { left: 0, right: 0, top: 0, bottom: 0 };

  // ---- placing

  const slotOf = new Map();
  function place(name, kind) {
    if (kind === 'server') {
      const n = [...nodes.values()].filter((x) => x.kind === 'server').length;
      return SERVER.clone().add(V(n * 5.5, 0, -n));
    }
    if (kind === 'virtual') return HARBOR.clone();
    const used = new Set(slotOf.values());
    let i = SLOTS.findIndex((_, k) => !used.has(k));
    if (i < 0) i = slotOf.size % SLOTS.length;
    slotOf.set(name, i);
    return SLOTS[i].clone();
  }

  function nodeEntry(name, kind) {
    let e = nodes.get(name);
    if (e) return e;
    const at = place(name, kind);
    const object = kind === 'virtual' ? new THREE.Group() : make.node(kind);
    object.position.copy(at);
    object.userData.id = `node:${name}`;
    scene.add(object);
    e = { name, kind, object, at, thaw: 1, target: 1, flying: 0, pods: 0 };
    nodes.set(name, e);
    return e;
  }

  function drop(name) {
    const e = nodes.get(name);
    if (!e) return;
    scene.remove(e.object);
    nodes.delete(name);
    slotOf.delete(name);
  }

  function sync(model) {
    const state = model.state;
    if (!state) return;
    pointLit = state.points.length === 0 || state.points.some((p) => p.ready) ? 1 : 0;

    const claims = new Map(state.claims.map((c) => [c.node || c.name, c]));
    const wanted = new Map();
    for (const c of state.claims) wanted.set(c.node || c.name, { kind: 'restored', claim: c });
    for (const n of state.nodes) wanted.set(n.name, { kind: n.kind, node: n, claim: claims.get(n.name) });
    for (const [name, w] of wanted) {
      const e = nodeEntry(name, w.kind);
      const c = w.claim;
      e.node = w.node;
      e.claim = c;
      e.deleting = c?.deleting || w.node?.deleting;
      // How far it has thawed says how far the restore has come.
      e.target = w.node?.ready ? 1 : c?.marks.registered ? 0.62 : c?.marks.launched ? 0.35 : c ? 0.08 : 0.4;
      if (e.deleting) e.target = 0.1;
    }
    for (const name of nodes.keys()) if (!wanted.has(name)) drop(name);

    const counts = new Map();
    const seen = new Set();
    let craftIndex = 0;
    const machines = state.pods.filter((p) => p.machine).length;
    // Demo pods first, so that they are never the ones left out.
    const ordered = [...state.pods].sort((a, b) => Number(b.actions) - Number(a.actions));
    let waiting = 0;
    for (const p of ordered) {
      seen.add(p.uid);
      let e = pods.get(p.uid);
      if (e && e.machine !== p.machine) { scene.remove(e.object); pods.delete(p.uid); e = undefined; }
      if (!e) {
        e = { object: p.machine ? make.craft() : make.lantern(), machine: p.machine, to: V(0, 0, 0), born: clock };
        e.object.userData.id = `pod:${p.uid}`;
        e.object.position.copy(p.machine ? POINT.clone().setY(5) : POINT.clone().setY(8));
        scene.add(e.object);
        pods.set(p.uid, e);
        e.fresh = true;
      }
      e.pod = p;
      const host = nodes.get(p.node);
      let visible = true;
      if (p.machine) {
        const a = (craftIndex++ / Math.max(machines, 3)) * Math.PI * 2 + 0.6;
        e.to.set(HARBOR.x + Math.cos(a) * 3.1, 2.1, HARBOR.z + Math.sin(a) * 3.1);
      } else if (host) {
        const i = counts.get(p.node) ?? 0;
        counts.set(p.node, i + 1);
        visible = i < 9;
        e.to.copy(host.at).add(V(((i % 3) - 1) * 0.66, 1.28, (Math.floor(i / 3) - 1) * 0.62 + 0.1));
      } else {
        // Waiting for a node: in a line before the point.
        visible = p.actions && waiting < 8;
        e.to.set(POINT.x - 3.5 + waiting++ * 1.0, 5.2 + (waiting % 2) * 0.4, POINT.z + 5);
      }
      e.object.visible = visible;
      e.object.scale.setScalar(p.actions ? 1 : 0.62);
      const color = p.phase === 'Failed' || p.deleting ? COLOR.error : p.phase === 'Running' ? (p.machine ? COLOR.machine : COLOR.warm) : p.phase === 'Succeeded' ? COLOR.server : COLOR.ice;
      e.color = color;
      e.strength = !p.actions && !p.machine ? 0.55 : p.phase === 'Running' && p.ready ? 1.8 : 1.1;
      if (e.fresh && !model.animate) e.object.position.copy(e.to);
      e.fresh = false;
    }
    for (const [uid, e] of pods) if (!seen.has(uid)) { burst(e.object.position, e.color ?? COLOR.ice, 30, null); scene.remove(e.object); pods.delete(uid); }
    for (const [name, e] of nodes) e.pods = counts.get(name) ?? 0;

    syncServices(state);
    if (!model.animate) for (const e of nodes.values()) { e.thaw = e.target; e.flying = 0; e.object.visible = true; }
  }

  function syncServices(state) {
    const byKey = new Map(state.pods.map((p) => [podKey(p), p.uid]));
    // Those with a public address, or in the demo namespace: the rest would be noise.
    const shown = state.services.filter((s) => s.ingress?.length || s.ns === state.cluster.namespace).slice(0, 4);
    const names = new Set();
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
      e.object.position.set((i - (shown.length - 1) / 2) * 7, 0, 11.5);
      const targets = s.pods.map((k) => byKey.get(k)).filter(Boolean).slice(0, 8);
      for (const uid of targets) {
        if (e.routes.has(uid)) continue;
        const line = new THREE.Line(new THREE.BufferGeometry(), new THREE.LineBasicMaterial({ color: COLOR.route, transparent: true, opacity: 0.35 }));
        const dots = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(15), 3)),
          new THREE.PointsMaterial({ color: COLOR.route.clone().multiplyScalar(2), size: 0.2, toneMapped: false }));
        line.frustumCulled = dots.frustumCulled = false;
        scene.add(line, dots);
        e.routes.set(uid, { line, dots, curve: new THREE.QuadraticBezierCurve3(V(0, 0, 0), V(0, 0, 0), V(0, 0, 0)) });
      }
      for (const [uid, r] of e.routes) if (!targets.includes(uid)) { scene.remove(r.line, r.dots); e.routes.delete(uid); }
    });
    for (const id of services.keys()) if (!names.has(id)) removeService(id);
  }

  function removeService(id) {
    const e = services.get(id);
    for (const r of e.routes.values()) scene.remove(r.line, r.dots);
    scene.remove(e.object);
    services.delete(id);
  }

  // ---- what happened

  function burst(from, color, count, home) {
    if (reduced) return;
    const positions = new Float32Array(count * 3);
    const velocity = [];
    for (let i = 0; i < count; i++) {
      positions.set([from.x + Math.random() - 0.5, from.y + Math.random() * 1.6, from.z + Math.random() - 0.5], i * 3);
      velocity.push(V((Math.random() - 0.5) * 5, Math.random() * 4, (Math.random() - 0.5) * 5));
    }
    const g = new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(positions, 3));
    const points = new THREE.Points(g, new THREE.PointsMaterial({ color: color.clone().multiplyScalar(1.8), size: 0.16, transparent: true, toneMapped: false, depthWrite: false }));
    points.frustumCulled = false;
    scene.add(points);
    let age = 0;
    effects.add((dt) => {
      age += dt;
      for (let i = 0; i < count; i++) {
        const p = V(positions[i * 3], positions[i * 3 + 1], positions[i * 3 + 2]);
        velocity[i].multiplyScalar(1 - dt * 1.4);
        if (home && age > 0.5) velocity[i].add(home.clone().sub(p).multiplyScalar(dt * 4));
        p.addScaledVector(velocity[i], dt);
        positions.set([p.x, p.y, p.z], i * 3);
      }
      g.attributes.position.needsUpdate = true;
      points.material.opacity = Math.max(0, 1 - age / 2.4);
      if (age < 2.4) return false;
      scene.remove(points);
      g.dispose();
      return true;
    });
  }

  function ripple(at, color, reach = 8) {
    if (reduced) return;
    const ring = new THREE.Mesh(new THREE.RingGeometry(0.94, 1, 72), new THREE.MeshBasicMaterial({ color: color.clone().multiplyScalar(2), transparent: true, toneMapped: false, side: THREE.DoubleSide, depthWrite: false }));
    ring.rotation.x = -Math.PI / 2;
    ring.position.copy(at).setY(0.02);
    scene.add(ring);
    let age = 0;
    effects.add((dt) => {
      age += dt;
      ring.scale.setScalar(1 + ease(Math.min(1, age / 1.6)) * reach);
      ring.material.opacity = Math.max(0, 1 - age / 1.6);
      if (age < 1.6) return false;
      scene.remove(ring);
      return true;
    });
  }

  function beam(at, color) {
    if (reduced) return;
    const material = new THREE.ShaderMaterial({
      transparent: true, blending: THREE.AdditiveBlending, depthWrite: false, side: THREE.DoubleSide,
      uniforms: { color: { value: color }, strength: { value: 0 } },
      vertexShader: 'varying float y; varying vec3 n; varying vec3 v; void main(){ y = uv.y; n = normalize(normalMatrix*normal); vec4 p = modelViewMatrix*vec4(position,1.); v = -p.xyz; gl_Position = projectionMatrix*p; }',
      fragmentShader: 'uniform vec3 color; uniform float strength; varying float y; varying vec3 n; varying vec3 v; void main(){ float edge = pow(abs(dot(normalize(n), normalize(v))), 2.5); gl_FragColor = vec4(color, strength*edge*pow(1.-y, 2.)); }',
    });
    const column = new THREE.Mesh(new THREE.CylinderGeometry(1.1, 2.2, 12, 32, 1, true), material);
    column.position.copy(at).setY(6.6);
    scene.add(column);
    let age = 0;
    effects.add((dt) => {
      age += dt;
      material.uniforms.strength.value = 0.7 * Math.sin(Math.min(1, age / 1.8) * Math.PI);
      if (age < 1.8) return false;
      scene.remove(column);
      material.dispose();
      return true;
    });
  }

  // fly carries a copy of the point's node to where the new node will stand.
  function fly(e) {
    pulse = 1;
    ripple(POINT, COLOR.ice, 11);
    if (reduced) return;
    const ghost = make.node();
    ghost.userData.thaw(0);
    scene.add(ghost);
    e.object.visible = false;
    e.flying = FLIGHT;
    const from = POINT.clone().setY(3.1);
    const curve = new THREE.CubicBezierCurve3(from, from.clone().add(V(0, 7, 4)), e.at.clone().add(V(0, 8, 0)), e.at.clone());
    let age = 0;
    let trail = 0;
    e.ghost = ghost;
    effects.add((dt) => {
      age += dt;
      const t = ease(Math.min(1, age / FLIGHT));
      curve.getPoint(t, ghost.position);
      ghost.scale.setScalar(0.45 + 0.55 * t);
      ghost.rotation.y = (1 - t) * Math.PI * 1.5;
      if ((trail -= dt) < 0) { trail = 0.14; burst(ghost.position, COLOR.ice, 9, null); }
      if (age < FLIGHT) return false;
      scene.remove(ghost);
      e.flying = 0;
      e.ghost = null;
      e.object.visible = true;
      ripple(e.at, COLOR.ice, 4);
      return true;
    });
  }

  function happen(h) {
    const node = nodes.get(h.name) ?? [...nodes.values()].find((e) => e.claim?.name === h.name);
    if (h.type === 'restore' && node) {
      node.thaw = 0;
      fly(node);
      shoot({ kind: 'flight', of: node, length: FLIGHT + 1.2, rank: 3 });
    } else if (h.type === 'node-ready' && node) {
      beam(node.at, COLOR.warm);
      ripple(node.at, COLOR.warm, 6);
      shoot({ kind: 'node', of: node, length: 3, rank: 2 });
    } else if (h.type === 'node-gone' && node) {
      burst(node.at, COLOR.ice, 160, POINT.clone().setY(4));
      shoot({ kind: 'wide', length: 4, rank: 3 });
    } else if (h.type === 'pod' && h.machine) {
      pulse = 0.5;
      shoot({ kind: 'harbor', length: 5, rank: 4 });
    } else if (h.type === 'pod-running') {
      const e = [...pods.values()].find((p) => podKey(p.pod) === h.name);
      if (e) ripple(e.to.clone(), e.machine ? COLOR.machine : COLOR.warm, 2.5);
      shoot(h.machine ? { kind: 'harbor', length: 3, rank: 2 } : { kind: 'service', of: nodes.get(h.node), length: 3, rank: 1 });
    } else if (h.type === 'scale' && h.to > h.from) {
      shoot({ kind: 'point', length: 2.4, rank: 2 });
    } else if (h.type === 'action' && h.kind === 'exec') {
      const e = [...pods.values()].find((p) => podKey(p.pod) === h.pod);
      if (e) { ripple(e.to.clone(), COLOR.route, 2); shoot({ kind: 'thing', of: e, length: 3.5, rank: 4 }); }
    }
  }

  // ---- the camera

  function shoot(shot) {
    if (!director.on || clock < handsOn) return;
    const now = director.shot;
    // A shot is held long enough to be seen; only something that matters more cuts it short.
    if (!now || clock > now.until || (shot.rank > now.rank && clock > now.from + 1.2)) {
      director.shot = { ...shot, from: clock, until: clock + shot.length };
    } else {
      director.queue = director.queue.filter((q) => q.kind !== shot.kind).concat({ ...shot, at: clock }).slice(-3);
    }
  }

  function framing() {
    // Pulled back far enough to hold what there is.
    const busy = [...pods.values()].some((p) => p.machine) ? 1 : 0;
    const restored = [...nodes.values()].some((n) => n.kind === 'restored');
    return { target: V(busy * 2, 2, 0), position: V(busy * 3 + Math.sin(clock * 0.06) * (reduced ? 0 : 5), restored ? 17 : 13, restored ? 36 : 31) };
  }

  function view(shot) {
    if (!shot) return framing();
    const drift = V(Math.sin((clock - shot.from) * 0.35) * 1.2, 0, 0);
    if (shot.kind === 'point') return { target: POINT.clone().setY(4), position: POINT.clone().add(V(7, 7, 18)).add(drift) };
    if (shot.kind === 'flight') {
      const at = shot.of.ghost?.position ?? shot.of.at;
      return { target: at.clone().add(V(0, 1, 0)), position: at.clone().add(V(8, 6, 15)) };
    }
    if (shot.kind === 'node') return { target: shot.of.at.clone().add(V(0, 1.4, 0)), position: shot.of.at.clone().add(V(5, 6, 11)).add(drift) };
    if (shot.kind === 'harbor') return { target: HARBOR.clone().add(V(0, 1.4, 1)), position: HARBOR.clone().add(V(-4, 6, 13)).add(drift) };
    if (shot.kind === 'service' && shot.of) return { target: shot.of.at.clone().add(V(0, 1, 2)), position: shot.of.at.clone().add(V(-7, 9, 17)).add(drift) };
    if (shot.kind === 'thing') return { target: shot.of.object.position.clone(), position: shot.of.object.position.clone().add(V(-3, 3.5, 9)).add(drift) };
    return { target: V(0, 2, -2), position: V(-8, 19, 37).add(drift) };
  }

  function direct(dt) {
    if (clock < handsOn) return;
    if (director.shot && clock > director.shot.until) {
      director.queue = director.queue.filter((q) => clock - q.at < 4);
      const next = director.queue.shift();
      director.shot = next ? { ...next, from: clock, until: clock + next.length } : null;
    }
    const want = view(director.on ? director.shot : null);
    const wide = Math.max(1, Math.min(2.6, 1.35 / camera.aspect));
    want.position.sub(want.target).multiplyScalar(wide).add(want.target);
    const k = reduced ? 1 : 1 - Math.exp(-dt * 1.7);
    if (director.on || reduced || director.shot) {
      camera.position.lerp(want.position, k);
      controls.target.lerp(want.target, k);
    }
  }

  // ---- each frame

  let width = 0;
  let height = 0;
  function resize() {
    width = canvas.clientWidth;
    height = canvas.clientHeight;
    const ratio = Math.min(window.devicePixelRatio, 1.5);
    renderer.setPixelRatio(ratio);
    renderer.setSize(width, height, false);
    composer.setPixelRatio(ratio);
    composer.setSize(width, height);
    camera.aspect = width / height;
    // The panels cover parts of the canvas: the middle of the view is the middle of what is left.
    camera.setViewOffset(width, height, (inset.right - inset.left) / 2, (inset.bottom - inset.top) / 2, width, height);
    camera.updateProjectionMatrix();
  }

  let slow = 0;
  // elapsed is the real time since the last frame: the camera and what happens keep to it however slow the frames.
  function frame(elapsed) {
    const dt = Math.min(elapsed, 0.25);
    clock += elapsed;
    // A machine that cannot keep up does without the mirror and the glow.
    slow = elapsed > 0.04 ? slow + dt : Math.max(0, slow - dt);
    if (!keepQuality && slow > 8 && bloom.enabled) { bloom.enabled = false; floor.visible = false; }
    for (const fx of [...effects]) if (fx(dt)) effects.delete(fx);
    pulse = Math.max(0, pulse - dt * 1.1);
    crystal.userData.set(pointLit, pulse);
    if (!reduced) {
      sky.userData.tick(clock);
      snow.userData.tick(dt, clock);
      crystal.userData.rings.forEach((r, i) => { r.rotation.z += dt * (i ? -0.12 : 0.2); });
      crystal.userData.held.rotation.y += dt * 0.15;
      crystal.userData.held.position.y = 3.1 + Math.sin(clock * 0.8) * 0.15;
    }
    for (const e of nodes.values()) {
      if (e.kind === 'virtual') continue;
      if (!e.flying) e.thaw += (e.target - e.thaw) * (reduced ? 1 : 1 - Math.exp(-dt * 2));
      e.object.userData.thaw(e.thaw);
    }
    for (const e of pods.values()) {
      e.object.position.lerp(e.to, reduced ? 1 : 1 - Math.exp(-dt * 2.6));
      if (!reduced) {
        e.object.position.y += Math.sin(clock * 1.6 + e.born * 7) * dt * 0.12;
        if (e.object.userData.spin) e.object.userData.spin.rotation.z += dt;
        if (e.object.userData.spin) e.object.rotation.y += dt * 0.4;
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
    direct(elapsed);
    controls.update();
    composer.render();
  }

  // ---- for the page

  const screen = V(0, 0, 0);
  function project(at) {
    screen.copy(at).project(camera);
    return { x: (screen.x * 0.5 + 0.5) * width, y: (-screen.y * 0.5 + 0.5) * height, seen: screen.z < 1, depth: camera.position.distanceTo(at) };
  }

  // labels says where names belong on the screen now.
  function labels() {
    const out = [{ id: 'point', kind: 'point', ...project(POINT.clone().setY(10.4)) }];
    for (const e of nodes.values()) {
      const at = e.kind === 'virtual' ? HARBOR.clone().setY(4.6) : (e.ghost?.position ?? e.at).clone().add(V(0, e.kind === 'server' ? 4.6 : 3.7, 0));
      out.push({ id: `node:${e.name}`, kind: e.kind, entry: e, ...project(at) });
    }
    for (const e of pods.values()) {
      if (e.machine && e.object.visible) out.push({ id: `pod:${e.pod.uid}`, kind: 'machine', entry: e, ...project(e.object.position.clone().add(V(0, -1.05, 0))) });
    }
    for (const [id, e] of services) out.push({ id: `service:${id}`, kind: 'service', entry: e, ...project(e.object.position.clone().setY(3.5)) });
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

  function focus(id) {
    selected = id;
    const [kind, ...rest] = (id ?? '').split(':');
    const key = rest.join(':');
    handsOn = 0;
    director.queue = [];
    const hold = { from: clock, until: clock + 1e9, rank: 9 };
    if (kind === 'point') director.shot = { kind: 'point', ...hold };
    else if (kind === 'pod' && pods.has(key)) director.shot = { kind: 'thing', of: pods.get(key), ...hold };
    else if (kind === 'node' && nodes.has(key)) director.shot = nodes.get(key).kind === 'virtual' ? { kind: 'harbor', ...hold } : { kind: 'node', of: nodes.get(key), ...hold };
    else director.shot = null;
    if (!director.on && director.shot) {
      const want = view(director.shot);
      camera.position.copy(want.position);
      controls.target.copy(want.target);
      director.shot = null;
    }
  }

  function reset() {
    for (const name of [...nodes.keys()]) drop(name);
    for (const e of pods.values()) scene.remove(e.object);
    pods.clear();
    for (const id of [...services.keys()]) removeService(id);
    for (let i = 0; i < 3000 && effects.size; i++) for (const fx of [...effects]) if (fx(0.5)) effects.delete(fx);
    director.shot = null;
    director.queue = [];
    pulse = 0;
  }

  resize();
  return {
    sync, happen, frame, labels, focus, reset, resize,
    // shot asks for a view by name, as the tour does when it begins and ends.
    shot(kind, length) {
      handsOn = 0;
      director.queue = [];
      director.shot = director.on ? { kind, from: clock, until: clock + length, rank: 2 } : null;
    },
    setInset(next) { inset = next; resize(); },
    setDirector(on) { director.on = on; handsOn = 0; if (!on) director.shot = null; },
    get director() { return director.on; },
    get selected() { return selected; },
  };
}
