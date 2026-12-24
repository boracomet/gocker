// The drawing "The panel starts closed to the internet" on the front page, in three dimensions.
// Small containers travel from your devices through a glass tunnel to the gopher on its whale. What comes from everybody
// else bounces off a dome. Everything is a function of the time, so one still picture tells the same story.
//
// site/tunnel.js is made from this file: cd scripts/tunnel && npm install --ignore-scripts && npm run build
import {
  BoxGeometry, CanvasTexture, CapsuleGeometry, CatmullRomCurve3, CircleGeometry, Color, CylinderGeometry, DirectionalLight, DoubleSide, FrontSide, Group,
  HemisphereLight, InstancedMesh, Matrix4, Mesh, MeshBasicMaterial, MeshStandardMaterial, PCFShadowMap, PerspectiveCamera, PlaneGeometry, Scene,
  ShaderMaterial, ShadowMaterial, SphereGeometry, SRGBColorSpace, TorusGeometry, TubeGeometry, Vector3, WebGLRenderer,
} from 'three';
import { RoundedBoxGeometry } from 'three/examples/jsm/geometries/RoundedBoxGeometry.js';

const C = { navy: '#16233d', whale: '#35558c', fin: '#2b4470', cream: '#f4e9d8', apricot: '#eba25f', brown: '#d98b48', dark: '#5b3216', coral: '#e4572e', teal: '#2b7a75', sea: '#3d7f9a', foam: '#7fb4c9', white: '#ffffff', grey: '#8fa3bb' };
const v = (x, y, z) => new Vector3(x, y, z);
const clay = (color, more) => new MeshStandardMaterial({ color, roughness: .72, ...more });
const ease = (x) => x * x * (3 - 2 * x), clamp = (x) => Math.min(1, Math.max(0, x)), mod = (x) => x - Math.floor(x);

function mesh(geometry, material, x = 0, y = 0, z = 0, scale) {
  const m = new Mesh(geometry, material);
  m.position.set(x, y, z);
  if (scale) m.scale.set(...scale);
  m.castShadow = m.receiveShadow = true;
  return m;
}
const ball = (color, x, y, z, scale) => mesh(new SphereGeometry(1, 36, 24), color.isMaterial ? color : clay(color), x, y, z, scale);

function picture(w, h, draw) {
  const c = document.createElement('canvas');
  c.width = w; c.height = h;
  draw(c.getContext('2d'));
  const t = new CanvasTexture(c);
  t.colorSpace = SRGBColorSpace; t.anisotropy = 4;
  return t;
}

// glass is clear where you look straight at it and bright at its edge. A ring runs over it from the place that was hit.
function glass(base, edge, power, side = FrontSide) {
  return new ShaderMaterial({
    transparent: true, depthWrite: false, side,
    uniforms: { tint: { value: new Color() }, coral: { value: new Color(C.coral) }, base: { value: base }, edge: { value: edge }, power: { value: power }, hit: { value: v(0, 0, 0) }, age: { value: 9 } },
    vertexShader: 'varying vec3 n, e, p; void main() { vec4 m = modelViewMatrix * vec4(position, 1.); n = normalize(normalMatrix * normal); e = normalize(-m.xyz); p = position; gl_Position = projectionMatrix * m; }',
    fragmentShader: `varying vec3 n, e, p; uniform vec3 tint, coral, hit; uniform float base, edge, power, age;
      void main() {
        float rim = pow(1. - abs(dot(normalize(n), normalize(e))), power), ring = smoothstep(.2, 0., abs(distance(p, hit) - age * 2.1)) * max(0., 1. - age / 1.2);
        gl_FragColor = vec4(mix(tint, coral, ring), base + rim * edge + ring * .6);
        #include <colorspace_fragment>
      }`,
  });
}

