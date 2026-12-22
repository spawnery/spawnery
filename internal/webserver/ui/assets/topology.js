import { $, h, icon, levelIcon, mergeChildren } from "./dom.js";
import { aftermath, linksOf, struck } from "./failure.js";
import { num, places, plural, shortName } from "./format.js";
import { tile } from "./parts.js";
import { health } from "./state.js";
import { app, findInstance, findProxyGroup, findServer, hrefInto, hrefOf, hrefOfGroup, inGroup, linkCount, redraw, ui } from "./store.js";

const FAN = 8;
const PORT = 4;
const MAX_DOTS = 80;
const NOBODY = new Set();

const still = matchMedia("(prefers-reduced-motion: reduce)");
const stacked = matchMedia("(max-width: 900px)");

const all = () => [...app.snap.proxies, ...app.snap.servers];
const nodes = () => [...new Set(all().map((x) => x.node).filter(Boolean))].sort((a, b) => a.localeCompare(b, "en", { numeric: true }));
const fans = (members) => members.length <= FAN;

/* What if it fails? */

let cached = {};
function model() {
  if (!ui.whatif || !ui.fail.size) return { dead: NOBODY, link: linkCount, count: (x) => x.players };
  const key = [...ui.fail].sort().join();
  if (cached.snap !== app.snap || cached.key !== key) {
    const dead = struck(app.snap, ui.fail);
    const after = aftermath(app.snap, dead);
    cached = { snap: app.snap, key, model: { dead, after, link: linksOf(after.players), count: (x) => after.count.get(x.name) } };
  }
  return cached.model;
}

function outcome({ after, dead }) {
  if (!after) return null;
  const line = (level, ...text) => h("li", { class: level }, levelIcon(level), h("span", null, text));
  const lines = [];
  for (const [entry, n] of after.cut) {
    const left = after.proxiesLeft(entry);
    const address = findProxyGroup(entry)?.address;
    const where = address ? `at ${address}` : `of ${entry}`;
    const again = left ? `They can rejoin through the ${left === 1 ? "other proxy" : `${left} other proxies`} ${where}.` : `No other proxy ${where} takes players until a new one has started.`;
    const one = app.snap.proxies.filter((p) => p.group === entry && dead.has(p.name) && p.players).length === 1;
    lines.push(line("bad", h("b", null, plural(n, "player")), ` ${n === 1 ? "loses the" : "lose their"} connection because ${one ? "the proxy is" : "their proxies are"} gone. ${again}`));
  }
  if (after.lost) {
    const fallbacks = [...new Set(app.snap.proxyGroups.flatMap((g) => g.fallbackGroups))].join(" or ");
    lines.push(line("bad", h("b", null, plural(after.lost, "player")), ` ${after.lost === 1 ? "finds" : "find"} no free place${fallbacks ? ` in ${fallbacks}` : ""} and ${after.lost === 1 ? "is" : "are"} disconnected.`));
  }
  for (const [group, n] of after.lands) {
    const room = after.room(group);
    lines.push(line("ok", h("b", null, plural(n, "player")), ` ${n === 1 ? "is" : "are"} moved to ${group}, which ${room === Infinity ? "still has room" : room ? `then has room for ${num(room)} more` : "is full after that"}.`));
  }
  if (after.moved && [...ui.fail].some((f) => f.startsWith("node:"))) lines.push(line("warn", "If the node goes silent instead of closing its connections, those players are disconnected as well."));
  if (!lines.length) lines.push(line("ok", "No player would notice."));
  return h("ul", { class: "topo-outcome", "aria-live": "polite", "data-key": "outcome" }, lines);
}

export function toggleFailure(target) {
  const f = focusAt(target);
  if (!f) return;
  const mark = `${f.kind}:${f.name}`;
  const before = model().dead;
  if (!ui.fail.delete(mark)) ui.fail.add(mark);
  dots.length = 0;
  redraw();
  launch((model().after?.moves ?? []).filter((m) => !before.has(m.from)));
}

export function setWhatIf(on) {
  ui.whatif = on;
  ui.fail.clear();
  ui.node = "";
  hover = null;
  dots.length = 0;
}

