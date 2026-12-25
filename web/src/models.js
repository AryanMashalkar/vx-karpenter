// The things of the world, each made here from plain geometry: the point (a crystal holding a waiting node), nodes
// (bevelled racks on a hex deck), pods (lanterns), pod machines (capsules with their own reactor) and services
// (beacons). Geometry that every copy uses is made once; what a thing owns is given back by dispose.
import * as THREE from 'three';
import { RoundedBoxGeometry } from 'three/examples/jsm/geometries/RoundedBoxGeometry.js';

export const COLOR = {
  ice: new THREE.Color('#8fe6ff'),
  warm: new THREE.Color('#ffb257'),
  slate: new THREE.Color('#2c4468'),
  error: new THREE.Color('#ff6b6b'),
  machine: new THREE.Color('#d9a0ff'),
  route: new THREE.Color('#7ef0bd'),
  server: new THREE.Color('#8ea6d8'),
};

const shared = (resource) => {
  resource.userData.shared = true;
  return resource;
};

// dispose gives back the geometry and materials that belong to this thing alone.
export function dispose(object) {
  object.traverse((o) => {
    if (o.geometry && !o.geometry.userData.shared) o.geometry.dispose();
    for (const m of [o.material].flat()) if (m && !m.userData.shared) m.dispose();
    if (o.isInstancedMesh) o.dispose();
  });
}

const glow = (color, strength = 1.6, opacity = 1) =>
  new THREE.MeshBasicMaterial({ color: color.clone().multiplyScalar(strength), transparent: opacity < 1, opacity, toneMapped: false });
const metal = (color, extra) => new THREE.MeshStandardMaterial({ color, roughness: 0.38, metalness: 0.65, ...extra });

// A soft round light, for where a thing meets the ice.
let soft = null;
function softTexture() {
  if (soft || typeof document === 'undefined') return soft;
  const c = document.createElement('canvas');
  c.width = c.height = 128;
  const g = c.getContext('2d');
  const r = g.createRadialGradient(64, 64, 0, 64, 64, 64);
  r.addColorStop(0, 'rgba(255,255,255,1)');
  r.addColorStop(0.45, 'rgba(255,255,255,.45)');
  r.addColorStop(1, 'rgba(255,255,255,0)');
  g.fillStyle = r;
  g.fillRect(0, 0, 128, 128);
  soft = shared(new THREE.CanvasTexture(c));
  return soft;
}
const quad = shared(new THREE.PlaneGeometry(1, 1));

export function contact(color, size, opacity = 0.55) {
  const m = new THREE.Mesh(quad, new THREE.MeshBasicMaterial({
    color: color.clone(), map: softTexture(), transparent: true, opacity, depthWrite: false, blending: THREE.AdditiveBlending, toneMapped: false,
  }));
  m.rotation.x = -Math.PI / 2;
  m.position.y = 0.02;
  m.scale.setScalar(size);
  return m;
}

function hexSlab(radius, depth, bevel) {
  const s = new THREE.Shape();
  for (let i = 0; i < 6; i++) {
    const a = (i / 6) * Math.PI * 2;
    s[i ? 'lineTo' : 'moveTo'](Math.cos(a) * radius, Math.sin(a) * radius);
  }
  s.closePath();
  const g = new THREE.ExtrudeGeometry(s, { depth, bevelEnabled: true, bevelThickness: bevel, bevelSize: bevel, bevelSegments: 3 });
  g.rotateX(-Math.PI / 2);
  return shared(g);
}
const DECK = hexSlab(2.25, 0.26, 0.09);
const DECK_TOP = hexSlab(1.92, 0.05, 0.03);
const KEEL = shared(new THREE.CylinderGeometry(1.7, 0.8, 0.45, 6));
const DECK_EDGES = shared(new THREE.EdgesGeometry(DECK, 30));
const CABINET = shared(new RoundedBoxGeometry(0.66, 1, 0.7, 3, 0.06));
const CABINET_EDGES = shared(new THREE.EdgesGeometry(new THREE.BoxGeometry(0.68, 1.02, 0.72)));
const BLADE = shared(new RoundedBoxGeometry(0.52, 0.13, 0.04, 2, 0.015));
const LED = shared(new THREE.BoxGeometry(0.045, 0.035, 0.02));
const CAP = shared(new RoundedBoxGeometry(0.5, 0.07, 0.54, 2, 0.02));
const RIM = shared(new THREE.TorusGeometry(2.36, 0.028, 6, 6));
export const TOP = { restored: 2.9, server: 3.5 };

