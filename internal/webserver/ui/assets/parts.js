import { h, icon, levelIcon } from "./dom.js";
import { age, bytes, clock, num, pct, places, plural, shortName } from "./format.js";
import { cpuShare, heapShare, health, memoryShare } from "./state.js";
import { app, can, hrefFor, hrefOf, to, ui } from "./store.js";

export function badge(x) {
  const s = health(x);
  return s.level === "ok" ? null : h("span", { class: `badge ${s.level}` }, levelIcon(s.level), s.word);
}

// A small square per instance, filled by its players.
export function tile(x, { players = x.players, current = false, dead = false, href = hrefOf(x), attrs = {} } = {}) {
  const s = health(x);
  const word = dead ? "failed" : s.word;
  return h(
    "a",
    {
      ...attrs,
      class: `tile ${s.level}${current ? " current" : ""}${dead ? " dead" : ""}`,
      href,
      "data-key": x.name,
      "data-tip": x.name,
      "aria-current": current ? "page" : null,
      "aria-label": `${x.name}, ${players} of ${places(x)} players${word ? `, ${word}` : ""}`,
      style: { "--fill": `${pct(players, places(x))}%` },
    },
    h("span", { class: "tile-fill" })
  );
}

// The same with its name, for a handful of them.
export function card(x, current) {
  const s = health(x);
  return h(
    "a",
    {
      class: `tile named ${s.level}${current ? " current" : ""}`,
      href: hrefOf(x),
      "data-key": x.name,
      "data-tip": x.name,
      "aria-current": current ? "page" : null,
      style: { "--fill": `${pct(x.players, places(x))}%` },
    },
    h("span", { class: "tile-fill" }),
    h("span", { class: "tile-name" }, shortName(x)),
    h("span", { class: "tile-count" }, x.ready || x.players ? num(x.players) : ""),
    h("span", { class: "tile-note" }, s.level === "ok" ? `of ${places(x)}` : [levelIcon(s.level), s.word])
  );
}

// A tooltip that a screen reader gets too.
export const tip = (text) => ({ "data-tip-text": text, "aria-description": text });

export function facts(rows) {
  return h("dl", { class: "facts" }, rows.filter(([, v]) => v).map(([k, v]) => [h("dt", null, k), h("dd", null, v)]));
}

export function eventRows(list, { subject = true } = {}) {
  return h(
    "ol",
    { class: "events" },
    list.map((e) =>
      h(
        "li",
        { class: e.warning ? "warning" : null, "data-key": e.id },
        h("time", { datetime: e.timestamp }, clock(e.timestamp)),
        subject && e.subject ? h("a", { class: "mono", href: hrefFor(e.subject) }, e.subject) : null,
        h("span", null, e.warning ? icon("alert") : null, e.message || e.kind)
      )
    )
  );
}

const COLUMNS = {
  name: ["Name", (x) => x.name],
  state: ["State", (x) => ({ bad: 0, warn: 1, busy: 2, note: 3, ok: 4 })[health(x).level]],
  players: ["Players", (x) => x.players, "num"],
  tps: ["TPS", (x) => x.tps || -1, "num"],
  cpu: ["CPU", (x) => x.usage.cpuUsedMillicores, "num"],
  memory: ["Memory", (x) => x.usage.memoryUsedBytes, "num"],
  heap: ["Heap", heapShare, "num"],
  node: ["Node", (x) => x.node || ""],
  age: ["Age", (x) => x.ageSeconds, "num"],
};

export function sortBy(column) {
  if (ui.sort === column) ui.sortDir *= -1;
  else Object.assign(ui, { sort: column, sortDir: COLUMNS[column][2] ? -1 : 1 });
}

