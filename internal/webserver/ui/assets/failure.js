import { places } from "./format.js";

// marks are "node:<name>", "group:<name>" and "one:<name>".
export function struck(snap, marks) {
  const hit = (x) => marks.has(`node:${x.node}`) || marks.has(`group:${x.group}`) || marks.has(`one:${x.name}`);
  return new Set([...snap.proxies, ...snap.servers].filter(hit).map((x) => x.name));
}

// Where players end up when `dead` stops, by the rules of the velocity agent's
// Rescue and Router. A join permission may refuse a player whom this moves.
export function aftermath(snap, dead) {
  const servers = new Map(snap.servers.map((s) => [s.name, s]));
  const proxies = new Map(snap.proxies.map((p) => [p.name, p]));
  const groups = new Map(snap.serverGroups.map((g) => [g.name, g]));
  const count = new Map([...snap.proxies, ...snap.servers].map((x) => [x.name, dead.has(x.name) ? 0 : x.players]));
  const add = (name, n) => count.has(name) && !dead.has(name) && count.set(name, Math.max(0, count.get(name) + n));
  const after = { count, cut: 0, lost: 0, moved: 0, lands: new Map(), moves: [], players: [] };

  const homeless = [];
  for (const p of snap.players) {
    if (dead.has(p.proxy)) {
      after.cut += 1;
      add(p.server, -1);
    } else if (dead.has(p.server)) {
      homeless.push(p);
    } else {
      after.players.push(p);
    }
  }

  const open = (name) =>
    snap.servers.filter((s) => s.group === name && s.ready && !s.retiring && !s.draining && !s.joinsClosed && !dead.has(s.name) && count.get(s.name) < places(s));
  const pick = (name) => {
    const fill = groups.get(name)?.routingStrategy === "Fill" ? -1 : 1;
    return open(name).sort((a, b) => fill * (count.get(a.name) - count.get(b.name)) || a.name.localeCompare(b.name))[0];
  };
  for (const p of homeless) {
    const entry = snap.proxyGroups.find((g) => g.name === proxies.get(p.proxy)?.group) ?? snap.proxyGroups[0];
    const to = (entry?.fallbackGroups ?? [])
      .filter((name) => !groups.get(name)?.hostsMatches)
      .map(pick)
      .find(Boolean);
    if (!to) {
      after.lost += 1;
      add(p.proxy, -1);
      continue;
    }
    add(to.name, 1);
    after.moved += 1;
    after.lands.set(to.group, (after.lands.get(to.group) ?? 0) + 1);
    after.moves.push({ proxy: p.proxy, from: p.server, to: to.name });
    after.players.push({ ...p, server: to.name });
  }

  const left = snap.proxies.filter((p) => p.ready && !p.draining && !p.retiring && !dead.has(p.name));
  after.proxiesLeft = left.length;
  after.rejoin = left.reduce((n, p) => n + Math.max(0, p.slots - count.get(p.name)), 0);
  after.room = (name) => open(name).reduce((n, s) => n + places(s) - count.get(s.name), 0);
  return after;
}

export function linksOf(players) {
  const links = new Map();
  for (const p of players) {
    if (!p.proxy || !p.server) continue;
    const row = links.get(p.proxy) ?? links.set(p.proxy, new Map()).get(p.proxy);
    row.set(p.server, (row.get(p.server) ?? 0) + 1);
  }
  return (proxy, server) => links.get(proxy)?.get(server) ?? 0;
}