function devices() {
  const g = new Group(), shell = clay(C.navy, { roughness: .45 });
  const ui = (w, h, rows) => new MeshBasicMaterial({ map: picture(w, h, (c) => {
    c.fillStyle = '#eaf2f7'; c.fillRect(0, 0, w, h);
    c.fillStyle = C.whale; c.fillRect(0, 0, w, h * .14);
    for (let i = 0; i < rows; i++) {
      const y = h * (.22 + i * .74 / rows), high = h * .56 / rows;
      c.fillStyle = '#fff'; c.beginPath(); c.roundRect(w * .07, y, w * .86, high, 8); c.fill();
      c.fillStyle = ['#e4572e', '#35558c', '#2b7a75', '#eba25f'][i % 4]; c.beginPath(); c.roundRect(w * .11, y + high * .25, high * .5, high * .5, 5); c.fill();
      c.fillStyle = '#b4c2cc'; c.fillRect(w * .11 + high * .8, y + high * .4, w * .3, high * .2);
      c.fillStyle = '#37b27c'; c.beginPath(); c.arc(w * .85, y + high * .5, high * .16, 0, 7); c.fill();
    }
  }) });
  g.add(mesh(new CylinderGeometry(1.42, 1.5, .24, 64), clay(C.cream), 0, .12, 0));

  const laptop = new Group(), lid = new Group();
  laptop.add(mesh(new RoundedBoxGeometry(1.5, .09, 1, 3, .045), clay('#cfdbe4', { roughness: .4 }), 0, .05, 0), mesh(new PlaneGeometry(1.26, .46).rotateX(-Math.PI / 2), clay('#8ea2b5'), 0, .097, -.14));
  lid.add(mesh(new RoundedBoxGeometry(1.5, 1, .07, 3, .035), shell, 0, .5, 0), mesh(new PlaneGeometry(1.36, .86), ui(512, 324, 3), 0, .5, .037));
  lid.position.set(0, .07, -.48); lid.rotation.x = -.24;
  laptop.add(lid);
  laptop.position.set(-.34, .24, -.18); laptop.rotation.y = .3;

  const phone = new Group();
  phone.add(mesh(new RoundedBoxGeometry(.56, 1.06, .09, 4, .045), shell), mesh(new PlaneGeometry(.47, .93), ui(200, 396, 5), 0, 0, .047));
  phone.position.set(.78, .82, .56); phone.rotation.set(-.12, .12, 0);
  g.add(laptop, phone);
  return { g, phone };
}

function world() {
  const g = new Group(), globe = new Group(), line = clay('#dfe9f1');
  g.add(mesh(new CylinderGeometry(.92, .99, .24, 48), clay(C.cream), 0, .12, 0));
  globe.add(ball(clay('#5f86a6', { roughness: .6 }), 0, 0, 0, [.66, .66, .66]));
  for (let i = 0; i < 3; i++) globe.add(mesh(new TorusGeometry(.672, .016, 8, 64).rotateY(i * Math.PI / 3), line));
  for (const y of [-.36, 0, .36]) globe.add(mesh(new TorusGeometry(Math.sqrt(.672 ** 2 - y * y), .016, 8, 64).rotateX(Math.PI / 2), line, 0, y, 0));
  globe.position.y = 1.02; globe.rotation.z = .3;
  g.add(globe);
  return { g, globe };
}

// body turns a ball into a whale: +x is its nose, the tail becomes thin and goes up.
const body = (p, out = 1) => {
  const back = Math.max(0, -p.x), thin = 1 - .74 * back ** 1.7;
  return v(p.x * (p.x < 0 ? 1.75 : 1.28) * (p.x < 0 ? 1 : out), p.y * .82 * thin * out + .72 * back ** 2.4, p.z * .96 * thin * out);
};
function bent(geometry, out) {
  const at = geometry.attributes.position, p = v(0, 0, 0);
  for (let i = 0; i < at.count; i++) { const q = body(p.fromBufferAttribute(at, i), out); at.setXYZ(i, q.x, q.y, q.z); }
  geometry.computeVertexNormals();
  return geometry;
}

