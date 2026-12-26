import assert from "node:assert/strict";
import { afterEach, beforeEach, mock, test } from "node:test";

import { WorldStream } from "../assets/world/stream.js";

const AREA = { world: "minecraft:overworld", x: 0, z: 0, radius: 8 };
const settle = async () => {
  for (let i = 0; i < 20; i += 1) await Promise.resolve();
};

let sources;
let posts;
let answer;
let seen;
let told;
let stream;

class FakeSource {
  static CLOSED = 2;
  readyState = 1;
  listeners = {};
  constructor(url) {
    this.url = url;
    sources.push(this);
  }
  addEventListener(name, fn) {
    this.listeners[name] = fn;
  }
  close() {
    this.readyState = 2;
  }
  say(name, data = {}) {
    this.listeners[name]({ data: JSON.stringify(data) });
  }
}

const reply = (status, body) => ({ ok: status < 400, status, headers: new Headers({ "Content-Type": "application/json" }), json: async () => body });

beforeEach(() => {
  mock.timers.enable({ apis: ["setTimeout"] });
  [sources, posts, told] = [[], [], []];
  answer = () => reply(204);
  globalThis.EventSource = FakeSource;
  globalThis.document = { hidden: false, addEventListener: (_, fn) => (seen = fn), removeEventListener() {} };
  globalThis.fetch = async (url, init) => {
    if (init.method === "POST") posts.push(JSON.parse(init.body));
    return answer(url, init);
  };
  const on = Object.fromEntries(["view", "info", "chunks", "players", "state", "broken"].map((name) => [name, (value) => told.push([name, value])]));
  stream = new WorldStream("minecraft", "lobby-1", on);
});
afterEach(() => mock.timers.reset());

const last = () => sources.at(-1);
async function opened() {
  stream.open(AREA);
  last().say("view", { view: "v1" });
  await settle();
}
async function pass(ms) {
  await settle();
  mock.timers.tick(ms);
  await settle();
}

test("a view that was never opened asks for nothing when the tab comes back", () => {
  seen();
  assert.equal(sources.length, 0);
});

test("the same area is asked for once, and again after another world was entered", async () => {
  await opened();
  stream.look(AREA);
  assert.equal(posts.length, 0);
  stream.renew();
  stream.look(AREA);
  await pass(250);
  assert.deepEqual(posts, [{ view: "v1", ...AREA, fresh: true }]);
  stream.look(AREA);
  assert.equal(posts.length, 1);
});

test("a move that failed is made again, and still asks for everything", async () => {
  await opened();
  answer = () => reply(500, { error: "no" });
  stream.renew();
  stream.look(AREA);
  await pass(250);
  answer = () => reply(204);
  stream.look(AREA);
  await pass(250);
  assert.deepEqual(posts.map((p) => p.fresh), [true, true]);
  stream.look(AREA);
  assert.equal(posts.length, 2);
});

test("a break is mended by itself with what is wanted now", async () => {
  await opened();
  stream.look({ ...AREA, x: 40 });
  last().readyState = 0;
  last().say("error");
  await settle();
  assert.deepEqual(told.at(-1), ["broken", ""]);
  await pass(1000);
  assert.equal(sources.length, 2);
  assert.match(last().url, /x=40/);
});

test("a refusal is told and not asked again", async () => {
  await opened();
  answer = () => reply(429, { error: "too many world views are open" });
  last().readyState = FakeSource.CLOSED;
  last().say("error");
  await settle();
  assert.deepEqual(told.at(-1), ["broken", "too many world views are open"]);
  await pass(60_000);
  assert.equal(sources.length, 1);
});

test("a lost server is told and not asked again", async () => {
  await opened();
  last().say("lost");
  assert.deepEqual(told.at(-1), ["broken", "The server no longer answers."]);
  await pass(60_000);
  assert.equal(sources.length, 1);
});

test("a hidden tab lets go of the server and takes it up again", async () => {
  await opened();
  document.hidden = true;
  seen();
  await pass(30_000);
  assert.equal(last().readyState, 2);
  document.hidden = false;
  seen();
  assert.equal(sources.length, 2);
});
