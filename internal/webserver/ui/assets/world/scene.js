// Draws the land and the figures on it with WebGL 2.

import { GLOW, keyOf, VOID, WATER } from "./data.js";
import { FIGURE_BYTES } from "./look.js";
import { bakeLight, EDGE, FIGURE, meshChunk, QUAD_BYTES, SHADED } from "./mesh.js";

// The light of the land lies in one texture that repeats, larger than any
// area the server sends, so every chunk has a place of its own in it.
const LIGHTS = 1024;
const APPEAR_S = 0.7;
const DROP = 34;
const THROUGH = 0.4;

const VERTEX = `#version 300 es
layout(location=0) in vec3 aPos; layout(location=1) in vec4 aCol; layout(location=2) in vec2 aMeta;
uniform mat4 uView; uniform vec2 uAt; uniform float uDrop;
out vec3 vPos; out vec4 vCol; flat out int vFace; flat out int vKind;
void main() {
  vPos = vec3(aPos.x + uAt.x, aPos.y, aPos.z + uAt.y);
  vCol = aCol;
  vFace = int(aMeta.x + .5);
  vKind = int(aMeta.y + .5);
  gl_Position = uView * vec4(vPos.x, vPos.y - uDrop, vPos.z, 1.);
}`;

const FRAGMENT = `#version 300 es
precision highp float;
in vec3 vPos; in vec4 vCol; flat in int vFace; flat in int vKind;
uniform sampler2D uLight; uniform float uDay, uTime, uFade, uSolid, uFloor, uNear, uFar; uniform vec3 uBack, uEye;
out vec4 color;
const vec3 N[6] = vec3[6](vec3(0,1,0), vec3(0,-1,0), vec3(0,0,1), vec3(0,0,-1), vec3(1,0,0), vec3(-1,0,0));
const float SUNLIT[6] = float[6](1., 0., .92, .12, .2, .66);
float rnd(vec3 p) { p = fract(p * .1031); p += dot(p, p.zyx + 31.32); return fract((p.x + p.y) * p.z); }
void main() {
  vec3 n = N[vFace];
  vec3 base = vCol.rgb * mix(.74, 1.04, vCol.a);
  vec3 cell = floor(vPos - n * .01);
  if (vKind != ${FIGURE}) {
    base *= 1. + (rnd(cell) - .5) * .13 * uNear;
    vec2 f = vFace < 2 ? vPos.xz : vFace < 4 ? vPos.xy : vPos.zy;
    vec2 edge = abs(fract(f) - .5);
    base *= 1. - .1 * uNear * smoothstep(.46, .5, max(edge.x, edge.y));
  }
  vec4 l = texture(uLight, (vPos.xz + n.xz * .6) / ${LIGHTS}.);
  if (vKind == ${SHADED}) l.gb = vec2(.62, .12);
  float torch = l.r * l.r;
  vec3 light = mix(vec3(.17, .19, .34), vec3(.47, .51, .6), uDay) * mix(.45, 1., l.g);
  light += mix(vec3(.10, .12, .22), vec3(.68, .62, .5), uDay) * SUNLIT[vFace] * l.b;
  vec3 c = base * light;
  c += mix(base, vec3(dot(base, vec3(.3, .55, .15))), .45) * vec3(1., .7, .4) * torch * (1.15 - uDay * .85);
  c *= 1.22 / (1. + .3 * max(c.r, max(c.g, c.b)));
  if (vKind == ${WATER}) { float w = rnd(vec3(cell.xz, floor(uTime * 1.3 + rnd(cell) * 7.))); c *= .92 + .16 * w; c += vec3(.02, .03, .05) * w; }
  if (vKind == ${GLOW}) c = base * (.98 + .06 * sin(uTime * 2. + cell.x));
  if (vKind == ${EDGE}) c = mix(uBack, c, smoothstep(uFloor, uFloor + 20., vPos.y));
  c = mix(c, uBack, smoothstep(uFar * .62, uFar, distance(uEye, vPos)));
  color = vec4(mix(uBack, c, uFade), uSolid);
}`;

