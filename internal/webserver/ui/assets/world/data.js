// What the agent sends about a world, as the view needs it. Heights are the
// planes blocks end at, so the top of a block at y 64 is 65.

export const VOID = -32768;
export const UNLOADED = -32767;
export const NONE = -1;
export const PLAIN = 0;
export const WATER = 1;
export const GLOW = 2;

const JUMP = 12;
const LEAVING_MS = 1200;

export const GRASS = 0x7fb238;
export const DIRT = 0x976d4d;
export const STONE = 0x707070;
const BLUE = 0x4040ff;
const FIRE = 0xff0000;

// The game's map colours are made for paper. These are closer to the blocks.
const TONES = new Map([
  [GRASS, 0x76aa3a],
  [DIRT, 0x92694a],
  [STONE, 0x76767a],
  [BLUE, 0x3862d6],
  [0x007c00, 0x347628],
  [0xffffff, 0xf6f9fc],
  [0xf7e9a3, 0xecde9c],
  [0xa0a0ff, 0xa4bef2],
]);
export const tone = (color) => TONES.get(color) ?? color;

const LAVA = 0xff741a;

const bytesOf = (text) => Uint8Array.from(atob(text ?? ""), (c) => c.charCodeAt(0));
const plane = (heights, i) => {
  const y = ((heights[i * 2] << 24) >> 16) | heights[i * 2 + 1];
  return y === VOID ? VOID : y + 1;
};

export function decode(m) {
  const heights = bytesOf(m.heights);
  const palette = bytesOf(m.palette);
  const [top, side, light] = [bytesOf(m.top), bytesOf(m.side), bytesOf(m.light)];
  const [ground, groundTop, leaves] = [bytesOf(m.ground), bytesOf(m.groundTop), bytesOf(m.leaves)];
  const colorOf = (place) => (palette[place * 3] << 16) | (palette[place * 3 + 1] << 8) | palette[place * 3 + 2];
  const c = {
    x: m.x,
    z: m.z,
    // The topmost block, leaves included.
    crown: new Int16Array(256),
    // What a player would stand on.
    stands: new Int16Array(256),
    // Where the leaves end below, VOID without any.
    under: new Int16Array(256).fill(VOID),
    // The colour of a trunk between the ground and the leaves, NONE without one.
    trunk: new Int32Array(256).fill(NONE),
    kind: new Uint8Array(256),
    light: new Uint8Array(256),
    leaf: new Int32Array(256),
    top: new Int32Array(256),
    side: new Int32Array(256),
    low: Infinity,
  };
  for (let i = 0; i < 256; i += 1) {
    const color = colorOf(top[i]);
    const below = colorOf(side[i]);
    const shine = (light[i >> 1] >> ((i & 1) * 4)) & 15;
    c.crown[i] = plane(heights, i);
    c.light[i] = shine;
    if (leaves[i]) {
      c.leaf[i] = color;
      c.under[i] = c.crown[i] - leaves[i];
      c.stands[i] = plane(ground, i);
      if (below !== color) c.trunk[i] = below;
      c.top[i] = colorOf(groundTop[i]);
      c.side[i] = c.top[i];
    } else {
      c.stands[i] = c.crown[i];
      c.kind[i] = color === BLUE ? WATER : shine > 11 ? GLOW : PLAIN;
      c.top[i] = color === FIRE && shine > 11 ? LAVA : color;
      c.side[i] = c.top[i] === LAVA ? LAVA : below;
    }
    if (c.stands[i] !== VOID) c.low = Math.min(c.low, c.stands[i]);
  }
  return c;
}

export const keyOf = (x, z) => x * 4194304 + z;

// The chunks that are here, wherever in the world they lie.
export class Land {
  constructor() {
    this.chunks = new Map();
  }
  get(x, z) {
    return this.chunks.get(keyOf(x, z));
  }
  put(chunk) {
    this.chunks.set(keyOf(chunk.x, chunk.z), chunk);
  }
  delete(x, z) {
    return this.chunks.delete(keyOf(x, z));
  }
  // One of a chunk's fields for the column a block lies in.
  read(field, x, z) {
    const [bx, bz] = [Math.floor(x), Math.floor(z)];
    const chunk = this.get(bx >> 4, bz >> 4);
    return chunk ? chunk[field][(bz & 15) * 16 + (bx & 15)] : UNLOADED;
  }
}

const mix = (a, b, t) => a + (b - a) * t;
export const nearestTurn = (from, to) => from + Math.atan2(Math.sin(to - from), Math.cos(to - from));

// The players between two reports of where they are.
export class People {
  constructor() {
    this.all = new Map();
    this.last = 0;
  }
  report(list, now) {
    // A little longer than the reports are apart, so nobody stops in between.
    const took = this.last ? Math.min(700, Math.max(200, now - this.last)) * 1.15 : 0;
    const first = !this.last;
    this.last = now;
    this.step(now);
    const here = new Set(list.map((p) => p.uuid));
    for (const e of this.all.values()) if (!here.has(e.uuid)) e.gone ||= now;
    for (const p of list) {
      // Minecraft's yaw is 0 towards the south and grows clockwise.
      const turn = (-p.yaw * Math.PI) / 180;
      const old = this.all.get(p.uuid);
      const far = !old || old.gone || old.world !== p.world || Math.hypot(p.x - old.x, p.y - old.y, p.z - old.z) > JUMP;
      const e = far ? { uuid: p.uuid, name: p.name, world: p.world, x: p.x, y: p.y, z: p.z, turn, stride: 0, born: first ? -Infinity : now, gone: 0 } : old;
      e.from = { x: e.x, y: e.y, z: e.z, turn: e.turn, stride: e.stride };
      e.to = { x: p.x, y: p.y, z: p.z, turn: nearestTurn(e.turn, turn), stride: e.stride + Math.hypot(p.x - e.x, p.z - e.z) * 2.4 };
      e.start = now;
      e.took = far ? 0 : took;
      this.all.set(p.uuid, e);
    }
    this.step(now);
  }
  step(now) {
    for (const [id, e] of this.all) {
      if (e.gone && now - e.gone > LEAVING_MS) {
        this.all.delete(id);
        continue;
      }
      const t = e.took ? Math.min(1, (now - e.start) / e.took) : 1;
      for (const k of ["x", "y", "z", "turn", "stride"]) e[k] = mix(e.from[k], e.to[k], t);
      e.moving = t < 1 && !e.gone && e.to.stride - e.from.stride > 0.1;
    }
  }
}
