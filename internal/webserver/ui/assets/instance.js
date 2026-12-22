import { spark } from "./charts.js";
import { consoleFor } from "./console.js";
import { h, icon, levelIcon } from "./dom.js";
import { age, bytes, cores, num, perTick, places, plural, sentence } from "./format.js";
import { card, eventRows, facts, matchRow, tile, tip } from "./parts.js";
import { cpuShare, health, heapShare, isProxy } from "./state.js";
import { app, can, canEnter, findServerGroup, hrefOf, hrefOfGroup, inGroup, linkCount, proxiesIn, to } from "./store.js";
import { pictureFrom } from "./world/view.js";

function vital(id, label, value, note, series, { tone = "machine", alert = false, ...scale }) {
  return h(
    "div",
    { class: `vital ${tone}${alert ? " alert" : ""}`, "data-key": id },
    h("div", { class: "vital-head" }, h("span", null, label), h("b", null, value), h("span", { class: "dim" }, note)),
    spark(`vital/${id}`, label, series, scale)
  );
}

function vitals(x) {
  const history = app.instanceHistory.name === x.name ? app.instanceHistory.data : null;
  const series = (name) => history?.[name] ?? [];
  const step = history?.stepSeconds ?? 15;
  const u = x.usage;
  const cap = places(x);
  const measured = u.podsMeasured > 0;
  const of = (limit, fmt) => (limit ? `of ${fmt(limit)}` : "no limit");
  return h(
    "section",
    { class: "vitals", "aria-label": "Load" },
    vital("players", "Players", num(x.players), `of ${num(cap)}`, series("players"), { step, tone: "people", max: cap > 200 ? 0 : cap, fmt: (v) => plural(v, "player") }),
    isProxy(x) ? null : vital("tps", "TPS", x.tps ? x.tps.toFixed(1) : "none", x.mspt ? perTick(x.mspt) : "not reported", series("tps"), { step, max: 20, alert: x.tps > 0 && x.tps < 18, fmt: (v) => `${v.toFixed(1)} TPS` }),
    vital("cpu", "CPU", measured ? cores(u.cpuUsedMillicores) : "none", measured ? of(u.cpuLimitMillicores, (m) => m / 1000) : "not measured", series("cpuMillicores"), { step, max: u.cpuLimitMillicores, alert: cpuShare(x) >= 97, fmt: cores }),
    vital("memory", "Memory", measured ? bytes(u.memoryUsedBytes) : "none", measured ? of(u.memoryLimitBytes, bytes) : "not measured", series("memoryBytes"), { step, max: u.memoryLimitBytes, fmt: bytes }),
    vital("heap", "Heap", x.heapMaxBytes ? bytes(x.heapUsedBytes) : "none", x.heapMaxBytes ? of(x.heapMaxBytes, bytes) : "not reported", series("heapBytes"), { step, max: x.heapMaxBytes, alert: heapShare(x) >= 90, fmt: bytes }),
    h("div", { class: "vital-axis dim" }, h("span", null, "15 min ago"), h("span", null, "now"))
  );
}

function statusLine(x) {
  const s = health(x);
  const where = x.node ? `Up for ${age(x.ageSeconds)} on ${x.node}.` : `Waiting for ${age(x.ageSeconds)}.`;
  return h("p", { class: `status ${s.level}` }, levelIcon(s.level), s.say ? `${sentence(`it ${s.say}`)} ${where}` : `Ready. ${where}`);
}

function actions(x, group) {
  const act = (name, label, attrs) => h("button", { type: "button", "data-act": name, "data-name": x.name, ...attrs }, label);
  const leaving = x.retiring || x.draining;
  const onDemand = group?.kind === "OnDemand";
  return h(
    "div",
    { class: "actions" },
    can("operate")
      ? [
          !isProxy(x) && x.retiring && !x.draining ? act("unretire", "Cancel retirement", tip("Takes players again. Scaling leaves the server alone from then on.")) : null,
          leaving ? null : act("retire", "Retire", tip("Takes no new players and is removed once the last one has left.")),
          onDemand ? act("stop", "Stop", tip("Shuts the server down and keeps its world.")) : null,
          onDemand && x.key ? act("deleteworld", "Delete world", { class: "danger", "data-group": x.group, "data-member": x.key }) : null,
        ]
      : null,
    can("console") ? act("forcestop", "Force stop", { class: "danger" }) : null
  );
}

function bars(rows) {
  const some = rows.filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1]);
  const most = Math.max(1, ...some.map(([, n]) => n));
  return h(
    "div",
    { class: "bars" },
    some.map(([name, n, href]) => h("a", { class: "bar-row", href, "data-key": name }, h("span", { class: "mono" }, name), h("span", { class: "bar-track" }, h("span", { style: { width: `${(n / most) * 100}%` } })), h("b", null, num(n))))
  );
}

function paths(x) {
  const { serverGroups, proxies } = app.snap;
  if (isProxy(x)) {
    const rows = serverGroups.map((g) => [g.name, inGroup(g.name).reduce((n, s) => n + linkCount(x.name, s.name), 0), hrefOfGroup(g)]);
    return h("section", { class: "panel" }, h("h2", null, "Where its players are"), rows.some(([, n]) => n) ? bars(rows) : h("p", { class: "empty" }, "Nobody is connected through this proxy."));
  }
  const rows = proxies.map((p) => [p.name, linkCount(p.name, x.name), hrefOf(p)]);
  return h("section", { class: "panel" }, h("h2", null, "How players reach it"), rows.some(([, n]) => n) ? bars(rows) : h("p", { class: "empty" }, "Nobody is on this server."));
}