export function instanceTable(rows) {
  const get = COLUMNS[ui.sort][1];
  const sorted = [...rows].sort((a, b) => {
    const [x, y] = [get(a), get(b)];
    const order = typeof x === "string" ? x.localeCompare(y, "en", { numeric: true }) : x - y;
    return order * ui.sortDir || a.name.localeCompare(b.name, "en", { numeric: true });
  });
  const share = (p, limit, text) => h("td", { class: "num" }, h("span", { class: `share${p >= limit ? " hot" : ""}`, style: { "--p": `${p}%` } }, text));
  const head = Object.entries(COLUMNS).map(([id, [label, , cls]]) =>
    h("th", { class: cls, "aria-sort": ui.sort === id ? (ui.sortDir > 0 ? "ascending" : "descending") : null }, h("button", { type: "button", "data-act": "sort", "data-column": id }, label))
  );
  const row = (x) => {
    const measured = x.usage.podsMeasured > 0;
    return h(
      "tr",
      { "data-key": x.name, "data-href": hrefOf(x) },
      h("td", null, h("a", { class: "mono", href: hrefOf(x) }, x.name)),
      h("td", null, badge(x) || h("span", { class: "dim" }, "Ready")),
      h("td", { class: "num" }, h("b", null, x.players), h("span", { class: "dim" }, ` / ${places(x)}`)),
      h("td", { class: `num${x.tps > 0 && x.tps < 18 ? " hot" : ""}` }, x.tps ? x.tps.toFixed(1) : ""),
      share(cpuShare(x), 97, measured ? (x.usage.cpuLimitMillicores ? `${cpuShare(x)}%` : `${x.usage.cpuUsedMillicores}m`) : ""),
      share(memoryShare(x), 101, measured ? bytes(x.usage.memoryUsedBytes) : ""),
      share(heapShare(x), 90, x.heapMaxBytes ? `${heapShare(x)}%` : ""),
      h("td", null, x.node || h("span", { class: "dim" }, "none")),
      h("td", { class: "num" }, age(x.ageSeconds))
    );
  };
  return h("div", { class: "table-wrap", "data-key": "instances" }, h("table", null, h("thead", null, h("tr", null, head)), h("tbody", null, sorted.map(row))));
}

export function matchRow(m, { server = true } = {}) {
  const attributes = Object.entries(m.attributes ?? {}).map(([k, v]) => `${k}: ${v}`);
  const seated = m.players.map((p) => p.name || p.uuid);
  return h(
    "details",
    { class: "match", "data-key": m.id },
    h(
      "summary",
      null,
      h("span", { class: "mono" }, m.name),
      h("span", { class: `badge ${m.state === "Running" ? "ok" : "note"}` }, m.state),
      m.maxPlayers <= 32
        ? h("span", { class: "seats", role: "img", "aria-label": `${m.players.length} of ${m.maxPlayers} seats taken` }, Array.from({ length: m.maxPlayers }, (_, i) => h("i", { class: i < m.players.length ? "on" : null })))
        : h("span", null, `${m.players.length} of ${m.maxPlayers}`),
      server ? h("a", { class: "mono", href: to("server", m.server) }, m.server) : null,
      can("operate") ? h("button", { type: "button", "data-act": "endmatch", "data-id": m.id, "data-label": m.name, "data-count": m.players.length }, "End") : null
    ),
    h("p", null, seated.length ? seated.join(", ") : "Nobody has joined yet.", attributes.length ? h("span", { class: "dim" }, ` ${attributes.join(", ")}`) : null)
  );
}

// An instance or group that is not in the snapshot, or no longer.
export function gone(name) {
  const group = app.opened.name === name ? app.opened.group : app.events.find((e) => e.subject === name && e.group && e.group !== name)?.group;
  const back = group && hrefFor(group);
  return h(
    "div",
    { class: "gone" },
    h("h1", { class: "mono" }, name),
    h("p", null, "It is not part of this network, or no longer. It may have been retired or replaced."),
    h("div", { class: "actions" }, back ? h("a", { class: "button", href: back }, `Go to ${group}`) : null, h("a", { class: "button", href: to("network") }, "Go to the network"))
  );
}
