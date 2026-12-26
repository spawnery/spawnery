// Turns one chunk into rectangles and into the light that falls on it.

import { DIRT, GLOW, GRASS, NONE, PLAIN, STONE, tone, UNLOADED, VOID } from "./data.js";

export const FIGURE = 3;
// Where the loaded part of the world ends, faded out towards the bottom.
export const EDGE = 4;
export const SHADED = 5;
export const QUAD_BYTES = 48;

const SOIL = 4;
const ISLAND = 5;
const SIDE_SHADE = 215;
export const SIDES = [
  [0, 1, 2],
  [0, -1, 3],
  [1, 0, 4],
  [-1, 0, 5],
];

// Four corners of twelve bytes each: x, y and z in the chunk as int16, the
// face, the kind, the colour and its shade.
class Quads {
  constructor() {
    this.room = 1024;
    this.n = 0;
    this.grow();
  }
  grow() {
    const next = new ArrayBuffer(this.room * QUAD_BYTES);
    if (this.buffer) new Uint8Array(next).set(new Uint8Array(this.buffer));
    this.buffer = next;
    this.i16 = new Int16Array(next);
    this.u8 = new Uint8Array(next);
  }
  add(p, face, kind, color, shade) {
    if (this.n >= this.room) {
      this.room *= 2;
      this.grow();
    }
    const c = tone(color);
    for (let v = 0; v < 4; v += 1) {
      const at = this.n * QUAD_BYTES + v * 12;
      this.i16[at / 2] = p[v * 3];
      this.i16[at / 2 + 1] = p[v * 3 + 1];
      this.i16[at / 2 + 2] = p[v * 3 + 2];
      this.u8[at + 6] = face;
      this.u8[at + 7] = kind;
      this.u8[at + 8] = c >> 16;
      this.u8[at + 9] = c >> 8;
      this.u8[at + 10] = c;
      this.u8[at + 11] = shade;
    }
    this.n += 1;
  }
}

const flat = (x, end, y, z) => [x, y, z, end, y, z, end, y, z + 1, x, y, z + 1];

// From a to b along the edge of a column row, from the plane lo up to hi.
function wall(face, line, a, b, lo, hi) {
  const at = line + (face === 2 || face === 4 ? 1 : 0);
  return face < 4 ? [a, lo, at, b, lo, at, b, hi, at, a, hi, at] : [at, lo, a, at, lo, b, at, hi, b, at, hi, a];
}

// floor is the lowest plane of the world.
export function meshChunk(land, chunk, floor) {
  const out = new Quads();
  const { crown, stands, under, trunk, kind, leaf, top, side } = chunk;
  const leafy = (i) => under[i] !== VOID;
  const near = (field, x, z) => (x >= 0 && z >= 0 && x < 16 && z < 16 ? chunk[field][z * 16 + x] : land.read(field, chunk.x * 16 + x, chunk.z * 16 + z));
  const known = (y) => y !== VOID && y !== UNLOADED;
  // As on the game's own maps: lighter than the block to the north if it
  // stands higher, darker if it stands lower.
  const shadeOf = (field, x, z, y) => {
    const north = near(field, x, z - 1);
    return !known(north) || north === y ? 215 : north < y ? 255 : 125;
  };
  const row = (z, has, same, add) => {
    for (let x = 0; x < 16; ) {
      const i = z * 16 + x;
      let end = x + 1;
      if (has(i)) {
        while (end < 16 && has(z * 16 + end) && same(i, z * 16 + end, x, end)) end += 1;
        add(i, x, end);
      }
      x = end;
    }
  };

  for (let z = 0; z < 16; z += 1) {
    const shade = Array.from({ length: 16 }, (_, x) => shadeOf("stands", x, z, stands[z * 16 + x]));
    row(
      z,
      (i) => stands[i] !== VOID,
      (i, j, x, end) => stands[i] === stands[j] && top[i] === top[j] && kind[i] === kind[j] && leafy(i) === leafy(j) && shade[x] === shade[end],
      (i, x, end) => out.add(flat(x, end, stands[i], z), 0, leafy(i) ? SHADED : kind[i], top[i], shade[x])
    );
    const above = Array.from({ length: 16 }, (_, x) => shadeOf("crown", x, z, crown[z * 16 + x]));
    row(
      z,
      leafy,
      (i, j, x, end) => crown[i] === crown[j] && leaf[i] === leaf[j] && above[x] === above[end],
      (i, x, end) => out.add(flat(x, end, crown[i], z), 0, PLAIN, leaf[i], above[x])
    );
    row(
      z,
      leafy,
      (i, j) => under[i] === under[j] && leaf[i] === leaf[j],
      (i, x, end) => out.add(flat(x, end, under[i], z), 1, PLAIN, leaf[i], 120)
    );
  }

  for (const [dx, dz, face] of SIDES) {
    for (let line = 0; line < 16; line += 1) {
      let run = null;
      const flush = (end) => {
        if (!run) return;
        const { i, a, y, low, edge } = run;
        const own = kind[i] === GLOW || !edge ? kind[i] : EDGE;
        const put = (lo, hi, color) => hi > lo && out.add(wall(face, line, a, end, lo, hi), face, own, color, SIDE_SHADE);
        // Grass is green on its top only, and below the soil there is stone.
        const first = top[i] === GRASS ? DIRT : top[i];
        const rest = side[i] === GRASS ? DIRT : side[i];
        const deep = rest === DIRT ? Math.max(low, y - SOIL) : low;
        const from = first === rest ? y : Math.max(deep, y - 1);
        put(from, y, first);
        put(deep, from, rest);
        put(low, deep, STONE);
        run = null;
      };
      for (let a = 0; a < 16; a += 1) {
        const [x, z] = face < 4 ? [a, line] : [line, a];
        const i = z * 16 + x;
        const y = stands[i];
        const other = near("stands", x + dx, z + dz);
        const edge = other === UNLOADED;
        const low = edge ? floor : other === VOID ? Math.max(floor, y - ISLAND) : other;
        if (y === VOID || low >= y) {
          flush(a);
          continue;
        }
        if (run && (run.y !== y || run.low !== low || run.edge !== edge || top[run.i] !== top[i] || side[run.i] !== side[i] || kind[run.i] !== kind[i])) flush(a);
        run ||= { i, a, y, low, edge };
      }
      flush(16);
    }
  }

  for (let i = 0; i < 256; i += 1) {
    if (!leafy(i)) continue;
    const [x, z] = [i & 15, i >> 4];
    for (const [dx, dz, face] of SIDES) {
      const [a, line] = face < 4 ? [x, z] : [z, x];
      if (trunk[i] !== NONE && stands[i] !== VOID) out.add(wall(face, line, a, a + 1, stands[i], under[i]), face, SHADED, trunk[i], SIDE_SHADE);
      const next = near("under", x + dx, z + dz);
      const hidden = known(next) && next <= under[i] ? near("crown", x + dx, z + dz) : near("stands", x + dx, z + dz);
      const from = known(hidden) ? Math.max(under[i], hidden) : under[i];
      if (from < crown[i]) out.add(wall(face, line, a, a + 1, from, crown[i]), face, PLAIN, leaf[i], SIDE_SHADE);
    }
  }
  return { n: out.n, data: new Uint8Array(out.buffer, 0, out.n * QUAD_BYTES) };
}