// node gives a deck of racks whose look follows how far it has thawed: 0 is a shape of ice, 1 a lit node.
export function node(kind = 'restored') {
  const group = new THREE.Group();
  const ice = { transparent: true, emissive: COLOR.ice.clone() };
  const deck = metal('#24395c', ice);
  const cabinet = metal('#1a2946', ice);
  const blade = metal('#32496f', ice);
  const cap = metal('#3a547f', ice);
  const wire = new THREE.LineBasicMaterial({ color: COLOR.ice, transparent: true, opacity: 0.3 });
  const trim = glow(COLOR.warm, 1.6);
  const leds = new THREE.MeshBasicMaterial({ toneMapped: false, transparent: true });

  const at = (geometry, material, y) => {
    const mesh = new THREE.Mesh(geometry, material);
    mesh.position.y = y;
    group.add(mesh);
    return mesh;
  };
  at(DECK, deck, 0.5);
  at(DECK_TOP, blade, 0.86);
  at(KEEL, deck, 0.18);
  const outline = new THREE.LineSegments(DECK_EDGES, wire);
  outline.position.y = 0.5;
  group.add(outline);
  const rim = at(RIM, trim, 0.66);
  rim.rotation.x = Math.PI / 2;

  const heights = kind === 'server' ? [2.3, 2.3, 2.3, 2.3] : [1.35, 1.8, 1.6, 1.2];
  const PER = 6;
  const cabinets = new THREE.InstancedMesh(CABINET, cabinet, 4);
  const caps = new THREE.InstancedMesh(CAP, cap, 4);
  const blades = new THREE.InstancedMesh(BLADE, blade, 4 * PER);
  const lights = new THREE.InstancedMesh(LED, leds, 4 * PER * 3);
  const m = new THREE.Matrix4();
  const tint = new THREE.Color();
  let b = 0;
  let l = 0;
  heights.forEach((h, i) => {
    const x = (i - 1.5) * 0.76;
    const z = -0.55 - (i === 0 || i === 3 ? 0 : 0.12);
    cabinets.setMatrixAt(i, m.makeScale(1, h, 1).setPosition(x, 0.95 + h / 2, z));
    caps.setMatrixAt(i, m.identity().setPosition(x, 0.98 + h, z));
    const edge = new THREE.LineSegments(CABINET_EDGES, wire);
    edge.position.set(x, 0.95 + h / 2, z);
    edge.scale.y = h;
    group.add(edge);
    for (let k = 0; k < PER; k++) {
      const y = 1.06 + (k + 0.5) * ((h - 0.2) / PER);
      blades.setMatrixAt(b++, m.identity().setPosition(x, y, z + 0.355));
      for (let j = 0; j < 3; j++) {
        lights.setMatrixAt(l, m.identity().setPosition(x - 0.19 + j * 0.075, y, z + 0.385));
        // The same pattern every time: some lit in the node's colour, some dim.
        const v = ((i * 31 + k * 17 + j * 7) % 11) / 10;
        lights.setColorAt(l++, tint.setScalar(j === 0 ? 1.5 : v > 0.55 ? 1 : 0.18));
      }
    }
  });
  group.add(cabinets, caps, blades, lights);
  const base = contact(COLOR.warm, 7.5, 0.3);
  group.add(base);

  const cold = new THREE.Color('#bdf1ff');
  const mine = [deck, cabinet, blade, cap];
  const colours = mine.map((x) => x.color.clone());
  group.userData.thaw = (t, failed) => {
    const warm = failed ? COLOR.error : kind === 'server' ? COLOR.server : COLOR.warm;
    mine.forEach((x, i) => {
      x.color.copy(cold).lerp(colours[i], t);
      x.opacity = 0.3 + 0.7 * t;
      x.depthWrite = t > 0.6;
      x.emissiveIntensity = 0.32 * (1 - t);
    });
    wire.opacity = 0.85 - 0.63 * t;
    trim.color.copy(cold).lerp(warm, t).multiplyScalar(0.9 + 0.8 * t);
    leds.color.copy(cold).lerp(warm, t).multiplyScalar(0.25 + 1.35 * Math.max(0, t - 0.3) / 0.7);
    base.material.color.copy(cold).lerp(warm, t);
  };
  group.userData.thaw(1);
  return group;
}