// In the failure view a tooltip has to agree with the drawing, not with now.
export function afterwards(name) {
  const m = model();
  const x = m.after && findInstance(name);
  if (!x) return null;
  return m.dead.has(name) ? `${name} has failed` : `${name}: ${num(m.count(x))} of ${plural(places(x), "player")} afterwards, ${num(x.players)} now`;
}

/* The page */

function scale() {
  const m = model();
  const shown = app.snap.serverGroups.map((g) => inGroup(g.name)).filter(fans).flat();
  const fullest = Math.max(1, ...shown.map((s) => Math.max(s.players, m.count(s))));
  return Math.min(24 / fullest, 280 / Math.max(1, app.snap.totals.players), 0.6);
}

const level = (x) => (model().dead.has(x.name) ? "dead" : health(x).level);
const marked = (x) => model().dead.has(x.name);
const pick = (on) => (ui.whatif ? { role: "button", "aria-pressed": String(on) } : {});

function state(x) {
  if (marked(x)) return h("span", { class: "topo-state bad" }, icon("alert"), "Failed");
  const s = health(x);
  return s.word ? h("span", { class: `topo-state ${s.level}` }, levelIcon(s.level), s.word) : null;
}

function amount(x) {
  const n = model().count(x);
  const more = n - x.players;
  return h("b", null, ui.whatif && more > 0 ? h("i", null, `+${num(more)}`) : null, x.ready || x.players ? num(n) : "");
}

function serverRow(s) {
  const short = shortName(s);
  return h(
    "a",
    { class: `topo-server ${level(s)}`, href: hrefInto(s), "data-key": s.name, "data-at": `x:${s.name}`, "data-tip": s.name, ...pick(marked(s)) },
    h("span", { class: "topo-name" }, /^\d+$/.test(short) ? s.name : short),
    amount(s),
    state(s) || h("span", { class: "topo-on" }, s.node)
  );
}

function cluster(g, members) {
  const m = model();
  const isLoud = (s) => ["bad", "warn"].includes(health(s).level);
  return h(
    "div",
    { class: "topo-cluster", "data-at": `c:${g.name}` },
    members.filter(isLoud).map(serverRow),
    h("div", { class: "tiles", "data-key": "tiles" }, members.filter((s) => !isLoud(s)).map((s) => tile(s, { players: m.count(s), dead: marked(s), href: hrefInto(s), attrs: pick(marked(s)) })))
  );
}