const UNIFORMS = ["uView", "uAt", "uDrop", "uLight", "uDay", "uTime", "uFade", "uSolid", "uFloor", "uNear", "uFar", "uBack", "uEye"];

export class Scene {
  // null where WebGL 2 is missing or refuses the shaders.
  static on(canvas) {
    const gl = canvas.getContext("webgl2", { antialias: true, alpha: false, powerPreference: "high-performance" });
    try {
      return gl && new Scene(gl);
    } catch (err) {
      console.error(err);
      return null;
    }
  }

  constructor(gl) {
    this.gl = gl;
    this.tiles = new Map();
    this.quadRoom = 0;
    this.floor = 0;
    const make = (type, text) => {
      const s = gl.createShader(type);
      gl.shaderSource(s, text);
      gl.compileShader(s);
      return s;
    };
    this.program = gl.createProgram();
    gl.attachShader(this.program, make(gl.VERTEX_SHADER, VERTEX));
    gl.attachShader(this.program, make(gl.FRAGMENT_SHADER, FRAGMENT));
    gl.linkProgram(this.program);
    if (!gl.getProgramParameter(this.program, gl.LINK_STATUS) && !gl.isContextLost()) throw new Error(gl.getProgramInfoLog(this.program) || "the shaders were refused");
    this.at = Object.fromEntries(UNIFORMS.map((n) => [n, gl.getUniformLocation(this.program, n)]));
    this.quads = gl.createBuffer();
    this.index(16384);
    this.figures = this.array(gl.FLOAT, FIGURE_BYTES, 12);
    this.lights = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, this.lights);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, LIGHTS, LIGHTS, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
    gl.enable(gl.DEPTH_TEST);
    gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
  }

  array(type, stride, rest) {
    const { gl } = this;
    const vao = gl.createVertexArray();
    const buffer = gl.createBuffer();
    gl.bindVertexArray(vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
    gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, this.quads);
    for (const i of [0, 1, 2]) gl.enableVertexAttribArray(i);
    gl.vertexAttribPointer(0, 3, type, false, stride, 0);
    gl.vertexAttribPointer(2, 2, gl.UNSIGNED_BYTE, false, stride, rest);
    gl.vertexAttribPointer(1, 4, gl.UNSIGNED_BYTE, true, stride, rest + 2);
    return { vao, buffer };
  }

  index(n) {
    if (n <= this.quadRoom) return;
    const { gl } = this;
    this.quadRoom = n * 2;
    const list = new Uint32Array(this.quadRoom * 6);
    for (let i = 0; i < this.quadRoom; i += 1) list.set([i * 4, i * 4 + 1, i * 4 + 2, i * 4, i * 4 + 2, i * 4 + 3], i * 6);
    gl.bindVertexArray(null);
    gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, this.quads);
    gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, list, gl.STATIC_DRAW);
  }

  // Shows a chunk, or shows it anew.
  put(land, chunk, floor) {
    const { gl } = this;
    const key = keyOf(chunk.x, chunk.z);
    const mesh = meshChunk(land, chunk, floor);
    const tile = this.tiles.get(key) ?? { x: chunk.x, z: chunk.z, fade: 0, ...this.array(gl.SHORT, QUAD_BYTES / 4, 6) };
    this.index(mesh.n);
    gl.bindBuffer(gl.ARRAY_BUFFER, tile.buffer);
    gl.bufferData(gl.ARRAY_BUFFER, mesh.data, gl.STATIC_DRAW);
    Object.assign(tile, { n: mesh.n, low: chunk.low, here: true });
    this.tiles.set(key, tile);
  }

  light(land, chunk) {
    const { gl } = this;
    const wrap = (c) => (c * 16) & (LIGHTS - 1);
    gl.bindTexture(gl.TEXTURE_2D, this.lights);
    gl.texSubImage2D(gl.TEXTURE_2D, 0, wrap(chunk.x), wrap(chunk.z), 16, 16, gl.RGBA, gl.UNSIGNED_BYTE, bakeLight(land, chunk));
  }

  // Lets a chunk sink away.
  drop(x, z) {
    const tile = this.tiles.get(keyOf(x, z));
    if (tile) tile.here = false;
  }

  remove(key) {
    const tile = this.tiles.get(key);
    this.gl.deleteVertexArray(tile.vao);
    this.gl.deleteBuffer(tile.buffer);
    this.tiles.delete(key);
  }

  clear() {
    for (const key of [...this.tiles.keys()]) this.remove(key);
  }

  // How far down the end of the loaded world is drawn: a little below most of
  // what is there.
  lowest() {
    const lows = [...this.tiles.values()].filter((t) => t.here && t.low < Infinity).map((t) => t.low);
    lows.sort((a, b) => a - b);
    return lows.length ? lows[Math.floor(lows.length / 10)] - 14 : VOID;
  }

  draw({ picture, base, cam, day, time, dt, back, figures, still }) {
    const { gl, at } = this;
    gl.viewport(0, 0, gl.drawingBufferWidth, gl.drawingBufferHeight);
    gl.clearColor(...back, 1);
    gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
    gl.useProgram(this.program);
    gl.uniformMatrix4fv(at.uView, false, picture.view);
    gl.uniform1f(at.uDay, day);
    gl.uniform1f(at.uTime, still ? 0 : (time / 1000) % 3600);
    gl.uniform1f(at.uSolid, 1);
    gl.uniform1f(at.uFloor, this.lowest());
    gl.uniform1f(at.uNear, Math.min(1, Math.max(0, 1.6 - cam.d / 110)));
    gl.uniform1f(at.uFar, cam.d * 3 + 260);
    gl.uniform3f(at.uBack, ...back);
    gl.uniform3f(at.uEye, ...picture.eye);
    gl.bindTexture(gl.TEXTURE_2D, this.lights);
    for (const [key, tile] of this.tiles) {
      tile.fade = still ? Number(tile.here) : Math.min(1, Math.max(0, tile.fade + (tile.here ? dt : -dt) / APPEAR_S));
      if (!tile.fade && !tile.here) this.remove(key);
      if (!tile.fade || !tile.n) continue;
      const f = 1 - (1 - tile.fade) ** 3;
      gl.uniform2f(at.uAt, tile.x * 16 - base.x, tile.z * 16 - base.z);
      gl.uniform1f(at.uFade, f);
      gl.uniform1f(at.uDrop, (1 - f) * DROP);
      gl.bindVertexArray(tile.vao);
      gl.drawElements(gl.TRIANGLES, tile.n * 6, gl.UNSIGNED_INT, 0);
    }
    if (!figures.n) return;
    this.index(figures.quads);
    gl.uniform2f(at.uAt, 0, 0);
    gl.uniform1f(at.uFade, 1);
    gl.uniform1f(at.uDrop, 0);
    gl.bindVertexArray(this.figures.vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, this.figures.buffer);
    gl.bufferData(gl.ARRAY_BUFFER, figures.data, gl.DYNAMIC_DRAW);
    // Whoever is inside a house, a cave or a wood shows through it.
    gl.depthFunc(gl.GREATER);
    gl.depthMask(false);
    gl.enable(gl.BLEND);
    gl.uniform1f(at.uSolid, THROUGH);
    gl.drawElements(gl.TRIANGLES, figures.quads * 6, gl.UNSIGNED_INT, 0);
    gl.depthFunc(gl.LESS);
    gl.depthMask(true);
    gl.disable(gl.BLEND);
    gl.uniform1f(at.uSolid, 1);
    gl.drawElements(gl.TRIANGLES, figures.quads * 6, gl.UNSIGNED_INT, 0);
  }
}
