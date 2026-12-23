// The view into a running server: the picture, the names on it, the controls
// around it and the way in and out.

import { $, h, icon, levelIcon, mergeChildren } from "../dom.js";
import { clock, num, places, plural } from "../format.js";
import { health } from "../state.js";
import { areaOf, daylight, farthest, groundOffset, liftOver, NEAREST, pictureOf, project } from "./camera.js";
import { decode, keyOf, Land, People, tone, UNLOADED, VOID } from "./data.js";
import { faceOf, Figures } from "./look.js";
import { Scene } from "./scene.js";
import { WorldStream } from "./stream.js";

const WORK_MS = 5;
const START_RADIUS = 8;
// Coordinates on the graphics chip are measured from a multiple of this.
const BASE = 1024;
const ALONE = 50;
const EMPTY_AFTER_MS = 2500;
const PAN = { ArrowUp: [0, -1], ArrowDown: [0, 1], ArrowLeft: [-1, 0], ArrowRight: [1, 0], w: [0, -1], s: [0, 1], a: [-1, 0], d: [1, 0] };

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const still = matchMedia("(prefers-reduced-motion: reduce)");
const coarse = matchMedia("(pointer: coarse)");

export const worldName = (key) => key.replace(/^minecraft:/, "");

/* The last picture of each server, for its page */

const pictures = new Map();
const serverKey = (ns, name) => `${ns}/${name}`;

export function pictureFrom(ns, name) {
  const last = pictures.get(serverKey(ns, name));
  if (!last) return null;
  const { width, height } = last.map;
  const copy = h("canvas", { width, height, "aria-hidden": "true" });
  copy.getContext("2d").drawImage(last.map, 0, 0);
  return { map: copy, at: last.at, taken: clock(last.at) };
}

const WIDE = 210;
const TALL = 74;
function takePicture(key, land, x, z) {
  if (!land.chunks.size) return;
  const map = h("canvas", { width: WIDE, height: TALL });
  const pen = map.getContext("2d");
  const image = pen.createImageData(WIDE, TALL);
  for (let i = 0; i < WIDE * TALL; i += 1) {
    const [bx, bz] = [x - WIDE / 2 + (i % WIDE), z - TALL / 2 + Math.floor(i / WIDE)];
    const y = land.read("crown", bx, bz);
    if (y === VOID || y === UNLOADED) continue;
    const north = land.read("crown", bx, bz - 1);
    const shade = north === VOID || north === UNLOADED || north === y ? 0.86 : north < y ? 1 : 0.7;
    const c = tone(land.read(land.read("under", bx, bz) === VOID ? "top" : "leaf", bx, bz));
    image.data.set([(c >> 16) * shade, ((c >> 8) & 255) * shade, (c & 255) * shade, 255], i * 4);
  }
  pen.putImageData(image, 0, 0);
  pictures.set(key, { map, at: Date.now() });
}

/* The view */