export function topologyPage() {
  const { proxyGroups, proxies, serverGroups } = app.snap;
  const m = model();
  const k = scale();
  const tall = (...players) => ({ "min-height": `${Math.round(Math.max(50, Math.max(...players) * k + 14))}px` });
  return [
    h(
      "header",
      { class: "topo-head" },
      h("h1", null, ui.whatif ? "What if this fails?" : "How players reach the servers"),
      h(
        "div",
        { class: "topo-nodes", role: "group", "aria-label": ui.whatif ? "Fail a node" : "Show what runs on a node" },
        h("span", { class: "dim" }, ui.whatif ? "Fail a node" : "Runs on"),
        nodes().map((n) => h("button", { type: "button", "data-key": n, "data-act": "node", "data-node": n, "aria-pressed": String(ui.whatif ? ui.fail.has(`node:${n}`) : ui.node === n) }, n))
      ),
      h("p", { class: "topo-say", id: "topo-say", "data-keep": "say" }),
      h("button", { type: "button", class: "topo-whatif", "data-act": "whatif" }, ui.whatif ? "Back to live" : "What if it fails?")
    ),
    outcome(m),
    h(
      "div",
      { class: `topo${ui.whatif ? " whatif" : ""}`, id: "topo", "data-key": "topo" },
      h("svg", { class: "topo-lines", id: "topo-lines", "aria-hidden": "true", "data-keep": "lines" }),
      h("svg", { class: "topo-lines", id: "topo-dots", "aria-hidden": "true", "data-keep": "dots" }),
      h(
        "div",
        { class: "topo-col entries" },
        proxyGroups.map((g) =>
          h(
            "a",
            { class: "topo-card entry", href: hrefOfGroup(g), "data-key": g.name, "data-at": `e:${g.name}`, "data-entry": g.name, style: tall(g.connectedPlayers), ...pick(ui.fail.has(`entry:${g.name}`)) },
            h("span", { class: "topo-name" }, g.name),
            h("span", { class: "dim" }, (g.address || "no address yet").split(/(?=:)/).map((part, i) => [i ? h("wbr") : null, part]))
          )
        )
      ),
      h(
        "div",
        { class: "topo-col proxies" },
        proxies.length
          ? proxies.map((p) =>
              h(
                "a",
                { class: `topo-card ${level(p)}`, href: hrefOf(p), "data-key": p.name, "data-at": `x:${p.name}`, "data-tip": p.name, style: tall(p.players), ...pick(marked(p)) },
                h("span", { class: "topo-name" }, shortName(p)),
                amount(p),
                state(p) || h("span", { class: "topo-on" }, p.node)
              )
            )
          : h("p", { class: "empty" }, "No proxy is running")
      ),
      h(
        "div",
        { class: "topo-groups" },
        serverGroups.map((g) => {
          const members = inGroup(g.name);
          const here = members.reduce((n, s) => n + m.count(s), 0);
          return h(
            "div",
            { class: "topo-row", "data-key": g.name },
            h(
              "a",
              { class: "topo-card", href: hrefOfGroup(g), "data-at": `g:${g.name}`, "data-lane": g.name, style: tall(g.onlinePlayers, here), ...pick(ui.fail.has(`group:${g.name}`)) },
              h("span", { class: "topo-name" }, g.name),
              h("b", null, num(here)),
              h("span", { class: "topo-on" }, proxyGroups.some((p) => p.fallbackGroups.includes(g.name)) ? "Players land here" : plural(members.length, "server"))
            ),
            members.length ? (fans(members) ? h("div", { class: "topo-fan" }, members.map(serverRow)) : cluster(g, members)) : h("p", { class: "empty" }, "No server is running")
          );
        })
      )
    ),
  ];
}

/* Pointing at things */

let hover = null;
const same = (a, b) => a?.kind === b?.kind && a?.name === b?.name;

export function focusAt(target) {
  const at = (sel) => target.closest?.(sel);
  if (at("[data-node]")) return { kind: "node", name: at("[data-node]").dataset.node };
  if (!at("#topo")) return null;
  if (at("[data-tip]")) return { kind: "one", name: at("[data-tip]").dataset.tip };
  if (at("[data-lane]")) return { kind: "group", name: at("[data-lane]").dataset.lane };
  if (at("[data-entry]")) return { kind: "entry", name: at("[data-entry]").dataset.entry };
  return null;
}

export function pointAt(target) {
  const next = ui.whatif || !$("topo") ? null : focusAt(target);
  if (same(next, hover)) return;
  hover = next;
  drawTopology();
}

const matcher = (f) => (p, s) => {
  if (f.kind === "one") return p.name === f.name || s.name === f.name;
  if (f.kind === "group") return s.group === f.name;
  if (f.kind === "entry") return p.group === f.name;
  return p.node === f.name || s.node === f.name;
};

function listed(rows, word) {
  const some = rows.filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1]);
  const shown = some.slice(0, 5).map(([name, n]) => `${num(n)} ${word} ${name}`);
  return shown.length ? `: ${shown.join(", ")}${some.length > 5 ? ` and ${some.length - 5} more` : ""}.` : ".";
}

