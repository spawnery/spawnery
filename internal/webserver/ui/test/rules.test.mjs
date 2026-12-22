import assert from "node:assert/strict";
import { test } from "node:test";

import { age, bytes, clock, cores, perTick, shortName } from "../assets/format.js";
import { aftermath, linksOf, struck } from "../assets/failure.js";
import { href, parse } from "../assets/routes.js";
import { health, issuesOf, problems, worst } from "../assets/state.js";

const usage = { podsMeasured: 1, cpuUsedMillicores: 100, cpuLimitMillicores: 1000, memoryUsedBytes: 1, memoryLimitBytes: 10, memoryRequestedBytes: 0 };
const server = (name, over = {}) => ({
  name,
  group: name.replace(/-[^-]*$/, ""),
  phase: "Ready",
  ready: true,
  registered: true,
  players: 0,
  slots: 10,
  playableSlots: 0,
  tps: 20,
  heapUsedBytes: 10,
  heapMaxBytes: 100,
  ageSeconds: 60,
  usage,
  ...over,
});
const proxy = (name, over = {}) => {
  const { phase, tps, ...rest } = server(name, { slots: 100, ...over });
  return rest;
};

test("every state has its level, and the earlier rule wins", () => {
  const all = {
    unschedulable: true,
    phase: "Failed",
    silent: true,
    retiring: true,
    ready: false,
    tps: 14.9,
    heapUsedBytes: 90,
    usage: { ...usage, cpuUsedMillicores: 970 },
    joinsClosed: true,
    held: true,
    stale: true,
  };
  const calm = server("lobby-1");
  const order = [
    ["unschedulable", "bad", "No node fits"],
    ["phase", "bad", "Failed"],
    ["silent", "warn", "No report"],
    ["retiring", "busy", "Retiring"],
    ["ready", "busy", "Starting"],
    ["tps", "bad", "14.9 TPS"],
    ["heapUsedBytes", "warn", "Heap 90%"],
    ["usage", "warn", "CPU 97%"],
    ["joinsClosed", "note", "Closed"],
    ["held", "note", "Held"],
    ["stale", "note", "Outdated"],
  ];
  const x = { ...calm, ...all };
  for (const [field, level, word] of order) {
    const got = health(x);
    assert.deepEqual([got.level, got.word], [level, word]);
    x[field] = calm[field];
  }
  assert.deepEqual(health(x), { level: "ok", word: "", say: "" });
  assert.equal(health({ ...calm, draining: true }).word, "Retiring");
});

test("an instance that is not ready says what it is doing", () => {
  const say = (x) => [health(x).level, health(x).word];
  const idle = { ready: false, registered: false };
  assert.deepEqual(say(server("lobby-1", { ...idle, phase: "Pending" })), ["busy", "Starting"]);
  assert.deepEqual(say(server("lobby-1", { ...idle, phase: "Starting", silent: true, lostReady: true })), ["warn", "No report"]);
  assert.deepEqual(say(server("lobby-1", { ...idle, phase: "Starting", lostReady: true })), ["warn", "Not ready"]);
  assert.deepEqual(say(server("lobby-1", { ...idle, phase: "Terminating", retiring: true })), ["busy", "Stopping"]);
  assert.deepEqual(say(server("lobby-1", { ...idle, phase: "Finished" })), ["busy", "Finished"]);
  assert.deepEqual(say(proxy("edge-1", idle)), ["busy", "Not ready"]);
});

test("thresholds", () => {
  const level = (over) => health(server("lobby-1", over)).level;
  assert.equal(level({ tps: 14.99 }), "bad");
  assert.equal(level({ tps: 15 }), "warn");
  assert.equal(level({ tps: 17.99 }), "warn");
  assert.equal(level({ tps: 18 }), "ok");
  assert.equal(level({ tps: 0 }), "ok", "a TPS of 0 was not reported");
  assert.equal(level({ heapUsedBytes: 89 }), "ok");
  assert.equal(level({ heapUsedBytes: 0, heapMaxBytes: 0 }), "ok");
  assert.equal(level({ usage: { ...usage, cpuUsedMillicores: 960 } }), "ok");
  assert.equal(level({ usage: { ...usage, cpuUsedMillicores: 5000, podsMeasured: 0 } }), "ok");
  assert.equal(level({ usage: { ...usage, cpuUsedMillicores: 5000, cpuLimitMillicores: 0 } }), "ok");
  assert.equal(health(proxy("edge-1")).level, "ok");
});