/* Light */

const PAD = 24;
const WIDE = 16 + 2 * PAD;
const REACH = 12;
const SUN = [-0.55, 0.83];
const NOTHING = -1e4;

const heights = new Int32Array(WIDE * WIDE);
const lamp = new Float32Array(256);

// Four bytes per column: the light of lamps, how open it is, whether the sun
// reaches it.
export function bakeLight(land, chunk) {
  const out = new Uint8Array(256 * 4);
  const lights = [];
  lamp.fill(0);
  for (let bz = -2; bz < 3; bz += 1) {
    for (let bx = -2; bx < 3; bx += 1) {
      const c = land.get(chunk.x + bx, chunk.z + bz);
      for (let z = Math.max(0, bz * 16 + PAD); z < Math.min(WIDE, bz * 16 + PAD + 16); z += 1) {
        for (let x = Math.max(0, bx * 16 + PAD); x < Math.min(WIDE, bx * 16 + PAD + 16); x += 1) {
          const i = ((z - PAD) & 15) * 16 + ((x - PAD) & 15);
          heights[z * WIDE + x] = !c || c.crown[i] === VOID ? NOTHING : c.crown[i];
        }
      }
      if (!c || Math.abs(bx) > 1 || Math.abs(bz) > 1) continue;
      for (let i = 0; i < 256; i += 1) {
        if (!c.light[i]) continue;
        const [x, z] = [i & 15, i >> 4];
        // The middle of a lake of lava adds nothing its shore does not.
        const inner = x > 0 && x < 15 && z > 0 && z < 15 && [i - 1, i + 1, i - 16, i + 16].every((j) => c.light[j] === c.light[i]);
        if (!inner) lights.push([bx * 16 + x, bz * 16 + z, c.light[i] / 15]);
        else if (c === chunk) lamp[i] = c.light[i] / 15;
      }
    }
  }
  for (const [lx, lz, power] of lights) {
    const r = REACH * power;
    for (let z = Math.max(0, Math.ceil(lz - r)); z <= Math.min(15, lz + r); z += 1) {
      for (let x = Math.max(0, Math.ceil(lx - r)); x <= Math.min(15, lx + r); x += 1) {
        const q = (1 - Math.hypot(x - lx, z - lz) / r) * power;
        if (q > lamp[z * 16 + x]) lamp[z * 16 + x] = q;
      }
    }
  }
  for (let i = 0; i < 256; i += 1) {
    const [x, z] = [(i & 15) + PAD, (i >> 4) + PAD];
    const y = heights[z * WIDE + x];
    let around = 0;
    for (let b = -2; b <= 2; b += 1) {
      for (let a = -2; a <= 2; a += 1) around += Math.min(4, Math.max(0, heights[(z + b) * WIDE + x + a] - y));
    }
    let sun = 255;
    for (let k = 1; k < 26; k += 1) {
      if (heights[Math.round(z + SUN[1] * k) * WIDE + Math.round(x + SUN[0] * k)] > y + k * 0.95) {
        sun = 30;
        break;
      }
    }
    out[i * 4] = lamp[i] * 255;
    out[i * 4 + 1] = 255 * (1 - Math.min(0.85, around / 52));
    out[i * 4 + 2] = sun;
    out[i * 4 + 3] = 255;
  }
  return out;
}