// about: server(name), details(server), backName(), leave(), lost(name), and
// chase(player), which says whether it leads to the server the player is on.
export function makeWorldView(about) {
  const root = $("world");
  const canvas = root.querySelector(".world-land");
  const over = root.querySelector(".world-names");
  const hud = root.querySelector(".world-hud");
  const pen = over.getContext("2d");
  const figures = new Figures();
  let scene = null;
  let now = null;
  let visiting = "";
  let moving = null;
  let frame = 0;
  let last = 0;
  let sharp = 1;
  let slow = 16;
  const cam = { x: 0, y: 64, z: 0, d: 200, yaw: 0, tilt: 0, lift: 0 };
  const goal = { ...cam };

  const aspect = () => Math.max(0.2, root.clientWidth / Math.max(1, root.clientHeight));
  const stateOf = (name) => now.info?.worlds.find((w) => w.name === name);
  const present = () => [...now.people.all.values()].filter((e) => !e.gone);
  const visible = () => [...now.people.all.values()].filter((e) => e.world === now.world);

  /* What arrives */

  const dirty = new Map();
  function touch(x, z, what) {
    if (!now.land.get(x, z)) return;
    const key = keyOf(x, z);
    const work = dirty.get(key) ?? { x, z, mesh: false, light: false };
    work[what] = true;
    dirty.set(key, work);
  }
  function touchAround(x, z) {
    for (let dz = -1; dz < 2; dz += 1) {
      for (let dx = -1; dx < 2; dx += 1) {
        touch(x + dx, z + dz, "light");
        if (!dx || !dz) touch(x + dx, z + dz, "mesh");
      }
    }
  }

  function empty() {
    now.land = new Land();
    dirty.clear();
    scene?.clear();
  }

  const on = {
    view() {
      empty();
      now.trouble = null;
      now.elsewhere = false;
      now.since = performance.now();
      draw();
    },
    info(info) {
      const first = !now.info;
      now.info = info;
      if (first) now.world = info.world;
      if (!stateOf(now.world) && info.worlds.length) enter(info.worlds[0].name);
      if (first && now.world) overlook();
      draw();
    },
    chunks({ world, reset, gone, chunks }) {
      // What was on its way when another world was chosen.
      if (world && world !== now.world) return;
      if (reset) empty();
      for (const [x, z] of gone) {
        now.land.delete(x, z);
        dirty.delete(keyOf(x, z));
        scene?.drop(x, z);
        touchAround(x, z);
      }
      for (const m of chunks) {
        const chunk = decode(m);
        now.land.put(chunk);
        touchAround(chunk.x, chunk.z);
      }
      now.sorted = null;
    },
    players(list) {
      const first = !now.people.last;
      now.people.report(list, performance.now());
      if (now.chasing) {
        const e = now.people.all.get(now.chasing);
        if (e) follow(e.uuid);
      } else if (first && !now.follow && !now.touched) overlook();
      drawIfPeopleChanged();
    },
    state({ elsewhere }) {
      now.elsewhere = elsewhere;
      now.claim = false;
      draw();
    },
    broken(text) {
      now.trouble = { text };
      draw();
    },
  };

  // Building a chunk takes about a millisecond, so only a few per picture.
  function work() {
    if (!dirty.size) return;
    const until = performance.now() + WORK_MS;
    const far = (w) => (w.x * 16 + 8 - goal.x) ** 2 + (w.z * 16 + 8 - goal.z) ** 2;
    now.sorted ??= [...dirty.values()].sort((a, b) => far(b) - far(a));
    while (now.sorted.length && performance.now() < until) {
      const w = now.sorted.pop();
      const key = keyOf(w.x, w.z);
      const chunk = dirty.get(key) === w && now.land.get(w.x, w.z);
      if (!chunk) continue;
      dirty.delete(key);
      if (w.light) scene.light(now.land, chunk);
      if (w.mesh) scene.put(now.land, chunk, stateOf(now.world)?.minY ?? -64);
    }
    if (!now.sorted.length) now.sorted = null;
  }

  /* Where to look */

  // Only a person takes the server from another viewer. A view that follows a
  // player by itself would take it back with every step.
  function acted() {
    now.touched = true;
    now.claim = true;
  }
  const mayAsk = () => !now.elsewhere || now.claim;

  function enter(world, at = null) {
    const state = stateOf(world);
    now.world = world;
    now.stream.renew();
    now.since = performance.now();
    empty();
    const [x, y, z] = at ?? state?.spawn ?? [0, 64, 0];
    Object.assign(goal, { x, y, z });
    Object.assign(cam, { x, y, z });
    draw();
  }

  function home() {
    follow(null);
    overlook();
  }

  // The spawn if anyone is there, otherwise wherever most people are.
  function overlook() {
    const here = present().filter((e) => e.world === now.world);
    const near = (x, z) => here.filter((e) => Math.hypot(e.x - x, e.z - z) < ALONE).length;
    let [x, y, z] = stateOf(now.world)?.spawn ?? [goal.x, goal.y, goal.z];
    if (here.length && !near(x, z)) ({ x, y, z } = here.reduce((a, b) => (near(b.x, b.z) > near(a.x, a.z) ? b : a)));
    const far = Math.hypot(x - cam.x, z - cam.z) > 600;
    Object.assign(goal, { x, y, z, d: farthest(aspect()) * 0.55, yaw: -0.42, tilt: 0 });
    if (far) Object.assign(cam, { x, y, z });
  }

  function follow(uuid) {
    if (!now) return;
    now.chasing = "";
    if (now.follow === uuid) return;
    now.follow = uuid;
    if (uuid) goal.d = Math.min(goal.d, 26);
    draw();
  }

  function move(right, down) {
    const [x, z] = groundOffset(goal, aspect(), -right / root.clientHeight, -down / root.clientHeight);
    goal.x += x;
    goal.z += z;
    follow(null);
  }

  // right and down are where the pointer is, measured from the middle.
  function zoom(k, right = 0, down = 0) {
    const out = farthest(aspect());
    const d = clamp(goal.d * k, NEAREST, out * 1.4);
    if (d > out * 1.15 && k > 1) {
      about.leave();
      return;
    }
    if (!now.follow) {
      const [x, z] = groundOffset(goal, aspect(), right / root.clientHeight, down / root.clientHeight);
      goal.x += x * (1 - d / goal.d);
      goal.z += z * (1 - d / goal.d);
    }
    goal.d = d;
  }

  const down = new Set();
  function held(dt) {
    for (const k of down) {
      if (PAN[k]) move(-PAN[k][0] * dt * 620, -PAN[k][1] * dt * 620);
      else goal.yaw += (k === "q" ? -1 : 1) * dt * 1.8;
    }
  }

  function steer(dt, time) {
    held(dt);
    const hero = now.follow && now.people.all.get(now.follow);
    if (hero && !hero.gone && (hero.world === now.world || mayAsk())) {
      if (hero.world !== now.world) enter(hero.world, [hero.x, hero.y, hero.z]);
      Object.assign(goal, { x: hero.x, y: hero.y + 1.4, z: hero.z });
    } else if (!hero) {
      const ground = now.land.read("stands", goal.x, goal.z);
      if (ground !== UNLOADED && ground !== VOID) goal.y = ground + 1;
    }
    const pull = (speed) => (still.matches ? 1 : 1 - Math.exp(-dt * speed));
    cam.lift += (liftOver(now.land, goal, aspect()) - cam.lift) * pull(5);
    const p = pull(!now.touched && time - now.opened < 2400 ? 2.3 : 9);
    for (const k of ["x", "y", "z", "yaw", "tilt"]) cam[k] += (goal[k] - cam[k]) * p;
    cam.d *= (goal.d / cam.d) ** p;
  }

  /* Drawing */

  const css = (name) => getComputedStyle(root).getPropertyValue(name).trim();
  let theme = "";
  let paint = {};
  function mix() {
    if (theme === document.documentElement.dataset.theme) return;
    theme = document.documentElement.dataset.theme;
    const dark = theme === "mocha";
    const back = css("--crust").match(/[\da-f]{2}/gi).map((v) => parseInt(v, 16) / 255);
    paint = { back, pill: dark ? "rgb(17 17 27 / 0.78)" : "rgb(239 241 245 / 0.86)", text: css("--text"), loud: css("--text"), onLoud: css("--on-solid"), beam: dark ? "rgb(205 214 244 / 0.9)" : "rgb(76 79 105 / 0.8)" };
  }

  function size() {
    const ratio = Math.min(2, devicePixelRatio || 1);
    const [wide, tall] = [root.clientWidth, root.clientHeight];
    const fit = (c, k) => {
      const want = [Math.max(1, Math.round(wide * k)), Math.max(1, Math.round(tall * k))];
      if (c.width !== want[0] || c.height !== want[1]) [c.width, c.height] = want;
    };
    fit(canvas, ratio * sharp);
    fit(over, ratio);
  }

  const figureSize = () => clamp(cam.d / 60, 1.1, 2.6);

  function names(picture, base, time) {
    const [wide, tall] = [root.clientWidth, root.clientHeight];
    const spot = (e, up) => {
      const p = project(picture.view, e.x - base.x, e.y + up, e.z - base.z);
      return p && [p[0] * wide, p[1] * tall, p[2]];
    };
    pen.setTransform(over.width / wide, 0, 0, over.height / tall, 0, 0);
    pen.clearRect(0, 0, wide, tall);
    pen.imageSmoothingEnabled = false;
    pen.font = '500 12px "JetBrains Mono", monospace';
    pen.textBaseline = "middle";
    const list = [];
    for (const e of visible()) {
      const p = spot(e, 2.35 * figureSize());
      e.screen = p;
      if (p && p[0] > -40 && p[0] < wide + 40 && p[1] > -20 && p[1] < tall + 40) list.push(e);
      const age = time - (e.gone || e.born);
      if (age > 1300 || still.matches) continue;
      const [foot, sky] = [spot(e, 0), spot(e, 46)];
      if (!foot || !sky) continue;
      const g = pen.createLinearGradient(foot[0], foot[1], sky[0], sky[1]);
      g.addColorStop(0, paint.beam);
      g.addColorStop(1, "transparent");
      pen.globalAlpha = 1 - age / 1300;
      pen.strokeStyle = g;
      pen.lineWidth = clamp(900 / foot[2], 2, 12);
      pen.beginPath();
      pen.moveTo(foot[0], foot[1]);
      pen.lineTo(sky[0], sky[1]);
      pen.stroke();
      pen.globalAlpha = 1;
    }
    const loudest = (e) => Number(e.uuid === now.follow || e.uuid === now.hover);
    list.sort((a, b) => loudest(b) - loudest(a) || a.screen[2] - b.screen[2]);
    const taken = [];
    const pill = (e, loud) => {
      const width = pen.measureText(e.name).width + 27;
      const [x, y] = [e.screen[0] - width / 2, e.screen[1] - 22];
      if (!loud && taken.some((t) => x < t.x + t.width && x + width > t.x && y < t.y + 19 && y + 19 > t.y)) return false;
      taken.push({ x, y, width });
      pen.fillStyle = loud ? paint.loud : paint.pill;
      pen.beginPath();
      pen.roundRect(x, y, width, 19, 5);
      pen.fill();
      pen.drawImage(faceOf(e.uuid), Math.round(x) + 4, Math.round(y) + 3, 13, 13);
      pen.fillStyle = loud ? paint.onLoud : paint.text;
      pen.fillText(e.name, x + 21, y + 10);
      return true;
    };
    for (const e of list) {
      const loud = Boolean(loudest(e));
      if ((cam.d < 120 || loud) && pill(e, loud)) continue;
      if (cam.d < 45) continue;
      const s = cam.d > 200 ? 9 : 12;
      pen.fillStyle = paint.pill;
      pen.fillRect(Math.round(e.screen[0] - s / 2) - 1.5, Math.round(e.screen[1] - s) - 1.5, s + 3, s + 3);
      pen.drawImage(faceOf(e.uuid), Math.round(e.screen[0] - s / 2), Math.round(e.screen[1] - s), s, s);
    }
  }

  function tick() {
    frame = 0;
    if (!now || !scene) return;
    frame = requestAnimationFrame(tick);
    const time = performance.now();
    const gone = time - last;
    last = time;
    const dt = clamp(gone / 1000, 0, 0.1);
    // A weak graphics chip gets fewer pixels rather than fewer pictures.
    slow = gone < 500 ? slow * 0.95 + gone * 0.05 : slow;
    if (slow > 34 && sharp > 0.5 && !dirty.size) {
      sharp = Math.max(0.5, sharp * 0.8);
      slow = 16;
    }
    size();
    mix();
    now.people.step(time);
    steer(dt, time);
    if (now.info && mayAsk()) now.stream.look({ world: now.world, ...areaOf(goal, aspect()) });
    work();

    const base = { x: Math.floor(cam.x / BASE) * BASE, z: Math.floor(cam.z / BASE) * BASE };
    const picture = pictureOf(cam, aspect(), base);
    const day = daylight(stateOf(now.world));
    now.day = now.day === undefined || still.matches ? day : now.day + (day - now.day) * (1 - Math.exp(-dt * 2));
    const people = visible();
    figures.start(people.length);
    for (const e of people) figures.add(e, figureSize() * clamp((time - e.born) / 500, 0, 1) * (e.gone ? clamp(1 - (time - e.gone) / 500, 0, 1) : 1), base);
    scene.draw({ picture, base, cam, day: now.day, time, dt, back: paint.back, figures, still: still.matches });
    names(picture, base, time);
    if (now.bare !== bare(time)) draw();
  }

  // Nothing of the world is loaded where the view is.
  const bare = (time) => Boolean(now.info) && !now.trouble && !now.land.chunks.size && time - now.since > EMPTY_AFTER_MS;

  /* The controls around it */

  const say = (text) => text.charAt(0).toUpperCase() + text.slice(1) + (/[.!?]$/.test(text) ? "" : ".");
  const act = (name, attrs, ...label) => h("button", { type: "button", "data-do": name, ...attrs }, label);

  function note() {
    if (now.trouble) return now.trouble.text ? [say(now.trouble.text), act("again", {}, "Try again")] : ["The connection to this world is lost. Trying again."];
    if (now.elsewhere) return ["Someone else looks at another part of this server, and it shows only one at a time. This picture stands still.", act("mine", {}, "Show this part")];
    if (now.info?.paused) return ["The server is busy, so the world is not being read. The picture may be out of date."];
    if (now.bare) return ["Nothing is loaded here. Only the parts of a world that are in use can be shown."];
    return null;
  }

  function card(s) {
    const back = h("button", { type: "button", class: "world-back", "data-do": "leave", "data-key": "back" }, icon("back"), about.backName());
    const details = h("a", { class: "button", href: about.details(s), "data-key": "details" }, "Server page");
    const title = h("h1", { class: "mono" }, s.name);
    if (!scene) return h("section", { class: "world-card", "data-key": "card" }, back, title, h("p", { class: "world-note" }, "This browser cannot draw in 3D, because WebGL 2 is missing or switched off."), details);
    const state = health(s);
    const worlds = now.info?.worlds ?? [];
    const text = note();
    return h(
      "section",
      { class: "world-card", "data-key": "card" },
      back,
      title,
      h("p", { class: `status ${state.level}` }, state.word ? [levelIcon(state.level), state.word] : s.tps ? `${s.tps.toFixed(1)} TPS on ${s.node}` : s.node),
      worlds.length > 1
        ? h("select", { "data-key": "worlds", "aria-label": "World" }, worlds.map((w) => h("option", { value: w.name, "data-key": w.name }, w.players ? `${worldName(w.name)}, ${plural(w.players, "player")}` : worldName(w.name))))
        : null,
      h("div", { class: "world-note", role: "status", "data-key": "note" }, text),
      details
    );
  }

  function people(s) {
    const list = present().sort((a, b) => a.name.localeCompare(b.name));
    return h(
      "section",
      { class: "world-people", "data-key": "people", "aria-label": "Players here" },
      h("h2", null, plural(list.length, "player"), h("span", { class: "dim" }, ` of ${num(places(s))}`)),
      list.length
        ? h("ul", null, list.map((e) => h("li", { "data-key": e.uuid }, h("button", { type: "button", "data-do": "follow", "data-uuid": e.uuid, "aria-pressed": String(e.uuid === now.follow) }, h("canvas", { width: 8, height: 8, "data-keep": "face", "aria-hidden": "true" }), h("span", { class: "world-who" }, e.name), e.world === now.world ? null : h("span", { class: "dim" }, worldName(e.world))))))
        : h("p", { class: "empty" }, "Nobody is here right now.")
    );
  }

  // Below the bar and the banner, which may come and go.
  function fit() {
    if (!visiting) return;
    const above = [document.querySelector(".bar"), $("banner")].map((n) => n.getBoundingClientRect().bottom);
    root.style.setProperty("top", `${Math.max(0, ...above)}px`);
  }

  function draw() {
    const s = now && about.server(visiting);
    if (!s) return;
    now.bare = scene ? bare(performance.now()) : false;
    fit();
    const hero = now.follow && now.people.all.get(now.follow);
    const next = h("div", null, card(s));
    if (scene) {
      next.append(
        people(s),
        h(
          "div",
          { class: "world-tools", "data-key": "tools" },
          act("closer", { "aria-label": "Closer" }, "+"),
          act("farther", { "aria-label": "Farther away" }, "−"),
          act("turn", { "data-tip-text": "Or drag with the right mouse button" }, "Turn"),
          act("home", {}, "Whole view")
        ),
        h("p", { class: "world-hint", "data-key": "hint" }, hero ? [h("b", null, hero.name), act("follow", { "data-uuid": "" }, "Stop following")] : coarse.matches ? "Pinch to zoom, drag to move, tap a player to follow" : "Scroll to zoom, drag to move, click a player to follow")
      );
    }
    mergeChildren(hud, next);
    const select = hud.querySelector("select");
    if (select && document.activeElement !== select) select.value = now.world;
    for (const b of hud.querySelectorAll("[data-uuid] canvas")) {
      const { uuid } = b.parentElement.dataset;
      if (b.dataset.of === uuid) continue;
      b.getContext("2d").drawImage(faceOf(uuid), 0, 0);
      b.dataset.of = uuid;
    }
  }

  let listed = "";
  function drawIfPeopleChanged() {
    const next = present().map((e) => `${e.uuid} ${e.world}`).sort().join();
    if (next === listed) return;
    listed = next;
    draw();
  }

  const DO = {
    leave: () => about.leave(),
    again: () => {
      now.trouble = null;
      now.stream.open(now.stream.wanted);
      draw();
    },
    mine: () => now.stream.look({ world: now.world, ...areaOf(goal, aspect()) }, true),
    follow: ({ uuid }) => follow(uuid || null),
    closer: () => zoom(0.7),
    farther: () => zoom(1.43),
    turn: () => {
      goal.yaw += Math.PI / 4;
    },
    home,
  };
  hud.addEventListener("click", (e) => {
    const b = e.target.closest("[data-do]");
    if (!b || !now) return;
    acted();
    DO[b.dataset.do](b.dataset);
  });
  hud.addEventListener("change", (e) => {
    if (!now || !e.target.matches("select")) return;
    acted();
    enter(e.target.value);
    home();
  });

  /* Pointer and keys */

  const fingers = new Map();
  let pinch = null;
  let travelled = 0;
  const spotOf = (e) => {
    const r = root.getBoundingClientRect();
    return [e.clientX - r.left, e.clientY - r.top];
  };
  const fromMiddle = (x, y) => [x - root.clientWidth / 2, y - root.clientHeight / 2];

  function pickAt(x, y) {
    let best = "";
    let near = 24;
    for (const e of visible()) {
      if (!e.screen || e.gone) continue;
      const q = Math.hypot(e.screen[0] - x, e.screen[1] + 4 - y);
      if (q < near) {
        near = q;
        best = e.uuid;
      }
    }
    return best;
  }

  over.addEventListener("pointerdown", (e) => {
    over.setPointerCapture(e.pointerId);
    if (!fingers.size) travelled = 0;
    fingers.set(e.pointerId, spotOf(e));
    pinch = null;
    if (now) acted();
  });
  over.addEventListener("pointermove", (e) => {
    if (!now || !scene) return;
    const p = spotOf(e);
    const was = fingers.get(e.pointerId);
    if (!was) {
      now.hover = pickAt(...p);
      over.classList.toggle("on-player", Boolean(now.hover));
      return;
    }
    fingers.set(e.pointerId, p);
    const [dx, dy] = [p[0] - was[0], p[1] - was[1]];
    travelled += Math.abs(dx) + Math.abs(dy);
    if (fingers.size === 2) {
      const [a, b] = [...fingers.values()];
      const next = { gap: Math.hypot(a[0] - b[0], a[1] - b[1]), angle: Math.atan2(b[1] - a[1], b[0] - a[0]) };
      if (pinch) {
        const turn = next.angle - pinch.angle;
        goal.yaw += Math.atan2(Math.sin(turn), Math.cos(turn));
        zoom(pinch.gap / Math.max(20, next.gap), ...fromMiddle((a[0] + b[0]) / 2, (a[1] + b[1]) / 2));
      }
      pinch = next;
    } else if (e.buttons & 2 || e.shiftKey) {
      goal.yaw -= dx * 0.006;
      goal.tilt = clamp(goal.tilt + dy * 0.004, -0.9, 0.9);
    } else if (travelled > 4) move(dx, dy);
  });
  const lift = (e) => {
    const only = fingers.size === 1;
    fingers.delete(e.pointerId);
    pinch = null;
    if (!now || !scene || e.type !== "pointerup" || !only || travelled > 4 || e.button !== 0) return;
    const hit = pickAt(...spotOf(e));
    if (hit) follow(hit);
  };
  over.addEventListener("pointerup", lift);
  over.addEventListener("pointercancel", lift);
  over.addEventListener("contextmenu", (e) => e.preventDefault());
  over.addEventListener(
    "wheel",
    (e) => {
      e.preventDefault();
      if (!now || !scene || moving) return;
      acted();
      zoom(Math.exp(clamp(e.deltaY * (e.deltaMode ? 30 : 1), -240, 240) * 0.0016), ...fromMiddle(...spotOf(e)));
    },
    { passive: false }
  );

  // Shift may go down or up while a letter is held.
  const letter = (e) => (e.key?.length === 1 ? e.key.toLowerCase() : e.key);

  // Whether the key was meant for the view.
  function key(e) {
    if (!visiting) return false;
    const k = letter(e);
    if (k === "Escape") {
      if (now?.follow) home();
      else about.leave();
      return true;
    }
    if (!now || !scene) return false;
    const pan = PAN[k] || k === "q" || k === "e";
    if (!pan && !["+", "=", "-", "Home"].includes(k)) return false;
    if (k.startsWith("Arrow") && e.target.closest?.(".world-people")) return false;
    acted();
    if (k === "+" || k === "=") zoom(0.7);
    else if (k === "-") zoom(1.43);
    else if (k === "Home") home();
    else {
      down.add(k);
      e.preventDefault();
    }
    return true;
  }
  addEventListener("keyup", (e) => down.delete(letter(e)));
  addEventListener("blur", () => down.clear());
  const around = new ResizeObserver(fit);
  around.observe(document.querySelector(".bar"));
  around.observe($("banner"));

  // The driver may take the graphics away, for example after a sleep.
  canvas.addEventListener("webglcontextlost", (e) => {
    e.preventDefault();
    scene = null;
  });
  canvas.addEventListener("webglcontextrestored", () => {
    scene = Scene.on(canvas);
    if (!now || !scene) return;
    for (const c of now.land.chunks.values()) touchAround(c.x, c.z);
    now.sorted = null;
    if (!frame) frame = requestAnimationFrame(tick);
  });

  /* In and out */

  const page = $("page");
  async function fly(rect, zooming, inward) {
    const base = root.getBoundingClientRect();
    const [x, y] = [base.left + base.width / 2, base.top + base.height / 2];
    const r = rect || { left: x - 60, top: y - 30, right: x + 60, bottom: y + 30, width: 120, height: 60 };
    const inset = [r.top - base.top, base.right - r.right, base.bottom - r.bottom, r.left - base.left].map((v) => `${Math.max(0, v)}px`).join(" ");
    const p = page.getBoundingClientRect();
    page.style.setProperty("transform-origin", `${r.left - p.left + r.width / 2}px ${r.top - p.top + r.height / 2}px`);
    const options = { duration: still.matches ? 1 : 850, easing: "cubic-bezier(0.62, 0, 0.2, 1)", fill: "both", direction: inward ? "normal" : "reverse" };
    const runs = [
      root.animate([{ clipPath: `inset(${inset} round 6px)`, opacity: 0 }, { opacity: 1, offset: 0.22 }, { clipPath: "inset(0px 0px 0px 0px round 0px)", opacity: 1 }], options),
      page.animate([{ transform: "scale(1)", opacity: 1 }, { opacity: 0.5, offset: 0.55 }, { transform: `scale(${zooming ? 7 : 1.12})`, opacity: 0 }], options),
    ];
    moving = runs;
    await Promise.allSettled(runs.map((a) => a.finished));
    if (moving !== runs) return false;
    moving = null;
    for (const a of runs) a.cancel();
    page.style.removeProperty("transform-origin");
    return true;
  }

  function halt() {
    const runs = moving;
    moving = null;
    for (const a of runs ?? []) a.cancel();
  }

  function stop() {
    if (!now) return;
    now.stream.close();
    takePicture(serverKey(now.stream.ns, visiting), now.land, Math.round(goal.x), Math.round(goal.z));
    now = null;
    dirty.clear();
    scene?.clear();
    down.clear();
    fingers.clear();
    listed = "";
  }

  // rect is where the server is on the page underneath. player is followed as
  // soon as it is seen.
  function open(ns, server, { rect = null, zooming = false, player = "" } = {}) {
    halt();
    const swap = Boolean(visiting);
    const hadFocus = page.contains(document.activeElement);
    stop();
    visiting = server.name;
    root.hidden = false;
    document.documentElement.classList.add("in-world");
    page.inert = true;
    scene ??= Scene.on(canvas);
    now = { stream: new WorldStream(ns, server.name, on), land: new Land(), people: new People(), info: null, world: "", follow: null, chasing: player, hover: "", trouble: null, elsewhere: false, claim: false, bare: false, since: performance.now(), opened: performance.now(), touched: false, sorted: null };
    Object.assign(goal, { x: 0, y: 64, z: 0, d: farthest(aspect()) * 0.55, yaw: -0.42, tilt: 0 });
    Object.assign(cam, goal, { d: swap ? goal.d * 1.2 : farthest(aspect()), yaw: 0, lift: 0 });
    draw();
    if (scene) {
      now.stream.open({ world: "", radius: START_RADIUS });
      last = performance.now();
      slow = 16;
      if (!frame) frame = requestAnimationFrame(tick);
    }
    if (swap) return;
    if (hadFocus) over.focus({ preventScroll: true });
    fly(rect, zooming, true).then((done) => done && page.style.setProperty("visibility", "hidden"));
  }

  // False when the view was opened again before it had closed.
  async function close(rect, zooming) {
    halt();
    page.style.removeProperty("visibility");
    if (!(await fly(rect, zooming, false))) return false;
    end();
    return true;
  }

  function end() {
    if (!visiting) return;
    halt();
    stop();
    visiting = "";
    root.hidden = true;
    hud.replaceChildren();
    page.inert = false;
    page.style.removeProperty("visibility");
    document.documentElement.classList.remove("in-world");
  }

  // Called with every new state of the network.
  function update(players) {
    if (!now) return;
    const s = about.server(visiting);
    if (!s) {
      about.lost(visiting);
      return;
    }
    if (now.follow && !present().some((e) => e.uuid === now.follow)) {
      const p = players.find((x) => x.uuid === now.follow);
      if (p?.server && p.server !== visiting && about.chase(p)) return;
      if (p?.server !== visiting) follow(null);
    }
    draw();
  }

  return {
    open,
    close,
    end,
    update,
    key,
    get name() {
      return visiting;
    },
  };
}