const POD = shared(new RoundedBoxGeometry(0.34, 0.34, 0.34, 3, 0.07));
const SHELL = shared(new THREE.EdgesGeometry(new THREE.BoxGeometry(0.48, 0.48, 0.48)));

export function lantern() {
  const group = new THREE.Group();
  const core = new THREE.Mesh(POD, glow(COLOR.warm, 1.5));
  const shell = new THREE.LineSegments(SHELL, new THREE.LineBasicMaterial({ color: '#ffffff', transparent: true, opacity: 0.45 }));
  group.add(core, shell);
  group.userData.paint = (color, strength) => core.material.color.copy(color).multiplyScalar(strength);
  return group;
}

const GLASS = shared(new THREE.CapsuleGeometry(0.6, 0.75, 8, 24));
const HEART = shared(new THREE.IcosahedronGeometry(0.3, 0));
const PLATE = hexSlab(0.78, 0.1, 0.05);
const COLLAR = shared(new THREE.CylinderGeometry(0.46, 0.55, 0.16, 6));
const GIMBAL = shared(new THREE.TorusGeometry(0.92, 0.028, 8, 64));
const FIN = shared(new RoundedBoxGeometry(0.08, 0.6, 0.32, 2, 0.03));

// machine is a pod that is a virtax machine of its own: its heart sealed in glass, turning inside two rings.
export function machine() {
  const group = new THREE.Group();
  const glass = new THREE.MeshStandardMaterial({ color: '#8a6ad6', emissive: COLOR.machine.clone(), emissiveIntensity: 0.18, metalness: 0.4, roughness: 0.08, transparent: true, opacity: 0.3, depthWrite: false });
  const steel = metal('#453568');
  const heart = new THREE.Mesh(HEART, glow(COLOR.machine, 2.1));
  const shell = new THREE.Mesh(GLASS, glass);
  const plate = new THREE.Mesh(PLATE, steel);
  plate.position.y = -1.18;
  const collars = [-0.82, 0.82].map((y) => {
    const c = new THREE.Mesh(COLLAR, steel);
    c.position.y = y;
    if (y > 0) c.rotation.x = Math.PI;
    return c;
  });
  const ringLight = glow(COLOR.machine, 1.35);
  const rings = [0.5, -0.9].map((tilt) => {
    const holder = new THREE.Group();
    const r = new THREE.Mesh(GIMBAL, ringLight);
    r.rotation.x = Math.PI / 2 + tilt * 0.55;
    holder.add(r);
    return holder;
  });
  const fins = new THREE.Group();
  for (let i = 0; i < 3; i++) {
    const a = (i / 3) * Math.PI * 2;
    const f = new THREE.Mesh(FIN, steel);
    f.position.set(Math.cos(a) * 0.72, -0.75, Math.sin(a) * 0.72);
    f.rotation.y = -a + Math.PI / 2;
    fins.add(f);
  }
  const base = contact(COLOR.machine, 4.2, 0.4);
  base.position.y = -2.05;
  group.add(heart, shell, plate, ...collars, ...rings, fins, base);
  group.userData.spin = (dt) => {
    heart.rotation.y += dt * 1.3;
    heart.rotation.x += dt * 0.7;
    rings[0].rotation.y += dt * 0.9;
    rings[1].rotation.y -= dt * 0.6;
  };
  group.userData.paint = (color, strength) => {
    heart.material.color.copy(color).multiplyScalar(strength);
    ringLight.color.copy(color).multiplyScalar(strength * 0.7);
    glass.emissive.copy(color);
    base.material.color.copy(color);
  };
  return group;
}

