// The frozen lake at blue hour that everything stands on.
import * as THREE from 'three';
import { Reflector } from 'three/examples/jsm/objects/Reflector.js';

const noise = `
float hash(vec2 p){return fract(sin(dot(p,vec2(127.1,311.7)))*43758.5453);}
float noise(vec2 p){vec2 i=floor(p),f=fract(p);f=f*f*(3.-2.*f);
 return mix(mix(hash(i),hash(i+vec2(1,0)),f.x),mix(hash(i+vec2(0,1)),hash(i+vec2(1,1)),f.x),f.y);}
float fbm(vec2 p){float a=.5,s=0.;for(int i=0;i<4;i++){s+=a*noise(p);p*=2.03;a*=.5;}return s;}`;

export function sky() {
  const material = new THREE.ShaderMaterial({
    side: THREE.BackSide, depthWrite: false, uniforms: { time: { value: 0 } },
    vertexShader: 'varying vec3 d; void main(){ d = normalize(position); gl_Position = projectionMatrix*modelViewMatrix*vec4(position,1.); }',
    fragmentShader: `uniform float time; varying vec3 d; ${noise}
    void main(){
      float h = max(d.y, 0.);
      vec3 c = mix(vec3(.085,.19,.33), vec3(.012,.025,.075), pow(h,.45));
      c += vec3(.26,.10,.09) * exp(-h*22.) * (.2 + .8*smoothstep(-.4,1., -d.z));
      float a = atan(d.x, -d.z);
      float band = fbm(vec2(a*3.2 + time*.025, h*2.));
      float curtain = smoothstep(.06,.2,h-band*.14) * (1.-smoothstep(.2,.55,h-band*.3));
      float rays = .45 + .55*fbm(vec2(a*26. + band*6., time*.06));
      c += mix(vec3(.02,.38,.27), vec3(.2,.1,.42), smoothstep(.18,.42,h)) * curtain * rays * smoothstep(.35,.75,band) * 1.1;
      vec2 s = vec2(a*190., h*190.);
      c += step(.9965, hash(floor(s))) * smoothstep(.45,.1,length(fract(s)-.5)) * smoothstep(.04,.3,h) * .8;
      gl_FragColor = vec4(c,1.);
      #include <colorspace_fragment>
    }`,
  });
  const mesh = new THREE.Mesh(new THREE.SphereGeometry(400, 48, 32), material);
  mesh.userData.tick = (t) => { material.uniforms.time.value = t; };
  return mesh;
}

// Four ranges, each paler and hazier than the one before it, snow on what stands high, their feet lost in fog.
export function mountains() {
  const group = new THREE.Group();
  const ranges = [[125, 10, '#0b1a34', 0.22, 1.7], [160, 17, '#122544', 0.38, 4.2], [200, 26, '#182f54', 0.55, 2.9], [245, 38, '#213c66', 0.72, 5.3]];
  for (const [radius, height, rock, haze, seed] of ranges) {
    const n = 360;
    const positions = [];
    const up = [];
    const peak = (i) => {
      const a = ((i % n) / n) * Math.PI * 2;
      const fold = (f, o) => 1 - Math.abs(Math.sin(a * f + o));
      const ridge = fold(7, seed) * 0.5 + fold(17, seed * 3) * 0.27 + fold(41, seed * 7) * 0.15 + fold(89, seed) * 0.08;
      return [Math.sin(a) * radius, 1 + height * ridge ** 1.7 * (0.65 + 0.35 * Math.sin(a * 3 + seed)), Math.cos(a) * radius];
    };
    for (let i = 0; i < n; i++) {
      const [ax, ay, az] = peak(i);
      const [bx, by, bz] = peak(i + 1);
      positions.push(ax, -1, az, bx, -1, bz, bx, by, bz, ax, -1, az, bx, by, bz, ax, ay, az);
      up.push(0, 0, by / height, 0, by / height, ay / height);
    }
    const g = new THREE.BufferGeometry();
    g.setAttribute('position', new THREE.Float32BufferAttribute(positions, 3));
    g.setAttribute('up', new THREE.Float32BufferAttribute(up, 1));
    const material = new THREE.ShaderMaterial({
      side: THREE.DoubleSide,
      uniforms: { rock: { value: new THREE.Color(rock) }, haze: { value: haze } },
      vertexShader: 'attribute float up; varying float h; varying vec3 w; void main(){ h = up; w = position; gl_Position = projectionMatrix*modelViewMatrix*vec4(position,1.); }',
      fragmentShader: `uniform vec3 rock; uniform float haze; varying float h; varying vec3 w; ${noise}
      void main(){
        float n = fbm(vec2(atan(w.x,w.z)*38., w.y*.22));
        vec3 c = rock * (.75 + .5*n);
        c = mix(c, vec3(.30,.44,.62), smoothstep(.46,.72, h + (n-.5)*.55) * (.34 - .22*haze));
        vec3 air = vec3(.085,.19,.33) + vec3(.09,.035,.03)*smoothstep(-.2,1.,-w.z/length(w.xz));
        c = mix(c, air, clamp(haze + (1.-smoothstep(0.,.3,h))*.4, 0., 1.));
        gl_FragColor = vec4(c,1.);
        #include <colorspace_fragment>
      }`,
    });
    group.add(new THREE.Mesh(g, material));
  }
  return group;
}

