import assert from "node:assert/strict";
import { test } from "node:test";

import { areaOf, daylight, farthest, groundOffset, liftOver, NEAREST, pictureOf, pitchOf, project, worthAsking } from "../assets/world/camera.js";
import { decode, DIRT, GLOW, GRASS, Land, NONE, People, PLAIN, UNLOADED, VOID, WATER } from "../assets/world/data.js";
import { bakeLight, EDGE, meshChunk, QUAD_BYTES } from "../assets/world/mesh.js";

const b64 = (list) => Buffer.from(Uint8Array.from(list)).toString("base64");
const rgb = (color) => [color >> 16, (color >> 8) & 255, color & 255];
const each = (fn) => Array.from({ length: 256 }, (_, i) => fn(i & 15, i >> 4));
const high = (list) => list.flatMap((y) => [(y >> 8) & 255, y & 255]);

const SAND = 0xf7e9a3;
const LEAF = 0x007c00;
const WOOD = 0x8f7748;
const COLORS = [GRASS, SAND, 0x4040ff, LEAF, WOOD, 0xff0000, DIRT];
const at = (color) => COLORS.indexOf(color);

// A chunk as it arrives. column(x, z) gives y, top, side, shine and, below
// leaves, ground, groundTop and leaves.
function message(x, z, column) {
  const all = each((a, b) => ({ y: 64, top: GRASS, side: DIRT, shine: 0, ...column(a, b) }));
  const m = {
    x,
    z,
    heights: b64(high(all.map((c) => c.y))),
    top: b64(all.map((c) => at(c.top))),
    side: b64(all.map((c) => at(c.side))),
    light: b64(Array.from({ length: 128 }, (_, i) => all[i * 2].shine | (all[i * 2 + 1].shine << 4))),
    palette: b64(COLORS.flatMap(rgb)),
  };
  if (!all.some((c) => c.leaves)) return m;
  return { ...m, ground: b64(high(all.map((c) => c.ground ?? c.y))), groundTop: b64(all.map((c) => at(c.groundTop ?? c.top))), leaves: b64(all.map((c) => c.leaves ?? 0)) };
}
const EMPTY = -32768;
const flat = () => ({});

function landOf(...messages) {
  const land = new Land();
  for (const m of messages) land.put(decode(m));
  return land;
}

// The rectangles of a mesh as { face, kind, x, y, z } with the range of each.
function quads({ n, data }) {
  const view = new DataView(data.buffer, data.byteOffset);
  return Array.from({ length: n }, (_, q) => {
    const corner = (v, i) => view.getInt16(q * QUAD_BYTES + v * 12 + i * 2, true);
    const range = (i) => {
      const all = [0, 1, 2, 3].map((v) => corner(v, i));
      return [Math.min(...all), Math.max(...all)];
    };
    const own = (i) => view.getUint8(q * QUAD_BYTES + i);
    return { face: own(6), kind: own(7), color: (own(8) << 16) | (own(9) << 8) | own(10), x: range(0), y: range(1), z: range(2) };
  });
}
const [UP, SOUTH, NORTH, EAST, WEST] = [0, 2, 3, 4, 5];
const mesh = (land, x = 0, z = 0) => quads(meshChunk(land, land.get(x, z), -64));

test("a chunk is read from its bytes", () => {
  const c = decode(
    message(3, -2, (x, z) => {
      if (x === 1 && z === 0) return { y: -5, top: SAND, side: SAND, shine: 7 };
      if (x === 2 && z === 0) return { y: EMPTY };
      if (x === 3 && z === 0) return { top: 0x4040ff, side: 0x4040ff };
      if (x === 4 && z === 0) return { top: 0xff0000, side: 0xff0000, shine: 15 };
      return {};
    })
  );
  assert.deepEqual([c.x, c.z], [3, -2]);
  assert.deepEqual([...c.stands.slice(0, 5)], [65, -4, VOID, 65, 65]);
  assert.deepEqual([...c.kind.slice(0, 5)], [PLAIN, PLAIN, PLAIN, WATER, GLOW]);
  assert.deepEqual([...c.light.slice(0, 5)], [0, 7, 0, 0, 15]);
  assert.equal(c.top[1], SAND);
  assert.notEqual(c.top[4], 0xff0000, "lava is drawn in a colour of its own");
  assert.equal(c.low, -4, "the empty column does not count");
  assert.equal(c.under[0], VOID);
});