const MAST = shared(new THREE.CylinderGeometry(0.05, 0.12, 2.4, 8));
const HEAD = shared(new THREE.OctahedronGeometry(0.28));
const ARCH = shared(new THREE.TorusGeometry(1.25, 0.07, 10, 48, Math.PI));

export function beacon(gateway) {
  const group = new THREE.Group();
  const mast = new THREE.Mesh(MAST, metal('#35566b'));
  mast.position.y = 1.2;
  const head = new THREE.Mesh(HEAD, glow(COLOR.route, 1.8));
  head.position.y = 2.6;
  group.add(mast, head, contact(COLOR.route, gateway ? 4.5 : 2.4, 0.3));
  if (gateway) group.add(new THREE.Mesh(ARCH, glow(COLOR.route, 1.3)));
  group.userData.head = head;
  return group;
}

// point gives the crystal: a node frozen at one moment, which every restored node is a copy of.
export function point() {
  const group = new THREE.Group();
  const profile = [[0, 0], [2.6, 0.5], [3.15, 3.2], [2.7, 6.4], [0, 9.2]].map(([x, y]) => new THREE.Vector2(x, y));
  const geometry = new THREE.LatheGeometry(profile, 7).toNonIndexed();
  geometry.computeVertexNormals();
  const glass = new THREE.MeshStandardMaterial({
    color: '#5fc8ee', emissive: '#1b6f96', emissiveIntensity: 0.6, metalness: 0.3, roughness: 0.08, flatShading: true,
    transparent: true, opacity: 0.22, side: THREE.DoubleSide, depthWrite: false,
  });
  const crystal = new THREE.Mesh(geometry, glass);
  const lines = new THREE.LineSegments(new THREE.EdgesGeometry(geometry), new THREE.LineBasicMaterial({ color: COLOR.ice, transparent: true, opacity: 0.6 }));
  const held = node();
  held.userData.thaw(0.42);
  held.scale.setScalar(0.78);
  held.position.y = 2.4;
  const rings = [3.9, 4.5].map((r, i) => {
    const ring = new THREE.Mesh(new THREE.TorusGeometry(r, 0.03, 6, 90, Math.PI * (1.25 + i * 0.3)), glow(COLOR.ice, 1.4, 0.8));
    ring.rotation.x = Math.PI / 2;
    ring.position.y = 0.3 + i * 0.25;
    group.add(ring);
    return ring;
  });
  const plinth = new THREE.Mesh(hexSlab(3.8, 0.3, 0.14), metal('#10213d'));
  plinth.position.y = 0.05;
  const light = new THREE.PointLight('#79dcff', 60, 26, 1.8);
  light.position.y = 4.5;
  group.add(plinth, held, crystal, lines, light, contact(COLOR.ice, 14, 0.4));
  group.userData = {
    held, rings,
    // lit is 1 while the point can be restored from, and pulse is the flash of a restore leaving it.
    set(lit, pulse) {
      glass.opacity = 0.1 + 0.1 * lit + 0.1 * pulse;
      glass.emissiveIntensity = 0.15 + 0.3 * lit + 0.6 * pulse;
      lines.material.color.copy(lit > 0.5 ? COLOR.ice : COLOR.error);
      light.intensity = 6 + 14 * lit + 60 * pulse;
    },
  };
  return group;
}
