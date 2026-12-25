// The things of the world, each made here from plain geometry: the point (a crystal holding a waiting node), nodes
// (hex daises with lit towers), pods (lanterns), pod machines (small craft) and services (beacons).
import * as THREE from 'three';

export const COLOR = {
  ice: new THREE.Color('#8fe6ff'),
  warm: new THREE.Color('#ffb257'),
  slate: new THREE.Color('#2c4468'),
  error: new THREE.Color('#ff6b6b'),
  machine: new THREE.Color('#d9a0ff'),
  route: new THREE.Color('#7ef0bd'),
  server: new THREE.Color('#5b6f96'),
};

const glow = (color, strength = 1.6, opacity = 1) =>
  new THREE.MeshBasicMaterial({ color: color.clone().multiplyScalar(strength), transparent: opacity < 1, opacity, toneMapped: false });
const edges = (geometry, color, opacity) =>
  new THREE.LineSegments(new THREE.EdgesGeometry(geometry), new THREE.LineBasicMaterial({ color, transparent: true, opacity }));

// A facade of windows, some lit, the same every time for the same seed.
function windows(seed) {
  const c = document.createElement('canvas');
  c.width = 32; c.height = 64;
  const g = c.getContext('2d');
  g.fillStyle = '#000'; g.fillRect(0, 0, 32, 64);
  let n = seed * 9301 + 49297;
  for (let y = 5; y < 60; y += 8) {
    for (let x = 5; x < 27; x += 9) {
      n = (n * 9301 + 49297) % 233280;
      if (n / 233280 > 0.38) { g.fillStyle = '#fff'; g.fillRect(x, y, 4, 4); }
    }
  }
  const t = new THREE.CanvasTexture(c);
  t.colorSpace = THREE.SRGBColorSpace;
  t.magFilter = THREE.NearestFilter;
  return t;
}
const facades = [1, 2, 3, 4].map((s) => (typeof document === 'undefined' ? null : windows(s)));

// node gives a dais whose look follows how far it has thawed: 0 is a shape of ice, 1 a lit node.
export function node(kind = 'restored') {
  const group = new THREE.Group();
  const solid = [];
  const wire = [];
  const lamps = [];
  const body = (geometry, y, facade) => {
    const material = new THREE.MeshStandardMaterial({
      color: COLOR.slate.clone(), roughness: 0.42, metalness: 0.55, transparent: true,
      emissive: COLOR.warm.clone(), emissiveMap: facade ?? null, emissiveIntensity: facade ? 1.8 : 0,
    });
    const mesh = new THREE.Mesh(geometry, material);
    mesh.position.y = y;
    const lines = edges(geometry, COLOR.ice, 0.3);
    lines.position.y = y;
    group.add(mesh, lines);
    solid.push(material);
    wire.push(lines.material);
    return mesh;
  };
  body(new THREE.CylinderGeometry(2.25, 1.9, 0.5, 6), 0.55);
  body(new THREE.CylinderGeometry(1.5, 0.7, 0.45, 6), 0.1);
  const heights = kind === 'server' ? [2.6, 1.3, 1.9, 1.0] : [1.7, 1.1, 1.35, 0.8];
  heights.forEach((h, i) => {
    const a = Math.PI / 6 + (i * Math.PI) / 2 + 0.25;
    const tower = body(new THREE.BoxGeometry(0.55, h, 0.55), 0.8 + h / 2, facades[i]);
    tower.position.x = Math.cos(a) * 1.55;
    tower.position.z = Math.sin(a) * 1.25 - 0.2;
    group.children.at(-1).position.copy(tower.position);
    const lamp = new THREE.Mesh(new THREE.BoxGeometry(0.16, 0.08, 0.16), glow(COLOR.warm, 2));
    lamp.position.set(tower.position.x, 0.86 + h, tower.position.z);
    group.add(lamp);
    lamps.push(lamp.material);
  });
  const rim = new THREE.Mesh(new THREE.TorusGeometry(2.32, 0.035, 6, 6), glow(COLOR.warm, 1.8));
  rim.rotation.set(Math.PI / 2, 0, 0);
  rim.position.y = 0.8;
  group.add(rim);

  const cold = new THREE.Color('#bdf1ff');
  group.userData.thaw = (t, failed) => {
    const warm = failed ? COLOR.error : kind === 'server' ? COLOR.server : COLOR.warm;
    for (const m of solid) {
      m.color.copy(cold).lerp(COLOR.slate, t);
      m.opacity = 0.28 + 0.72 * t;
      m.depthWrite = t > 0.6;
      if (m.emissiveMap) m.emissiveIntensity = Math.max(0, t - 0.55) * 4;
      else { m.emissive.copy(cold); m.emissiveIntensity = 0.3 * (1 - t); }
    }
    for (const m of wire) m.opacity = 0.85 - 0.6 * t;
    rim.material.color.copy(cold).lerp(warm, t).multiplyScalar(0.9 + t);
    for (const m of lamps) m.color.copy(cold).lerp(warm, t).multiplyScalar(0.6 + 1.6 * t);
  };
  group.userData.thaw(1);
  return group;
}