test("below leaves there is the ground, and a trunk only where one stands", () => {
  const tree = (x, z) => {
    if (z !== 0 || x > 1) return {};
    return { y: 72, top: LEAF, side: x ? LEAF : WOOD, ground: 64, groundTop: GRASS, leaves: 3 };
  };
  const c = decode(message(0, 0, tree));
  assert.deepEqual([...c.crown.slice(0, 3)], [73, 73, 65]);
  assert.deepEqual([...c.under.slice(0, 3)], [70, 70, VOID]);
  assert.deepEqual([...c.stands.slice(0, 3)], [65, 65, 65]);
  assert.deepEqual([...c.trunk.slice(0, 3)], [WOOD, NONE, NONE]);
  assert.equal(c.top[0], GRASS);
  assert.equal(c.leaf[0], LEAF);
});

test("chunks are found by any block in them, on both sides of zero and far out", () => {
  const far = 1_800_000;
  const land = landOf(message(-1, -1, () => ({ y: 10 })), message(0, 0, () => ({ y: 20 })), message(far, -far, () => ({ y: 30 })));
  assert.equal(land.read("stands", -0.5, -16), 11);
  assert.equal(land.read("stands", 15.9, 0), 21);
  assert.equal(land.read("stands", far * 16 + 3, -far * 16 + 15), 31);
  assert.equal(land.read("stands", 16, 0), UNLOADED);
  assert.equal(land.read("stands", 0, -1), UNLOADED);
});

test("flat land has no sides inside, and only one rectangle per row above", () => {
  const land = landOf(...[-1, 0, 1].flatMap((x) => [-1, 0, 1].map((z) => message(x, z, flat))));
  const all = mesh(land);
  assert.equal(all.length, 16);
  assert.ok(all.every((q) => q.face === UP && q.y[0] === 65 && q.x[0] === 0 && q.x[1] === 16));
});

test("a wall reaches from a column down to its neighbour, also across chunks", () => {
  const land = landOf(message(0, 0, flat), message(1, 0, () => ({ y: 60 })), message(-1, 0, flat), message(0, 1, flat), message(0, -1, flat));
  const sides = mesh(land).filter((q) => q.face !== UP);
  assert.ok(sides.every((q) => q.face === EAST && q.x[0] === 16 && q.kind !== EDGE));
  assert.deepEqual([Math.min(...sides.map((q) => q.y[0])), Math.max(...sides.map((q) => q.y[1]))], [61, 65]);
  assert.deepEqual(mesh(land, 1, 0).filter((q) => q.face === WEST), [], "the lower side has nothing to show");
});

test("land that ends is closed down to the floor of the world, unless a chunk follows", () => {
  const alone = mesh(landOf(message(0, 0, flat))).filter((q) => q.face !== UP);
  for (const face of [SOUTH, NORTH, EAST, WEST]) {
    const own = alone.filter((q) => q.face === face);
    assert.deepEqual([Math.min(...own.map((q) => q.y[0])), Math.max(...own.map((q) => q.y[1]))], [-64, 65], `face ${face}`);
    assert.ok(own.every((q) => q.kind === EDGE), `face ${face}`);
  }
  const joined = mesh(landOf(message(0, 0, flat), message(1, 0, flat)));
  assert.equal(joined.filter((q) => q.face === EAST).length, 0);
});

test("an island ends in the air rather than at the floor", () => {
  const land = landOf(message(0, 0, (x, z) => (x === 8 && z === 8 ? {} : { y: EMPTY })));
  const all = mesh(land);
  assert.equal(all.filter((q) => q.face === UP).length, 1);
  assert.equal(Math.min(...all.map((q) => q.y[0])), 60);
});

