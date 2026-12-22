// A camera is the point it looks at, how far away it is, and how it is turned.
// Far away it looks straight down, close up it comes down to the players.

import { UNLOADED, VOID } from "./data.js";

const FOV = (38 * Math.PI) / 180;
const HALF = Math.tan(FOV / 2);
const CLOSE = 16;
const MIN_RADIUS = 8;
export const MAX_RADIUS = 16;
export const NEAREST = 9;

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));

// Where the largest area the server sends just fills the picture.
export const farthest = (aspect) => ((2 * MAX_RADIUS + 1) * 16) / (2 * HALF * Math.max(1, aspect));

export function pitchOf(cam, aspect) {
  const k = clamp(Math.log(cam.d / CLOSE) / Math.log(farthest(aspect) / CLOSE), 0, 1);
  return clamp(((24 + 65 * k ** 2.7) * Math.PI) / 180 + cam.tilt + cam.lift, 0.2, 1.555);
}

// The chunks worth asking for, in a square around the one in the middle.
export function areaOf(cam, aspect) {
  const blocks = cam.d * HALF * Math.max(1, aspect);
  return { x: Math.floor(cam.x / 16), z: Math.floor(cam.z / 16), radius: clamp(Math.ceil(blocks / 16) + 1, MIN_RADIUS, MAX_RADIUS) };
}

// A new area costs the server a pass over what is new in it, so small steps
// stay within the old one.
export const worthAsking = (was, next) => !was || was.world !== next.world || Math.max(Math.abs(was.x - next.x), Math.abs(was.z - next.z)) > 1 || Math.abs(was.radius - next.radius) > 1 || (next.radius === MAX_RADIUS && was.radius < next.radius);

// base is what the picture's coordinates are measured from: at the edge of a
// world a float cannot tell two blocks apart.
export function pictureOf(cam, aspect, base) {
  const p = pitchOf(cam, aspect);
  const [sp, cp, sy, cy] = [Math.sin(p), Math.cos(p), Math.sin(cam.yaw), Math.cos(cam.yaw)];
  const right = [cy, 0, -sy];
  const up = [-sy * sp, cp, -cy * sp];
  const back = [sy * cp, sp, cy * cp];
  const eye = [cam.x - base.x + back[0] * cam.d, cam.y + back[1] * cam.d, cam.z - base.z + back[2] * cam.d];
  const near = Math.max(0.5, cam.d * 0.05);
  const far = cam.d * 7 + 700;
  const row = (v, k) => [v[0] * k, v[1] * k, v[2] * k, -(v[0] * eye[0] + v[1] * eye[1] + v[2] * eye[2]) * k];
  const [rx, ry, rz] = [row(right, 1 / HALF / aspect), row(up, 1 / HALF), row(back, 1)];
  const a = (far + near) / (near - far);
  const b = (2 * far * near) / (near - far);
  return { eye, view: new Float32Array([0, 1, 2, 3].flatMap((i) => [rx[i], ry[i], rz[i] * a + (i === 3 ? b : 0), -rz[i]])) };
}

// Where a point lands between 0 and 1 from the top left, and how far away it
// is; null behind the camera.
export function project(m, x, y, z) {
  const q = m[3] * x + m[7] * y + m[11] * z + m[15];
  if (q <= 0.1) return null;
  return [(m[0] * x + m[4] * y + m[8] * z + m[12]) / q / 2 + 0.5, 0.5 - (m[1] * x + m[5] * y + m[9] * z + m[13]) / q / 2, q];
}

// How far apart on the ground the middle of the picture and a point so many
// parts of its height beside and below it are.
export function groundOffset(cam, aspect, right, down) {
  const unit = 2 * cam.d * HALF;
  const r = right * unit;
  const f = (-down * unit) / Math.max(0.4, Math.sin(pitchOf(cam, aspect)));
  return [Math.cos(cam.yaw) * r - Math.sin(cam.yaw) * f, -Math.sin(cam.yaw) * r - Math.cos(cam.yaw) * f];
}

// Up close a tree or a wall can stand between the camera and what it looks at:
// how much steeper it has to look to see past.
export function liftOver(land, cam, aspect) {
  if (cam.d > 90) return 0;
  const base = pitchOf({ ...cam, lift: 0 }, aspect);
  for (let lift = 0; lift < 1.3; lift += 0.07) {
    const p = Math.min(1.5, base + lift);
    let free = true;
    for (let k = 1.5; k < Math.min(cam.d, 60) && free; k += 0.5) {
      const x = cam.x + Math.sin(cam.yaw) * Math.cos(p) * k;
      const z = cam.z + Math.cos(cam.yaw) * Math.cos(p) * k;
      const y = cam.y + Math.sin(p) * k;
      const stands = land.read("stands", x, z);
      if (stands === UNLOADED) break;
      const under = land.read("under", x, z);
      if (stands > y - 0.4 || (under !== VOID && under < y + 0.6 && land.read("crown", x, z) > y - 0.4)) free = false;
    }
    if (free) return lift;
  }
  return 1.3;
}

// From 0 at midnight to 1 at noon. A world without a sky has neither.
export const daylight = (world) => (world?.sky ? clamp(0.5 + 0.9 * Math.cos(((world.time - 6000) / 12000) * Math.PI), 0, 1) : 0.45);
