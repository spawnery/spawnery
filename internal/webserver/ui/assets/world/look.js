// How a player looks. A real skin would have to come from Mojang's servers, so
// each UUID gets a face and clothes of its own instead.

import { FIGURE } from "./mesh.js";

const SKINS = [[238, 190, 152], [214, 160, 118], [172, 118, 78], [120, 78, 52], [250, 214, 184]];
const HAIR = [[52, 34, 24], [120, 74, 34], [214, 170, 82], [30, 28, 34], [168, 66, 34], [196, 196, 204], [92, 60, 150], [46, 122, 116]];
const CLOTH = [[52, 120, 190], [188, 62, 56], [66, 146, 84], [226, 168, 50], [126, 82, 178], [58, 60, 72], [222, 222, 228], [40, 152, 158], [214, 108, 152]];
const LEGS = [CLOTH[0], CLOTH[5], [84, 66, 50], [70, 84, 122]];
const EYES = [[60, 90, 170], [70, 120, 70], [84, 54, 36]];

function choices(text) {
  let n = 2166136261;
  for (let i = 0; i < text.length; i += 1) n = Math.imul(n ^ text.charCodeAt(i), 16777619);
  return (count) => {
    n = Math.imul(n ^ (n >>> 15), 2246822519);
    n ^= n >>> 13;
    return (n >>> 0) % count;
  };
}

const looks = new Map();
export function lookOf(uuid) {
  if (!looks.has(uuid)) {
    const pick = choices(uuid);
    const of = (list) => list[pick(list.length)];
    looks.set(uuid, { skin: of(SKINS), hair: of(HAIR), shirt: of(CLOTH), legs: of(LEGS), eye: of(EYES), long: pick(5) < 2, face: null });
  }
  return looks.get(uuid);
}

// Eight by eight pixels, like the front of a head in a skin.
export function faceOf(uuid) {
  const look = lookOf(uuid);
  if (look.face) return look.face;
  const face = document.createElement("canvas");
  face.width = 8;
  face.height = 8;
  const pen = face.getContext("2d");
  const dot = (color, x, y, w = 1, t = 1) => {
    pen.fillStyle = `rgb(${color})`;
    pen.fillRect(x, y, w, t);
  };
  dot(look.skin, 0, 0, 8, 8);
  dot(look.hair, 0, 0, 8, 2);
  dot(look.hair, 0, 2, 1, look.long ? 5 : 2);
  dot(look.hair, 7, 2, 1, look.long ? 5 : 2);
  dot([250, 250, 250], 1, 4, 2);
  dot([250, 250, 250], 5, 4, 2);
  dot(look.eye, 2, 4);
  dot(look.eye, 5, 4);
  dot(look.skin.map((v) => v * 0.72), 3, 6, 2);
  look.face = face;
  return face;
}

const CORNERS = [
  [[0, 1, 0], [1, 1, 0], [1, 1, 1], [0, 1, 1]],
  [[0, 0, 0], [1, 0, 0], [1, 0, 1], [0, 0, 1]],
  [[0, 0, 1], [1, 0, 1], [1, 1, 1], [0, 1, 1]],
  [[0, 0, 0], [1, 0, 0], [1, 1, 0], [0, 1, 0]],
  [[1, 0, 0], [1, 0, 1], [1, 1, 1], [1, 1, 0]],
  [[0, 0, 0], [0, 0, 1], [0, 1, 1], [0, 1, 0]],
];
const OUTWARDS = [[0, 1], [0, -1], [1, 0], [-1, 0]];
export const FIGURE_BYTES = 20;
const BOXES = 9;

// The boxes everyone on the picture is made of, in one buffer.
export class Figures {
  constructor() {
    this.n = 0;
    this.room(32);
  }
  room(people) {
    const bytes = people * BOXES * 24 * FIGURE_BYTES;
    if (this.buffer?.byteLength >= bytes) return;
    this.buffer = new ArrayBuffer(bytes * 2);
    this.f32 = new Float32Array(this.buffer);
    this.u8 = new Uint8Array(this.buffer);
  }
  start(people) {
    this.room(people);
    this.n = 0;
  }
  get quads() {
    return this.n / 4;
  }
  get data() {
    return new Uint8Array(this.buffer, 0, this.n * FIGURE_BYTES);
  }
  // base is what the coordinates are measured from.
  add(e, scale, base) {
    if (scale <= 0) return;
    const look = lookOf(e.uuid);
    const s = Math.sin(e.turn);
    const c = Math.cos(e.turn);
    const box = (x, y, z, w, t, d, color, swing = 0) => {
      const ss = Math.sin(swing);
      const sc = Math.cos(swing);
      for (let f = 0; f < 6; f += 1) {
        // Which way the turned face looks, so light falls on it as on the land.
        let face = f;
        if (f > 1) {
          const [lx, lz] = OUTWARDS[f - 2];
          const wx = lx * c + lz * s;
          const wz = -lx * s + lz * c;
          face = Math.abs(wz) > Math.abs(wx) ? (wz > 0 ? 2 : 3) : wx > 0 ? 4 : 5;
        }
        for (const corner of CORNERS[f]) {
          const lx = x + (corner[0] - 0.5) * w;
          const down = (corner[1] - 1) * t;
          const deep = (corner[2] - 0.5) * d;
          const lz = z + deep * sc + down * ss;
          const o = this.n * FIGURE_BYTES;
          this.f32[o / 4] = e.x - base.x + (lx * c + lz * s) * scale;
          this.f32[o / 4 + 1] = e.y + (y + down * sc - deep * ss) * scale;
          this.f32[o / 4 + 2] = e.z - base.z + (-lx * s + lz * c) * scale;
          this.u8[o + 12] = face;
          this.u8[o + 13] = FIGURE;
          this.u8.set(color, o + 14);
          this.u8[o + 17] = 215;
          this.n += 1;
        }
      }
    };
    const walk = e.moving ? Math.sin(e.stride) * 0.75 : 0;
    box(-0.125, 0.75, 0, 0.25, 0.75, 0.25, look.legs, walk);
    box(0.125, 0.75, 0, 0.25, 0.75, 0.25, look.legs, -walk);
    box(0, 1.5, 0, 0.5, 0.75, 0.25, look.shirt);
    box(-0.36, 1.5, 0, 0.22, 0.75, 0.24, look.shirt, -walk);
    box(0.36, 1.5, 0, 0.22, 0.75, 0.24, look.shirt, walk);
    box(0, 2, 0, 0.5, 0.5, 0.5, look.skin);
    box(0, 2.04, -0.03, 0.54, look.long ? 0.5 : 0.18, 0.5, look.hair);
    box(-0.12, 1.79, 0.25, 0.1, 0.08, 0.02, look.eye);
    box(0.12, 1.79, 0.25, 0.1, 0.08, 0.02, look.eye);
  }
}