test("grass is green on top and soil on its sides", () => {
  const land = landOf(message(0, 0, (x) => ({ y: x < 8 ? 64 : 63 })));
  const step = mesh(land).find((q) => q.face === EAST && q.x[0] === 8);
  const top = mesh(land).find((q) => q.face === UP);
  assert.ok((top.color >> 8 & 255) > top.color >> 16, "green");
  assert.ok((step.color >> 8 & 255) < step.color >> 16, "brown");
});

test("leaves float over the ground, and a trunk joins the two", () => {
  const land = landOf(message(0, 0, (x, z) => (x === 8 && z === 8 ? { y: 72, top: LEAF, side: WOOD, ground: 64, groundTop: GRASS, leaves: 3 } : {})));
  const there = mesh(land).filter((q) => q.x[0] >= 8 && q.x[1] <= 9 && q.z[0] >= 8 && q.z[1] <= 9 && q.kind !== EDGE);
  const spans = there.filter((q) => q.face > 1).map((q) => q.y.join());
  assert.equal(spans.filter((s) => s === "70,73").length, 4, "the crown's four sides");
  assert.equal(spans.filter((s) => s === "65,70").length, 4, "the trunk's four sides");
  assert.deepEqual(there.filter((q) => q.face === UP).map((q) => q.y[0]).sort(), [65, 73]);
  assert.deepEqual(there.filter((q) => q.face === 1).map((q) => q.y[0]), [70]);
});

test("light spreads across chunks, and a wall takes the sun from what is behind it", () => {
  const lamp = message(1, 0, (x, z) => (x === 0 && z === 8 ? { shine: 15 } : {}));
  const lit = bakeLight(landOf(message(0, 0, flat), lamp), decode(message(0, 0, flat)));
  const glow = (x, z) => lit[(z * 16 + x) * 4];
  assert.ok(glow(15, 8) > 200);
  assert.ok(glow(10, 8) > 0 && glow(10, 8) < glow(15, 8));
  assert.equal(glow(0, 8), 0);

  const wall = landOf(message(0, 0, (x) => ({ y: x === 4 ? 74 : 64 })));
  const shade = bakeLight(wall, wall.get(0, 0));
  const sun = (x) => shade[(2 * 16 + x) * 4 + 2];
  assert.equal(sun(0), 255);
  assert.ok(sun(6) < 100);
});

const camera = (over = {}) => ({ x: 0, y: 64, z: 0, d: 200, yaw: 0, tilt: 0, lift: 0, ...over });

test("the area asked for follows the camera and never exceeds what the server gives", () => {
  assert.deepEqual([areaOf(camera({ x: -1, z: 33 }), 1.6).x, areaOf(camera({ x: -1, z: 33 }), 1.6).z], [-1, 2]);
  for (const aspect of [0.4, 1, 1.6, 3.5]) {
    const far = farthest(aspect);
    assert.equal(areaOf(camera({ d: far * 1.4 }), aspect).radius, 16);
    assert.equal(areaOf(camera({ d: NEAREST }), aspect).radius, 8);
    const middle = areaOf(camera({ d: far * 0.6 }), aspect).radius;
    assert.ok(middle > 8 && middle < 16, `${middle} at ${aspect}`);
  }
  for (const v of Object.values(areaOf(camera({ x: 123.4, z: -9.7, d: 77.7 }), 1.3))) assert.ok(Number.isInteger(v));
});

test("a small step stays within the area the server has", () => {
  const was = { world: "a", x: 0, z: 0, radius: 10 };
  assert.ok(worthAsking(null, was));
  assert.ok(!worthAsking(was, { ...was, x: 1, radius: 11 }));
  assert.ok(worthAsking(was, { ...was, z: -2 }));
  assert.ok(worthAsking(was, { ...was, radius: 12 }));
  assert.ok(worthAsking(was, { ...was, world: "b" }));
  assert.ok(worthAsking({ ...was, radius: 15 }, { ...was, radius: 16 }));
  assert.ok(!worthAsking({ ...was, radius: 16 }, { ...was, radius: 16 }));
});