function whale() {
  const g = new Group(), blue = clay(C.whale), fin = clay(C.fin), ink = clay(C.navy, { roughness: .3 });
  g.add(mesh(bent(new SphereGeometry(1, 64, 48), 1), blue), mesh(bent(new SphereGeometry(1, 64, 20, 0, Math.PI * 2, Math.PI * .61, Math.PI * .39), 1.012), clay(C.cream)));
  for (const s of [-1, 1]) {
    const fluke = ball(blue, -1.84, .8, s * .3, [.25, .1, .46]);
    fluke.rotation.set(s * -.3, s * .55, -.5);
    const flipper = ball(fin, .2, -.3, s * .94, [.3, .08, .46]);
    flipper.rotation.set(s * .55, s * -.35, 0);
    const eye = body(v(.74, .12, s * .66)), cheek = body(v(.62, -.14, s * .77));
    g.add(fluke, flipper, ball(ink, eye.x, eye.y, eye.z, [.095, .095, .095]), ball(clay(C.white), eye.x + .05, eye.y + .04, eye.z + s * .06, [.032, .032, .032]), ball(clay('#e98a6b'), cheek.x, cheek.y, cheek.z, [.1, .06, .05]));
  }
  const smile = [];
  for (let a = -1.05; a <= 1.051; a += .15) smile.push(body(v(Math.cos(a) * .95, -.24 + .1 * a * a, Math.sin(a) * .95).normalize(), 1.008));
  g.add(mesh(new TubeGeometry(new CatmullRomCurve3(smile), 48, .02, 8), ink));

  const spout = new Group(), water = clay('#a9d8ec', { roughness: .3 });
  for (const [x, z] of [[.26, 0], [-.13, .23], [-.13, -.23]]) spout.add(mesh(new TubeGeometry(new CatmullRomCurve3([v(0, 0, 0), v(x * .15, .3, z * .15), v(x * .7, .48, z * .7), v(x * 1.35, .36, z * 1.35)]), 20, .04, 8), water));
  spout.position.set(.66, .58, 0);
  g.add(spout);
  return { g, spout };
}

function gopher() {
  const g = new Group(), fur = clay(C.apricot), paw = clay(C.brown), white = clay(C.white, { roughness: .4 }), ink = clay(C.navy, { roughness: .3 });
  const shirt = clay(C.white, { map: picture(8, 128, (c) => { c.fillStyle = '#fff'; c.fillRect(0, 0, 8, 128); c.fillStyle = C.coral; for (let y = 10; y < 128; y += 42) c.fillRect(0, y, 8, 21); }) });
  g.add(mesh(new CapsuleGeometry(.43, .5, 12, 40), fur, 0, .66, 0), mesh(new CylinderGeometry(.44, .455, .42, 48, 1, true), shirt, 0, .36, 0));
  for (const s of [-1, 1]) {
    g.add(ball(paw, s * .33, 1.17, -.02, [.13, .13, .1]), ball(C.dark, s * .335, 1.18, .055, [.065, .065, .05]));
    g.add(ball(white, s * .185, .95, .31, [.175, .175, .13]), ball(ink, s * .165, .945, .425, [.07, .075, .035]), ball(white, s * .165 + .025, .975, .455, [.022, .022, .014]));
    g.add(ball(paw, s * .2, .08, .36, [.14, .09, .2]));
  }
  g.add(ball('#f8d9b4', 0, .755, .4, [.16, .1, .1]), ball(C.dark, 0, .82, .475, [.07, .05, .045]), mesh(new RoundedBoxGeometry(.11, .12, .04, 3, .015), white, 0, .655, .455));
  const arm = (s) => { const a = new Group(); a.add(mesh(new CapsuleGeometry(.075, .3, 6, 16), paw, 0, .19, 0)); a.position.set(s * .42, .52, .04); return a; };
  const waving = arm(1), resting = arm(-1);
  resting.rotation.set(.5, 0, 2.5);
  g.add(waving, resting);
  return { g, waving };
}