function say(f, hits) {
  const { proxies, servers, serverGroups, totals } = app.snap;
  if (ui.whatif) return ["Click a node, proxy, group or server to see where its players end up. Nothing is really stopped. Join permissions are not taken into account."];
  if (!f) return [stacked.matches ? "Tap a node to see what runs on it." : "Thicker lines carry more players, dots are players on the move. Point at anything to follow it."];
  const into = (test) => serverGroups.map((g) => [g.name, proxies.filter(test).reduce((n, p) => n + inGroup(g.name).reduce((sum, s) => sum + linkCount(p.name, s.name), 0), 0)]);
  const through = (test) => proxies.map((p) => [p.name, servers.filter(test).reduce((n, s) => n + linkCount(p.name, s.name), 0)]);
  const name = h("b", { class: "mono" }, f.name);
  if (f.kind === "node") {
    const on = (list) => list.filter((x) => x.node === f.name).length;
    const what = [on(proxies) && plural(on(proxies), "proxy", "proxies"), on(servers) && plural(on(servers), "server")].filter(Boolean).join(" and ") || "nothing";
    return [name, ` runs ${what}. ${num(hits)} of ${plural(totals.players, "player")} depend on it.`];
  }
  if (f.kind === "group") return [name, ` has ${plural(hits, "player")}`, listed(through((s) => s.group === f.name), "through")];
  if (f.kind === "entry") return [name, ` takes in ${plural(hits, "player")}`, listed(into((p) => p.group === f.name), "in")];
  if (proxies.some((p) => p.name === f.name)) return [name, ` carries ${plural(hits, "player")}`, listed(into((p) => p.name === f.name), "to")];
  return [name, ` has ${plural(hits, "player")}`, listed(through((s) => s.name === f.name), "through")];
}

/* Lines */

let wires = new Map();