test("conditions are read with their own polarity", () => {
  const c = (type, status, reason = "") => ({ type, status, reason, message: `${type} ${status}` });
  assert.deepEqual(problems([c("Degraded", "False"), c("Accepted", "True"), c("Progressing", "True"), c("Voice", "Unknown")]), []);
  assert.deepEqual(problems([c("SoftwareReady", "False", "Preparing")]), []);
  assert.deepEqual(problems([c("Degraded", "True"), c("SoftwareReady", "False", "VersionUnsupported")]).map((p) => [p.level, p.type]), [["bad", "Degraded"], ["warn", "SoftwareReady"]]);
});

const network = (over) => ({
  network: { name: "main", conditions: [] },
  proxyGroups: [{ name: "edge", fallbackGroups: ["lobby"], conditions: [] }],
  serverGroups: [{ name: "lobby", kind: "Ephemeral", conditions: [] }, { name: "arena", kind: "Ephemeral", hostsMatches: true, conditions: [] }],
  proxies: [],
  servers: [],
  players: [],
  ...over,
});

test("issues come worst first and lead to their page", () => {
  const snap = network({
    servers: [server("lobby-1", { tps: 16 }), server("lobby-2", { phase: "Failed", ready: false }), server("lobby-3", { held: true })],
    proxies: [proxy("edge-1", { silent: true })],
  });
  snap.serverGroups[0].conditions.push({ type: "BackingOff", status: "True", message: "waits 40s" });
  snap.proxyGroups[0].conditions.push({ type: "RescueWindowShort", status: "True" });
  const issues = issuesOf(snap);
  assert.deepEqual(issues.map((i) => [i.level, i.page, i.name]), [
    ["bad", "server", "lobby-2"],
    ["warn", "proxygroup", "edge"],
    ["warn", "group", "lobby"],
    ["warn", "proxy", "edge-1"],
    ["warn", "server", "lobby-1"],
  ]);
  assert.equal(worst(issues), "bad");
  assert.equal(worst([]), "ok");
});

// Places each player as [proxy, server] and lets the instances count them.
function fleet(seats, { servers, proxies = [proxy("edge-1"), proxy("edge-2")], ...over }) {
  const players = seats.map(([p, s], i) => ({ uuid: `u${i}`, name: `p${i}`, proxy: p, server: s }));
  const on = (x, field) => ({ ...x, players: players.filter((p) => p[field] === x.name).length });
  return network({ players, proxies: proxies.map((x) => on(x, "proxy")), servers: servers.map((x) => on(x, "server")), ...over });
}

test("a failed proxy disconnects its players and frees their places", () => {
  const snap = fleet([["edge-1", "lobby-1"], ["edge-1", "lobby-1"], ["edge-2", "lobby-1"]], { servers: [server("lobby-1")] });
  const r = aftermath(snap, new Set(["edge-1"]));
  assert.deepEqual([r.cut.get("edge"), r.lost, r.moved, r.proxiesLeft("edge")], [2, 0, 0, 1]);
  assert.equal(r.count.get("lobby-1"), 1);
  assert.equal(r.count.get("edge-1"), 0);
  assert.equal(linksOf(r.players)("edge-2", "lobby-1"), 1);
});

test("players of a failed server spread over the emptiest fallback servers", () => {
  const snap = fleet([["edge-1", "arena-1"], ["edge-2", "arena-1"], ["edge-1", "lobby-2"]], { servers: [server("arena-1"), server("lobby-1"), server("lobby-2")] });
  const r = aftermath(snap, new Set(["arena-1"]));
  assert.deepEqual([r.cut.size, r.lost, r.moved, r.lands.get("lobby")], [0, 0, 2, 2]);
  assert.deepEqual([r.count.get("lobby-1"), r.count.get("lobby-2")], [2, 1]);
  assert.deepEqual(r.moves[0], { proxy: "edge-1", from: "arena-1", to: "lobby-1" });
  assert.equal(r.room("lobby"), 17);
});

