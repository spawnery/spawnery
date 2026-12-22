// marks are "node:<name>", "group:<server group>", "entry:<proxy group>" and
// "one:<name>".
export function struck(snap, marks) {
  const hit = (kind) => (x) => marks.has(`node:${x.node}`) || marks.has(`${kind}:${x.group}`) || marks.has(`one:${x.name}`);
  return new Set([...snap.proxies.filter(hit("entry")), ...snap.servers.filter(hit("group"))].map((x) => x.name));
}

const byName = (a, b) => (a.name < b.name ? -1 : 1);

// The order of the velocity agent's Fill.kt: a current server before an
// outdated one, the fullest below its line, then the one with the most free
// places.
function byFill(count) {
  const line = (s) => (s.slots ? s.playableSlots || s.slots : Infinity);
  const free = (s) => (s.slots ? s.slots - count(s) : Infinity);
  const number = (s) => s.number || Number.MAX_SAFE_INTEGER;
  return (a, b) => {
    if (Boolean(a.stale) !== Boolean(b.stale)) return a.stale ? 1 : -1;
    const [x, y] = [count(a) < line(a), count(b) < line(b)];
    if (x !== y) return x ? -1 : 1;
    if (x && count(a) !== count(b)) return count(b) - count(a);
    if (!x && free(a) !== free(b)) return free(b) - free(a);
    return number(a) - number(b) || byName(a, b);
  };
}

// Where players end up when `dead` stops, by the rules of the velocity agent's
// Rescue and Router. A join permission may refuse a player whom this moves.
export function aftermath(snap, dead) {
  const proxies = new Map(snap.proxies.map((p) => [p.name, p]));
  const groups = new Map(snap.serverGroups.map((g) => [g.name, g]));
  const count = new Map([...snap.proxies, ...snap.servers].map((x) => [x.name, dead.has(x.name) ? 0 : x.players]));
  const add = (name, n) => count.has(name) && !dead.has(name) && count.set(name, Math.max(0, count.get(name) + n));
  // cut is how many lose their connection, per proxy group.
  const after = { count, cut: new Map(), lost: 0, moved: 0, lands: new Map(), moves: [], players: [] };

  const homeless = [];
  for (const p of snap.players) {
    if (dead.has(p.proxy)) {
      const entry = proxies.get(p.proxy).group;
      after.cut.set(entry, (after.cut.get(entry) ?? 0) + 1);
      add(p.server, -1);
    } else if (dead.has(p.server)) {
      homeless.push(p);
    } else {
      after.players.push(p);
    }
  }

  // The proxy may choose a full server. That one refuses the player, and the
  // rescue goes on to the next.
  const limit = (s) => Math.min((groups.get(s.group)?.enforcePlayableSlots && s.playableSlots) || Infinity, s.slots || Infinity);
  const open = (name) => snap.servers.filter((s) => s.group === name && s.registered && !s.joinsClosed && !dead.has(s.name) && count.get(s.name) < limit(s));
  // A Spread group is even per proxy: each goes by the players it has there.
  const own = new Map();
  const seat = (p) => own.set(`${p.proxy}/${p.server}`, (own.get(`${p.proxy}/${p.server}`) ?? 0) + 1);
  after.players.forEach(seat);
  const bySpread = (proxy) => (a, b) => (own.get(`${proxy}/${a.name}`) ?? 0) - (own.get(`${proxy}/${b.name}`) ?? 0) || byName(a, b);
  const fill = byFill((s) => count.get(s.name));

  for (const p of homeless) {
    const entry = snap.proxyGroups.find((g) => g.name === proxies.get(p.proxy)?.group) ?? snap.proxyGroups[0];
    const to = (entry?.fallbackGroups ?? [])
      .filter((name) => !groups.get(name)?.hostsMatches)
      .map((name) => open(name).sort(groups.get(name)?.routingStrategy === "Fill" ? fill : bySpread(p.proxy))[0])
      .find(Boolean);
    if (!to) {
      after.lost += 1;
      add(p.proxy, -1);
      continue;
    }
    const seated = { ...p, server: to.name };
    seat(seated);
    add(to.name, 1);
    after.moved += 1;
    after.lands.set(to.group, (after.lands.get(to.group) ?? 0) + 1);
    after.moves.push({ proxy: p.proxy, from: p.server, to: to.name });
    after.players.push(seated);
  }

  after.proxiesLeft = (entry) => snap.proxies.filter((p) => p.group === entry && p.ready && !p.draining && !p.retiring && !dead.has(p.name)).length;
  after.room = (name) => open(name).reduce((n, s) => n + limit(s) - count.get(s.name), 0);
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