export function drawTopology() {
  const topo = $("topo");
  if (!topo) {
    hover = null;
    return;
  }
  const svg = $("topo-lines");
  const { proxyGroups, proxies, serverGroups, servers } = app.snap;
  const m = model();
  const k = scale();
  const focus = ui.whatif ? null : hover || (ui.node ? { kind: "node", name: ui.node } : null);
  const match = focus ? matcher(focus) : () => false;
  const box = topo.getBoundingClientRect();
  const spots = new Map([...topo.querySelectorAll("[data-at]")].map((n) => [n.dataset.at, n]));

  const flow = (ps, ss) => {
    let n = 0;
    let hot = 0;
    for (const p of ps) {
      for (const s of ss) {
        const v = m.link(p.name, s.name);
        n += v;
        if (v && match(p, s)) hot += v;
      }
    }
    return { n, hot };
  };

  const lines = [];
  const link = (from, dest, f, always) => {
    if (spots.has(from) && spots.has(dest) && (f.n || always)) lines.push({ from, to: dest, ...f });
  };
  for (const p of proxies) link(`e:${p.group}`, `x:${p.name}`, flow([p], servers), true);
  for (const p of proxies) {
    for (const g of serverGroups) link(`x:${p.name}`, `g:${g.name}`, flow([p], inGroup(g.name)));
  }
  for (const g of serverGroups) {
    const members = inGroup(g.name);
    if (fans(members)) for (const s of members) link(`g:${g.name}`, `x:${s.name}`, flow(proxies, [s]), true);
    else link(`g:${g.name}`, `c:${g.name}`, flow(proxies, members), true);
  }

  const lit = new Set();
  if (focus?.kind === "node") {
    for (const x of all()) if (x.node === focus.name) lit.add(`x:${x.name}`);
  } else if (focus) {
    for (const l of lines) if (l.hot) lit.add(l.from).add(l.to);
    for (const s of servers) if (flow(proxies, [s]).hot) lit.add(`x:${s.name}`);
    if (focus.kind === "one") lit.add(`x:${focus.name}`);
    if (focus.kind === "group") for (const s of inGroup(focus.name)) lit.add(`x:${s.name}`);
  }
  topo.toggleAttribute("data-hot", Boolean(focus));
  for (const [id, n] of spots) n.toggleAttribute("data-hot", lit.has(id));
  for (const t of topo.querySelectorAll(".tile")) t.toggleAttribute("data-hot", lit.has(`x:${t.dataset.tip}`));
  $("topo-say").replaceChildren(...say(focus, flow(proxies, servers).hot));

  wires = new Map();
  if (stacked.matches) {
    svg.replaceChildren();
    return;
  }
  for (const layer of [svg, $("topo-dots")]) layer.setAttribute("viewBox", `0 0 ${box.width} ${box.height}`);

  const ports = new Map();
  const width = (n) => (n ? Math.max(1.5, n * k) : 0);
  const port = (id, side) => {
    const key = `${id}|${side}`;
    if (!ports.has(key)) {
      const r = spots.get(id).getBoundingClientRect();
      const total = lines.filter((l) => l[side] === id).reduce((n, l) => n + width(l.n), 0);
      const mid = r.top - box.top + r.height / 2;
      ports.set(key, { x: side === "from" ? r.right - box.left : r.left - box.left - PORT, y: mid - total / 2, top: mid - total / 2, mid, total });
    }
    return ports.get(key);
  };
  const band = (a, b, w) => {
    const x0 = a.x + PORT;
    const mx = (x0 + b.x) / 2;
    return `M${x0} ${a.y}C${mx} ${a.y} ${mx} ${b.y} ${b.x} ${b.y}V${b.y + w}C${mx} ${b.y + w} ${mx} ${a.y + w} ${x0} ${a.y + w}Z`;
  };

  const levels = new Map(all().map((x) => [`x:${x.name}`, level(x)]));
  const base = [];
  const over = [];
  const sums = new Map();
  for (const l of lines) {
    const a = port(l.from, "from");
    const b = port(l.to, "to");
    const key = `${l.from}>${l.to}`;
    const tone = levels.get(l.to) || "";
    const w = width(l.n);
    wires.set(key, l.n ? [a.x + PORT, a.y + w / 2, b.x, b.y + w / 2] : [a.x + PORT, a.mid, b.x, b.mid]);
    if (!l.n) {
      const mx = (a.x + b.x) / 2;
      base.push(h("path", { "data-key": key, class: `idle ${tone}`, d: `M${a.x + PORT} ${a.mid}C${mx} ${a.mid} ${mx} ${b.mid} ${b.x + PORT} ${b.mid}` }));
      continue;
    }
    base.push(h("path", { "data-key": key, class: `band ${tone}`, d: band(a, b, w) }));
    if (l.hot) {
      const hw = Math.min(w, width(l.hot));
      over.push(h("path", { "data-key": `hot ${key}`, class: `band hot ${tone}`, d: band(a, b, hw) }));
      const sum = sums.get(l.to) || { n: 0, x: b.x, from: b.y };
      sums.set(l.to, { ...sum, n: sum.n + l.hot, to: b.y + hw });
    }
    a.y += w;
    b.y += w;
  }
  for (const [id, s] of sums) over.push(h("text", { "data-key": `n ${id}`, x: s.x - 8, y: (s.from + s.to) / 2 + 4.5 }, num(s.n)));
  const bars = [...ports].filter(([, p]) => p.total).map(([key, p]) => h("rect", { "data-key": key, class: `port ${levels.get(key.split("|")[0]) || ""}`, x: p.x, y: p.top - 1, width: PORT, height: p.total + 2, rx: 2 }));
  mergeChildren(svg, h("g", null, h("g", { "data-key": "base" }, base), h("g", { "data-key": "over" }, over), h("g", { "data-key": "ports" }, bars)));
}

/* Players on the move */

const dots = [];
let frame = 0;

// before is the previous snapshot of the same network, or null.
export function showMoves(before, snap) {
  if (!before || !$("topo") || ui.whatif || document.hidden) return;
  const was = new Map(before.players.map((p) => [p.uuid, p]));
  const moves = [];
  for (const p of snap.players) {
    const old = was.get(p.uuid);
    if (!old || old.proxy !== p.proxy) moves.push({ proxy: p.proxy, to: p.server });
    else if (old.server !== p.server) moves.push({ proxy: p.proxy, from: old.server, to: p.server });
  }
  launch(moves);
}