test("a Spread group is even per proxy, not across them", () => {
  const snap = fleet([["edge-1", "arena-1"], ["edge-2", "lobby-1"], ["edge-2", "lobby-1"], ["edge-1", "lobby-2"]], { servers: [server("arena-1"), server("lobby-1"), server("lobby-2")] });
  assert.equal(aftermath(snap, new Set(["arena-1"])).moves[0].to, "lobby-1");
});

test("a Fill group takes them in the order of the agent", () => {
  const into = (counts, servers) => {
    const seats = Object.entries(counts).flatMap(([name, n]) => Array(n).fill(["edge-1", name]));
    const snap = fleet([["edge-1", "arena-1"], ...seats], { servers: [server("arena-1"), ...servers], serverGroups: [{ name: "lobby", kind: "Ephemeral", routingStrategy: "Fill", conditions: [] }] });
    return aftermath(snap, new Set(["arena-1"])).moves[0].to;
  };
  assert.equal(into({ "lobby-2": 1, "lobby-3": 2 }, [server("lobby-1"), server("lobby-2"), server("lobby-3", { slots: 2 })]), "lobby-2", "the fullest with room");
  const line = { playableSlots: 2 };
  assert.equal(into({ "lobby-1": 3, "lobby-2": 1 }, [server("lobby-1", line), server("lobby-2", line)]), "lobby-2", "below the line before above it");
  assert.equal(into({ "lobby-1": 4, "lobby-2": 3 }, [server("lobby-1", line), server("lobby-2", line)]), "lobby-2", "above the line the one with the most room");
  assert.equal(into({ "lobby-1": 3, "lobby-2": 1 }, [server("lobby-1", { stale: true }), server("lobby-2")]), "lobby-2", "a current server before an outdated one");
  assert.equal(into({}, [server("lobby-10", { number: 10 }), server("lobby-9", { number: 9 })]), "lobby-9", "the lowest number among equals");
  assert.equal(into({ "lobby-1": 5 }, [server("lobby-1", { slots: 0 })]), "lobby-1", "no slots reported is no limit");
});

test("the fill line only turns players away where the group enforces it", () => {
  const lost = (enforcePlayableSlots, over) => {
    const snap = fleet([["edge-1", "arena-1"], ["edge-1", "lobby-1"]], { servers: [server("arena-1"), server("lobby-1", over)] });
    snap.serverGroups[0].enforcePlayableSlots = enforcePlayableSlots;
    return aftermath(snap, new Set(["arena-1"])).lost;
  };
  assert.deepEqual([lost(false, { playableSlots: 1 }), lost(true, { playableSlots: 1 })], [0, 1]);
  assert.equal(lost(true, { playableSlots: 9, slots: 1 }), 1, "a line above the slots adds no room");
});

test("a full group passes players on to the next", () => {
  const snap = fleet([["edge-1", "arena-1"], ["edge-1", "lobby-1"]], {
    servers: [server("arena-1"), server("lobby-1", { slots: 1 }), server("limbo-1")],
    proxyGroups: [{ name: "edge", fallbackGroups: ["lobby", "limbo"], conditions: [] }],
  });
  assert.equal(aftermath(snap, new Set(["arena-1"])).moves[0].to, "limbo-1");
});

test("nobody lands on a full, closed, unregistered or match server", () => {
  const snap = fleet([["edge-1", "vault-1"], ["edge-1", "lobby-1"]], {
    servers: [
      server("vault-1"),
      server("lobby-1", { slots: 1 }),
      server("lobby-2", { joinsClosed: true }),
      server("lobby-3", { retiring: true, registered: false }),
      server("lobby-4", { ready: false, registered: false }),
      server("arena-1"),
    ],
    proxyGroups: [{ name: "edge", fallbackGroups: ["arena", "missing", "lobby"], conditions: [] }],
  });
  const r = aftermath(snap, new Set(["vault-1"]));
  assert.deepEqual([r.lost, r.moved], [1, 0]);
  assert.equal(r.count.get("edge-1"), 1);
});

test("a proxy and a server failing together count each player once", () => {
  const snap = fleet([["edge-1", "arena-1"], ["edge-2", "arena-1"], ["edge-1", "lobby-1"], ["edge-2", ""]], { servers: [server("arena-1"), server("lobby-1")] });
  const r = aftermath(snap, new Set(["edge-1", "arena-1"]));
  assert.deepEqual([r.cut.get("edge"), r.lost, r.moved], [2, 0, 1]);
  assert.equal(r.count.get("lobby-1"), 1);
});