test("the point looked at is in the middle, also far from the origin", () => {
  const cam = camera({ x: 20_000_123.5, z: -19_999_877.25, d: 40, yaw: 1 });
  const base = { x: Math.floor(cam.x / 1024) * 1024, z: Math.floor(cam.z / 1024) * 1024 };
  const { view } = pictureOf(cam, 1.6, base);
  const [x, y] = project(view, cam.x - base.x, cam.y, cam.z - base.z);
  assert.ok(Math.abs(x - 0.5) < 1e-3 && Math.abs(y - 0.5) < 1e-3);
  assert.equal(project(view, cam.x - base.x + Math.sin(1) * 400, cam.y + 400, cam.z - base.z + Math.cos(1) * 400), null, "behind the camera");
});

test("far away the view is a map, and it tilts on the way in", () => {
  const pitch = (d) => pitchOf(camera({ d }), 1.6);
  assert.ok(pitch(farthest(1.6)) > 1.5);
  assert.ok(pitch(NEAREST) < 0.5);
  assert.ok(pitch(100) > pitch(40));
});

test("dragging moves the land with the pointer", () => {
  const cam = camera({ d: farthest(1.6) });
  const [x, z] = groundOffset(cam, 1.6, 0.25, 0);
  assert.ok(x > 0 && Math.abs(z) < 1e-9);
  assert.ok(groundOffset(cam, 1.6, 0, 0.25)[1] > 0);
});

test("the camera looks over what stands in its way", () => {
  const land = landOf(message(0, 0, (x, z) => ({ y: z === 12 ? 90 : 64 })), message(0, 1, flat));
  assert.equal(liftOver(landOf(message(0, 0, flat), message(0, 1, flat)), camera({ x: 8, y: 66, z: 8, d: 20 }), 1.6), 0);
  assert.ok(liftOver(land, camera({ x: 8, y: 66, z: 8, d: 20 }), 1.6) > 0.3);
  const pit = landOf(message(0, 0, (x, z) => ({ y: x === 8 && z === 8 ? 64 : 90 })));
  assert.equal(liftOver(pit, camera({ x: 8.5, y: 66, z: 8.5, d: 20 }), 1.6), 1.3, "as steep as it gets");
});

test("a day goes from noon to midnight, and a world without a sky has neither", () => {
  assert.equal(daylight({ sky: true, time: 6000 }), 1);
  assert.equal(daylight({ sky: true, time: 18000 }), 0);
  assert.equal(daylight({ sky: false, time: 18000 }), daylight({ sky: false, time: 6000 }));
});

const player = (over) => ({ uuid: "u", name: "Ann", world: "a", x: 0, y: 64, z: 0, yaw: 0, ...over });

test("a player glides between two reports and turns the short way around", () => {
  const people = new People();
  people.report([player({ yaw: 170 })], 1000);
  people.report([player({ x: 2, yaw: -170 })], 1250);
  const e = people.all.get("u");
  assert.equal(e.x, 0);
  const start = e.turn;
  people.step(1400);
  assert.ok(e.x > 0.5 && e.x < 1.9);
  assert.ok(e.moving);
  assert.ok(Math.abs(e.turn - start) < 0.4, `turned by ${e.turn - start}`);
  people.step(2000);
  assert.equal(e.x, 2);
  assert.ok(!e.moving);
  assert.ok(Math.abs(e.turn - start) > 0.3 && Math.abs(e.turn - start) < 0.4);
});

test("a teleport or another world is a jump, and whoever leaves is gone after a moment", () => {
  const people = new People();
  people.report([player()], 1000);
  assert.equal(people.all.get("u").born, -Infinity, "whoever is there at first has not just joined");
  people.report([player({ x: 100 })], 1250);
  assert.equal(people.all.get("u").x, 100);
  people.report([player({ x: 101, world: "b" })], 1500);
  assert.deepEqual([people.all.get("u").x, people.all.get("u").world], [101, "b"]);
  people.report([player({ x: 101, world: "b" }), player({ uuid: "v" })], 1750);
  assert.equal(people.all.get("v").born, 1750);
  people.report([player({ uuid: "v" })], 2000);
  assert.equal(people.all.get("u").gone, 2000);
  people.step(3300);
  assert.deepEqual([...people.all.keys()], ["v"]);
});