// The face of the ice: cracks, frost and the fade to the far shore, over whatever it reflects.
const surface = `
      float crack(vec2 p){ vec2 i=floor(p),f=fract(p); float a=8.,b=8.;
        for(int y=-1;y<=1;y++)for(int x=-1;x<=1;x++){ vec2 g=vec2(x,y); vec2 r=g+vec2(hash(i+g),hash(i+g+7.3))-f;
          float d=dot(r,r); if(d<a){b=a;a=d;} else if(d<b) b=d; }
        return 1.-smoothstep(.0,.045,sqrt(b)-sqrt(a)); }
vec3 frost(vec3 color, vec2 p, vec3 mirrored){
  vec3 c = color * (.7 + .6*fbm(p*.12)) + mirrored;
  float near = 1.-smoothstep(14.,48.,length(p));
  c += vec3(.16,.34,.46) * crack(p*.23 + fbm(p*.3)*.7) * .3 * near;
  c += vec3(.05,.09,.13) * smoothstep(.55,.8,fbm(p*.55)) * near;
  return mix(c, vec3(.07,.15,.27), smoothstep(60.,150.,length(p)));
}`;

// flatIce is the same ice with no mirror in it, for a machine that cannot draw one.
export function flatIce() {
  const material = new THREE.ShaderMaterial({
    uniforms: { color: { value: new THREE.Color('#0c2344') } },
    vertexShader: 'varying vec3 w; void main(){ w = (modelMatrix*vec4(position,1.)).xyz; gl_Position = projectionMatrix*modelViewMatrix*vec4(position,1.); }',
    fragmentShader: `uniform vec3 color; varying vec3 w; ${noise} ${surface}
      void main(){
        gl_FragColor = vec4(frost(color, w.xz, vec3(.02,.05,.09)),1.);
        #include <tonemapping_fragment>
        #include <colorspace_fragment>
      }`,
  });
  const mesh = new THREE.Mesh(new THREE.CircleGeometry(260, 64), material);
  mesh.rotation.x = -Math.PI / 2;
  mesh.position.y = -0.3;
  return mesh;
}

// ice is a mirror seen through frost: a reflection, broken by ripples and cracks, fading into the far shore.
export function ice() {
  const shader = {
    uniforms: { color: { value: null }, tDiffuse: { value: null }, textureMatrix: { value: null } },
    vertexShader: `uniform mat4 textureMatrix; varying vec4 vUv; varying vec3 w;
      void main(){ vUv = textureMatrix*vec4(position,1.); w = (modelMatrix*vec4(position,1.)).xyz;
      gl_Position = projectionMatrix*modelViewMatrix*vec4(position,1.); }`,
    fragmentShader: `uniform sampler2D tDiffuse; uniform vec3 color; varying vec4 vUv; varying vec3 w; ${noise}
      ${surface}
      void main(){
        vec2 ripple = vec2(fbm(w.xz*1.7), fbm(w.xz*1.7+9.)) - .47;
        vec4 uv = vUv; uv.xy += ripple * .045 * uv.w;
        vec3 mirror = texture2DProj(tDiffuse, uv).rgb;
        for(int i=1;i<4;i++) mirror += texture2DProj(tDiffuse, uv + vec4(0.,float(i)*.006*uv.w,0.,0.)).rgb;
        mirror /= 4.;
        vec3 c = frost(color, w.xz, mirror * .42);
        gl_FragColor = vec4(c,1.);
        #include <tonemapping_fragment>
        #include <colorspace_fragment>
      }`,
  };
  const size = Math.min(1024, Math.max(256, Math.round(window.innerWidth * 0.6)));
  const mirror = new Reflector(new THREE.CircleGeometry(200, 64), { shader, color: '#081a31', textureWidth: size, textureHeight: size, clipBias: 0.003 });
  mirror.rotation.x = -Math.PI / 2;
  mirror.position.y = -0.12;
  // resize sets the fineness of the reflection, never finer than the window calls for.
  mirror.userData.resize = (n) => mirror.getRenderTarget().setSize(Math.min(n, size), Math.min(n, size));
  return mirror;
}

export function snow(count = 700) {
  const positions = new Float32Array(count * 3);
  for (let i = 0; i < count; i++) {
    positions[i * 3] = (Math.random() - 0.5) * 60;
    positions[i * 3 + 1] = Math.random() * 22;
    positions[i * 3 + 2] = (Math.random() - 0.5) * 50;
  }
  const g = new THREE.BufferGeometry();
  g.setAttribute('position', new THREE.BufferAttribute(positions, 3));
  const points = new THREE.Points(g, new THREE.PointsMaterial({ color: '#cfeeff', size: 0.07, transparent: true, opacity: 0.6, depthWrite: false }));
  points.userData.tick = (dt, t) => {
    for (let i = 0; i < count; i++) {
      positions[i * 3 + 1] -= dt * (0.25 + (i % 7) * 0.04);
      positions[i * 3] += Math.sin(t + i) * dt * 0.08;
      if (positions[i * 3 + 1] < 0) positions[i * 3 + 1] = 22;
    }
    g.attributes.position.needsUpdate = true;
  };
  return points;
}