test("only the proxies of the same group take a player back", () => {
  const snap = fleet([["edge-1", "lobby-1"], ["vip-1", "lobby-1"]], {
    servers: [server("lobby-1")],
    proxies: [proxy("edge-1"), proxy("edge-2", { ready: false }), proxy("vip-1"), proxy("vip-2")],
    proxyGroups: [{ name: "edge", fallbackGroups: ["lobby"], conditions: [] }, { name: "vip", fallbackGroups: ["lobby"], conditions: [] }],
  });
  const r = aftermath(snap, new Set(["edge-1", "vip-1"]));
  assert.deepEqual([...r.cut], [["edge", 1], ["vip", 1]]);
  assert.deepEqual([r.proxiesLeft("edge"), r.proxiesLeft("vip")], [0, 1]);
});

test("marks on nodes and groups strike everything there", () => {
  const snap = network({ proxies: [proxy("edge-1", { node: "a" })], servers: [server("lobby-1", { node: "b" }), server("arena-1", { node: "b" }), server("arena-2")] });
  assert.deepEqual([...struck(snap, new Set(["node:a", "group:arena"]))], ["edge-1", "arena-1", "arena-2"]);
  assert.deepEqual([...struck(snap, new Set(["one:lobby-1"]))], ["lobby-1"]);
  assert.equal(struck(snap, new Set(["node:"])).size, 0);
});

test("a server group and a proxy group of one name are marked apart", () => {
  const snap = network({ proxies: [proxy("main-a", { group: "main" })], servers: [server("main-1")] });
  assert.deepEqual([...struck(snap, new Set(["group:main"]))], ["main-1"]);
  assert.deepEqual([...struck(snap, new Set(["entry:main"]))], ["main-a"]);
});

test("routes survive a round trip, with one network or several", () => {
  for (const namespaces of [["players"], ["main", "players"]]) {
    for (const page of ["network", "topology", "matches", "players", "events"]) {
      const route = { ns: "players", page, name: "" };
      assert.deepEqual(parse(href(route), namespaces), route);
    }
    for (const name of ["lobby-1", "a/b", "100%", "zwei wörter"]) {
      for (const page of ["proxygroup", "world"]) {
        const route = { ns: "players", page, name };
        assert.deepEqual(parse(href(route), namespaces), route);
      }
    }
  }
});

test("addresses that lead nowhere show the network", () => {
  for (const hash of ["", "#", "#/", "#/nope", "#/server", "#/server/"]) assert.equal(parse(hash, ["main"]).page, "network");
  assert.deepEqual(parse("#/server/%E0%A4%A", ["main"]), { ns: null, page: "server", name: "%E0%A4%A" });
  assert.deepEqual(parse("#/server/lobby-1", ["main", "test"]), { ns: null, page: "server", name: "lobby-1" });
  assert.equal(parse("#/elsewhere/server/lobby-1", ["main"]).page, "network");
});

test("words and numbers", () => {
  assert.deepEqual([age(-1), age(59.9), age(60), age(3660), age(90000)], ["0s", "59s", "1m", "1h 1m", "1d 1h"]);
  assert.deepEqual([cores(0), cores(250), cores(995), cores(12000)], ["0.00 cores", "0.25 cores", "1.0 cores", "12.0 cores"]);
  assert.deepEqual([perTick(0.34), perTick(26.7)], ["0.3 ms per tick", "27 ms per tick"]);
  assert.deepEqual([bytes(300 * 1024 ** 2), bytes(1536 * 1024 ** 2)], ["300 MiB", "1.5 GiB"]);
  assert.deepEqual([shortName({ name: "bed-wars-3", group: "bed-wars" }), shortName({ name: "p-x", group: "p", key: "mossfox" }), shortName({ name: "odd", group: "p" })], ["3", "mossfox", "odd"]);
  const now = new Date(2026, 11, 22, 12, 0, 0);
  assert.equal(clock(new Date(2026, 11, 22, 9, 5, 1), now), "09:05:01");
  assert.equal(clock(new Date(2026, 11, 21, 9, 5, 1), now), "21 Dec 09:05");
});