export function mount(host) {
  const renderer = new WebGLRenderer({ alpha: true, antialias: true, powerPreference: 'low-power' });
  renderer.shadowMap.enabled = true; renderer.shadowMap.type = PCFShadowMap;
  const scene = new Scene(), camera = new PerspectiveCamera(26, 1, 1, 80);
  const sun = new DirectionalLight('#fff4e2', 2.6), sky = new HemisphereLight('#ffffff', '#7d9dbb', 2);
  sun.position.set(-4, 11, 7); sun.castShadow = true; sun.shadow.mapSize.set(1024, 1024); sun.shadow.radius = 6; sun.shadow.normalBias = .03;
  Object.assign(sun.shadow.camera, { left: -8, right: 8, top: 7, bottom: -6, near: 1, far: 30 });
  const ground = new Mesh(new PlaneGeometry(40, 40).rotateX(-Math.PI / 2), new ShadowMaterial({ opacity: .2 }));
  ground.receiveShadow = true;
  scene.add(sun, sky, ground);

  const home = v(3.05, 0, 0), size = 2.6;
  const yours = devices(), others = world(), pool = new Group(), animal = whale(), rider = gopher();
  yours.g.position.set(-4.35, 0, -2.3); others.g.position.set(-4.2, 0, 3);
  pool.position.copy(home);
  const surface = clay('#5fa3bd', { roughness: .35 });
  pool.add(mesh(new CylinderGeometry(size + .12, size + .22, .24, 96), clay(C.cream), 0, .12, 0), mesh(new CircleGeometry(size - .08, 96).rotateX(-Math.PI / 2), surface, 0, .245, 0));
  const foam = [0, 1].map(() => { const m = mesh(new TorusGeometry(1, .012, 6, 96).rotateX(Math.PI / 2), new MeshBasicMaterial({ color: '#d8eef7', transparent: true }), 0, .25, 0); m.castShadow = false; pool.add(m); return m; });
  const turn = Math.PI + .5;
  animal.g.position.set(-.24, .98, .17); animal.g.rotation.y = turn; animal.g.scale.setScalar(.92);
  rider.g.position.set(-.18, .66, 0); rider.g.rotation.y = -.3 - turn; rider.g.scale.setScalar(.98);
  animal.g.add(rider.g);
  pool.add(animal.g);
  const shine = glass(.07, .62, 2.6), dome = new Mesh(new SphereGeometry(size, 96, 48, 0, Math.PI * 2, 0, Math.PI / 2), shine);
  dome.position.set(home.x, .24, home.z); dome.renderOrder = 3;
  scene.add(yours.g, others.g, pool, dome);

  // The tunnel, with a lifebuoy where it goes through the dome.
  const way = new CatmullRomCurve3([v(-3.2, .92, -2.2), v(-1.95, 1.2, -2.6), v(-.45, 1.24, -2.15), v(.75, 1.02, -1.2), v(1.5, .9, -.55)]);
  const pipe = glass(.16, .75, 1.8, DoubleSide), tube = new Mesh(new TubeGeometry(way, 90, .43, 40), pipe);
  tube.renderOrder = 2;
  const cast = new Mesh(new TubeGeometry(way, 60, .43, 16), new MeshBasicMaterial({ colorWrite: false, depthWrite: false })); // only its shadow
  cast.castShadow = true;
  const ringAt = (t, geometry, material) => { const m = mesh(geometry, material); m.position.copy(way.getPointAt(t)); m.lookAt(way.getPointAt(t).add(way.getTangentAt(t))); scene.add(m); return m; };
  for (let t = .1; t < .8; t += .115) ringAt(t, new TorusGeometry(.435, .022, 10, 56), clay('#e8f4f9', { roughness: .4 }));
  ringAt(0, new TorusGeometry(.46, .08, 14, 56), clay(C.whale));
  for (let i = 0; i < 8; i++) { const part = ringAt(.87, new TorusGeometry(.53, .135, 16, 12, Math.PI / 4), clay(i % 2 ? C.white : C.coral)); part.rotateZ(i * Math.PI / 4); }
  scene.add(tube, cast);

  const ribs = picture(128, 32, (c) => { c.fillStyle = '#fff'; c.fillRect(0, 0, 128, 32); c.fillStyle = 'rgba(0,0,0,.2)'; for (let x = 6; x < 128; x += 16) c.fillRect(x, 3, 6, 26); });
  const cargo = [C.coral, C.apricot, C.teal, C.cream, C.whale].map((color) => { const m = mesh(new BoxGeometry(.32, .32, .52), [0, 1, 2, 3, 4, 5].map((i) => clay(color, i < 4 ? { map: ribs } : {}))); m.castShadow = false; scene.add(m); return m; });

  // Everybody else: up to the dome, and back.
  const from = v(-3.4, 1.15, 2.85), out = v(-.78, .42, .64).normalize(), hit = out.clone().multiplyScalar(size), wall = dome.position.clone().add(hit).addScaledVector(out, .3);
  shine.uniforms.hit.value.copy(hit);
  const flight = (t) => from.clone().lerp(wall, t).add(v(0, Math.sin(t * Math.PI) * .5, 0));
  const dots = new InstancedMesh(new SphereGeometry(.035, 10, 8), new MeshBasicMaterial({ color: '#ffffff', transparent: true, opacity: .5 }), 13);
  for (let i = 0; i < 13; i++) dots.setMatrixAt(i, new Matrix4().setPosition(flight(.05 + i * .07)));
  const strangers = [0, 1, 2].map(() => { const m = mesh(new RoundedBoxGeometry(.26, .26, .26, 3, .05), clay(C.grey)); scene.add(m); return m; });
  const stop = new Group(), bar = () => mesh(new RoundedBoxGeometry(.36, .085, .06, 3, .03), clay(C.white, { roughness: .4 }), 0, 0, .06);
  const a = bar(), b = bar(); a.rotation.z = Math.PI / 4; b.rotation.z = -Math.PI / 4;
  stop.add(mesh(new CylinderGeometry(.33, .33, .1, 48).rotateX(Math.PI / 2), clay(C.coral)), a, b);
  stop.position.copy(dome.position).addScaledVector(hit, 1.035);
  scene.add(dots, stop);

  const stage = document.createElement('div'), labels = [];
  stage.className = 'stage';
  stage.append(renderer.domElement);
  for (const [text, at] of [['Your devices', v(-4.35, 0, -.72)], ['Everybody else', v(-4.2, 0, 4.08)], ['Your panel', v(home.x, 0, 2.85)]]) {
    const b = document.createElement('b');
    b.textContent = text; stage.append(b); labels.push([b, at]);
  }

  const T = 5.4, touch = .52;
  function pose(time) {
    yours.phone.position.y = .84 + Math.sin(time * 1.3) * .035;
    others.globe.rotation.y = time * .35;
    animal.g.position.y = .98 + Math.sin(time * 1.1) * .05; animal.g.rotation.z = Math.sin(time * 1.1 + .8) * .03;
    animal.spout.scale.set(1, .85 + Math.sin(time * 2.2) * .2, 1);
    const wave = mod(time / 5) < .45 ? Math.sin(time * 9) * .32 : 0;
    rider.waving.rotation.z = -.55 + wave;
    foam.forEach((m, i) => { const p = mod(time / 5 + i / 2); m.scale.setScalar(1.15 + p * 1.3); m.material.opacity = (1 - p) * .8; });
    cargo.forEach((m, i) => {
      const p = mod(time / 9 + i / cargo.length), t = clamp(p * 1.06 - .03);
      m.position.copy(way.getPointAt(t)); m.lookAt(way.getPointAt(t).add(way.getTangentAt(t)));
      m.scale.setScalar(Math.max(.001, ease(clamp(p / .07)) * ease(clamp((1 - p) / .07))));
    });
    strangers.forEach((m, i) => {
      const p = mod(time / T + i / strangers.length);
      if (p < touch) {
        const t = p / touch;
        m.position.copy(flight(t)); m.rotation.set(t * 5, t * 4, 0);
        m.scale.setScalar(Math.max(.001, ease(clamp(t / .12))));
      } else {
        const s = (p - touch) * T;
        m.position.copy(wall).add(v(-1.15 * s, 1.5 * s - 2.6 * s * s, 1.15 * s));
        m.position.y = Math.max(.15, m.position.y); m.rotation.set(5 - s * 4, 4 - s * 3, s * 2);
        m.scale.setScalar(Math.max(.001, 1 - ease(clamp((s - .55) / .6))));
      }
    });
    const age = mod((time / T - touch) * strangers.length) * T / strangers.length;
    shine.uniforms.age.value = age;
    stop.scale.setScalar(1 + .28 * Math.exp(-age * 5) * Math.cos(age * 12));
  }

  let aim = 0, lean = 0, width = 0, shown = false, last = 0, time = 4.1, frame = 0;
  const still = matchMedia('(prefers-reduced-motion: reduce)'), look = v(-.12, .5, .45), at = v(0, 0, 0);
  function draw() {
    pose(time);
    const wide = camera.aspect, far = Math.max(6.2 / (Math.tan(camera.fov * Math.PI / 360) * wide), 3.6 / Math.tan(camera.fov * Math.PI / 360));
    camera.position.set(Math.sin(aim) * .8, (width < 480 ? .82 : .62) + lean, Math.cos(aim) * .8).normalize().multiplyScalar(far).add(look);
    camera.lookAt(look);
    camera.updateMatrixWorld();
    stop.quaternion.copy(camera.quaternion);
    renderer.render(scene, camera);
    for (const [b, p] of labels) { at.copy(p).project(camera); b.style.transform = `translate(${(at.x + 1) / 2 * width}px, ${(1 - at.y) / 2 * width / wide}px) translate(-50%, 0)`; }
  }
  let toAim = 0, toLean = 0;
  function run(now) {
    frame = shown && !document.hidden && !still.matches ? requestAnimationFrame(run) : 0;
    if (now - last < 15) return; // 60 pictures a second are enough, also on faster screens
    time += Math.min(.05, (now - last) / 1000); last = now;
    aim += (toAim - aim) * .06; lean += (toLean - lean) * .06;
    draw();
  }
  const go = () => { if (!frame && shown) { last = performance.now(); if (still.matches) draw(); else frame = requestAnimationFrame(run); } };
  function dress() {
    const night = getComputedStyle(host).colorScheme.includes('dark') && !getComputedStyle(host).colorScheme.includes('light') || matchMedia('(prefers-color-scheme: dark)').matches && document.documentElement.dataset.theme !== 'light';
    for (const m of [shine, pipe]) m.uniforms.tint.value.set(night ? '#c4e6f5' : '#3f86a5');
    dots.material.color.set(night ? '#c4d7e6' : '#8a7250'); ground.material.opacity = night ? .3 : .17;
  }
  function fit() {
    const box = host.getBoundingClientRect();
    if (!box.width) return;
    width = box.width;
    renderer.setPixelRatio(Math.min(devicePixelRatio, 2));
    renderer.setSize(box.width, box.height, false);
    camera.aspect = box.width / box.height; camera.updateProjectionMatrix();
    draw();
  }
  dress();
  host.append(stage); host.classList.add('live');
  fit();
  new ResizeObserver(fit).observe(host);
  new IntersectionObserver(([e]) => { shown = e.isIntersecting; go(); }).observe(host);
  document.addEventListener('visibilitychange', go);
  still.addEventListener('change', go);
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => { dress(); draw(); });
  addEventListener('pointermove', (e) => { if (shown && e.pointerType === 'mouse') { toAim = (e.clientX / innerWidth - .5) * -.3; toLean = (e.clientY / innerHeight - .5) * .16; } }, { passive: true });
  renderer.domElement.addEventListener('webglcontextlost', () => { shown = false; stage.remove(); host.classList.remove('live'); }); // the flat drawing comes back
  host.tunnelAt = (t) => { time = t; draw(); };
}