export function lantern() {
  const group = new THREE.Group();
  const core = new THREE.Mesh(new THREE.BoxGeometry(0.34, 0.34, 0.34), glow(COLOR.warm, 1.5));
  const shell = edges(new THREE.BoxGeometry(0.5, 0.5, 0.5), '#ffffff', 0.45);
  group.add(core, shell);
  group.userData.paint = (color, strength) => core.material.color.copy(color).multiplyScalar(strength);
  return group;
}

export function craft() {
  const group = new THREE.Group();
  const hull = new THREE.Mesh(new THREE.OctahedronGeometry(0.55, 0),
    new THREE.MeshStandardMaterial({ color: '#3a2d63', metalness: 0.7, roughness: 0.25, emissive: COLOR.machine, emissiveIntensity: 0.25, flatShading: true }));
  hull.scale.set(1, 1.35, 1);
  const lines = edges(hull.geometry, COLOR.machine, 0.9);
  lines.scale.copy(hull.scale);
  const core = new THREE.Mesh(new THREE.SphereGeometry(0.17, 12, 10), glow(COLOR.machine, 2.2));
  core.position.y = 0.95;
  const ring = new THREE.Mesh(new THREE.TorusGeometry(0.85, 0.025, 6, 40), glow(COLOR.machine, 1.4));
  ring.rotation.x = Math.PI / 2;
  group.add(hull, lines, core, ring);
  group.userData.spin = ring;
  group.userData.paint = (color, strength) => {
    core.material.color.copy(color).multiplyScalar(strength);
    ring.material.color.copy(color).multiplyScalar(strength * 0.65);
    hull.material.emissive.copy(color);
  };
  return group;
}

export function beacon(gateway) {
  const group = new THREE.Group();
  const mast = new THREE.Mesh(new THREE.CylinderGeometry(0.05, 0.12, 2.4, 8), new THREE.MeshStandardMaterial({ color: '#35566b', metalness: 0.6, roughness: 0.3 }));
  mast.position.y = 1.2;
  const head = new THREE.Mesh(new THREE.OctahedronGeometry(0.28), glow(COLOR.route, 1.8));
  head.position.y = 2.6;
  group.add(mast, head);
  if (gateway) {
    const arch = new THREE.Mesh(new THREE.TorusGeometry(1.7, 0.09, 8, 48, Math.PI), glow(COLOR.route, 1.3));
    group.add(arch);
  }
  group.userData.head = head;
  return group;
}

// point gives the crystal: a node frozen at one moment, which every restored node is a copy of.
export function point() {
  const group = new THREE.Group();
  const profile = [[0, 0], [2.5, 0.5], [3.0, 3.2], [2.55, 6.6], [0, 9.4]].map(([x, y]) => new THREE.Vector2(x, y));
  const geometry = new THREE.LatheGeometry(profile, 7).toNonIndexed();
  geometry.computeVertexNormals();
  const glass = new THREE.MeshStandardMaterial({
    color: '#5fc8ee', emissive: '#1b6f96', emissiveIntensity: 0.6, metalness: 0.3, roughness: 0.08, flatShading: true,
    transparent: true, opacity: 0.26, side: THREE.DoubleSide, depthWrite: false,
  });
  const crystal = new THREE.Mesh(geometry, glass);
  const lines = edges(geometry, COLOR.ice, 0.75);
  const held = node();
  held.userData.thaw(0.3);
  held.scale.setScalar(0.72);
  held.position.y = 3.1;
  const rings = [3.9, 4.5].map((r, i) => {
    const ring = new THREE.Mesh(new THREE.TorusGeometry(r, 0.03, 6, 90, Math.PI * (1.25 + i * 0.3)), glow(COLOR.ice, 1.4, 0.8));
    ring.rotation.x = Math.PI / 2;
    ring.position.y = 0.3 + i * 0.25;
    group.add(ring);
    return ring;
  });
  const plinth = new THREE.Mesh(new THREE.CylinderGeometry(3.4, 4.2, 0.35, 7), new THREE.MeshStandardMaterial({ color: '#10213d', metalness: 0.6, roughness: 0.35 }));
  plinth.position.y = 0.1;
  const light = new THREE.PointLight('#79dcff', 60, 26, 1.8);
  light.position.y = 4.5;
  group.add(plinth, held, crystal, lines, light);
  group.userData = {
    held, rings,
    // lit is 1 while the point can be restored from, and pulse is the flash of a restore leaving it.
    set(lit, pulse) {
      glass.opacity = 0.12 + 0.12 * lit + 0.07 * pulse;
      glass.emissiveIntensity = 0.15 + 0.3 * lit + 0.45 * pulse;
      lines.material.color.copy(lit > 0.5 ? COLOR.ice : COLOR.error);
      light.intensity = 8 + 22 * lit + 40 * pulse;
    },
  };
  return group;
}