function playersHere(x) {
  const proxy = isProxy(x);
  const here = app.snap.players.filter((p) => (proxy ? p.proxy : p.server) === x.name).sort((a, b) => a.name.localeCompare(b.name));
  return h(
    "section",
    { class: "panel" },
    h("h2", null, "Players", h("span", { class: "dim" }, ` ${here.length}`)),
    here.length
      ? h("ul", { class: "names" }, here.map((p) => h("li", { "data-key": p.uuid }, proxy && p.server ? h("a", { href: to("server", p.server), ...tip(`on ${p.server}`) }, p.name) : p.name)))
      : h("p", { class: "empty" }, "Nobody is online here.")
  );
}

function setup(x) {
  const u = x.usage;
  const r = x.resources ?? {};
  const range = (asked, limit) => [asked && `${asked} requested`, limit ? `${limit} at most` : "no limit"].filter(Boolean).join(", ");
  return h(
    "section",
    { class: "panel" },
    h("h2", null, "Setup"),
    facts([
      ["Software", x.serverVersion],
      ["Node", x.node],
      ["Phase", x.phase],
      ["State", x.state],
      ...Object.entries(x.attributes ?? {}),
      ["CPU", range(u.cpuRequestedMillicores ? cores(u.cpuRequestedMillicores) : r.cpuRequest, u.cpuLimitMillicores ? cores(u.cpuLimitMillicores) : r.cpuLimit)],
      ["Memory", range(u.memoryRequestedBytes ? bytes(u.memoryRequestedBytes) : r.memoryRequest, u.memoryLimitBytes ? bytes(u.memoryLimitBytes) : r.memoryLimit)],
      ["Heap", r.heap],
      ["New players", x.joinsClosed ? "turned away, its door is closed" : ""],
      ["Scaling", x.held ? "leaves it alone, it is held" : ""],
      ["Settings", x.stale ? "from an earlier version of its group" : ""],
      ["Matches", x.matchPlaces ? `${x.matches ?? 0} of ${plural(x.matchPlaces, "place")} taken` : ""],
      ["Transfers", isProxy(x) ? (x.acceptsTransfers ? "accepted" : "refused") : ""],
      ["In the proxies' list", isProxy(x) ? "" : x.registered ? "yes" : "no"],
    ])
  );
}

function world(x) {
  const picture = pictureFrom(app.ns, x.name);
  return h(
    "section",
    { class: "panel world-panel", "data-key": "world" },
    h("h2", null, "World"),
    h(
      "a",
      { class: `peek${picture ? "" : " blank"}`, href: to("world", x.name), "data-key": `peek-${picture?.at ?? ""}` },
      picture ? picture.map : h("span", { class: "dim" }, "See the world from above and who is where. It is only read while you look at it."),
      h("span", { class: "peek-foot" }, picture ? h("span", { class: "peek-when" }, `as of ${picture.taken}`) : null, h("span", { class: "button" }, "Fly in"))
    )
  );
}

export function instancePage(x) {
  const proxy = isProxy(x);
  const siblings = proxy ? proxiesIn(x.group) : inGroup(x.group);
  const matches = proxy ? [] : app.snap.matches.filter((m) => m.server === x.name);
  const events = app.events.filter((e) => e.subject === x.name).slice(0, 12);
  return [
    h("nav", { class: "crumbs", "aria-label": "Path" }, h("a", { href: to("network") }, icon("back"), "Network"), h("a", { href: to(proxy ? "proxygroup" : "group", x.group) }, x.group)),
    h("header", { class: "title-row" }, h("div", null, h("h1", { class: "mono" }, x.name), statusLine(x)), actions(x, proxy ? null : findServerGroup(x.group))),
    siblings.length > 1
      ? h("nav", { class: `siblings${siblings.length > 12 ? " tiny" : ""}`, "data-key": "siblings", "aria-label": `Others in ${x.group}` }, siblings.map((s) => (siblings.length > 12 ? tile(s, { current: s.name === x.name }) : card(s, s.name === x.name))))
      : null,
    h("div", { class: `cockpit${can("logs") ? "" : " blind"}`, "data-key": "cockpit" }, can("logs") ? consoleFor(x) : null, vitals(x)),
    h(
      "div",
      { class: "under", "data-key": "under" },
      !proxy && canEnter(x) ? world(x) : null,
      paths(x),
      playersHere(x),
      matches.length ? h("section", { class: "panel", "data-key": "matches" }, h("h2", null, "Matches", h("span", { class: "dim" }, ` ${x.matches ?? 0} of ${x.matchPlaces ?? 0} places`)), matches.map((m) => matchRow(m, { server: false }))) : null,
      h("section", { class: "panel" }, h("h2", null, "What happened"), events.length ? eventRows(events, { subject: false }) : h("p", { class: "empty" }, "Nothing has been recorded about it.")),
      setup(x)
    ),
  ];
}