function legs({ proxy, from, to: dest }) {
  const p = app.snap.proxies.find((x) => x.name === proxy);
  const b = findServer(dest);
  if (!p || !b) return null;
  const last = (s) => (fans(inGroup(s.group)) ? `x:${s.name}` : `c:${s.group}`);
  const a = findServer(from);
  const out = [];
  if (a) {
    out.push([`g:${a.group}`, last(a), true]);
    if (a.group !== b.group) out.push([`x:${proxy}`, `g:${a.group}`, true]);
  } else {
    out.push([`e:${p.group}`, `x:${proxy}`]);
  }
  if (!a || a.group !== b.group) out.push([`x:${proxy}`, `g:${b.group}`]);
  out.push([`g:${b.group}`, last(b)]);
  return out;
}

function wire([from, dest, back]) {
  const key = `${from}>${dest}`;
  if (!wires.has(key)) {
    const topo = $("topo");
    const spot = (id) => topo.querySelector(`[data-at="${CSS.escape(id)}"]`)?.getBoundingClientRect();
    const [a, b] = [spot(from), spot(dest)];
    if (!a || !b) return null;
    const box = topo.getBoundingClientRect();
    wires.set(key, [a.right - box.left + PORT, a.top - box.top + a.height / 2, b.left - box.left - PORT, b.top - box.top + b.height / 2]);
  }
  const w = wires.get(key);
  return back ? [w[2], w[3], w[0], w[1]] : w;
}

// The same curve as the bands. Between two lines a dot passes behind the card.
function place(d, t) {
  const path = d.legs.map(wire);
  if (path.some((w) => !w)) return null;
  const stops = [];
  path.forEach((w, i) => {
    if (i) {
      const p = path[i - 1];
      stops.push({ len: Math.hypot(w[0] - p[2], w[1] - p[3]) * 0.5, at: (u) => [p[2] + (w[0] - p[2]) * u, p[3] + (w[1] - p[3]) * u] });
    }
    stops.push({ len: Math.hypot(w[2] - w[0], w[3] - w[1]), at: (u) => [w[0] + (w[2] - w[0]) * (1.5 * u * (1 - u) + u ** 3), w[1] + (w[3] - w[1]) * (3 * u * u - 2 * u ** 3)] });
  });
  let left = t * stops.reduce((n, s) => n + s.len, 0);
  for (const s of stops) {
    if (left <= s.len) return s.at(s.len ? left / s.len : 1);
    left -= s.len;
  }
  return stops[stops.length - 1].at(1);
}

function launch(moves) {
  if (still.matches || stacked.matches || !moves.length) return;
  const room = MAX_DOTS - dots.length;
  if (room <= 0) return;
  const step = Math.max(1, moves.length / room);
  const gap = Math.min(110, 1700 / moves.length);
  for (let i = 0; i < moves.length && dots.length < MAX_DOTS; i += step) {
    const move = moves[Math.floor(i)];
    const way = legs(move);
    if (way) dots.push({ to: move.to, legs: way, start: performance.now() + (i / step) * gap, took: way.length > 2 ? 1900 : 1200 });
  }
  if (!frame) frame = requestAnimationFrame(fly);
}

function fly(time) {
  frame = 0;
  const layer = $("topo-dots");
  if (!layer) {
    dots.length = 0;
    return;
  }
  const shown = [];
  for (let i = dots.length - 1; i >= 0; i -= 1) {
    const d = dots[i];
    const raw = (time - d.start) / d.took;
    if (raw >= 1) {
      dots.splice(i, 1);
      document.querySelector(`#topo [data-tip="${CSS.escape(d.to)}"]`)?.animate([{ filter: "brightness(1.7)" }, { filter: "none" }], 500);
      continue;
    }
    if (raw < 0) continue;
    const at = place(d, raw < 0.5 ? 2 * raw * raw : 1 - (2 - 2 * raw) ** 2 / 2);
    if (at) shown.push(at);
  }
  while (layer.childNodes.length > shown.length) layer.lastChild.remove();
  while (layer.childNodes.length < shown.length) layer.append(h("circle", { r: 3.5 }));
  shown.forEach(([x, y], i) => {
    layer.childNodes[i].setAttribute("cx", x.toFixed(1));
    layer.childNodes[i].setAttribute("cy", y.toFixed(1));
  });
  if (dots.length) frame = requestAnimationFrame(fly);
}
