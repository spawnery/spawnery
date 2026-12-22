import { roomChart } from "./charts.js";
import { h, icon, levelIcon } from "./dom.js";
import { age, bytes, cores, num, pct, places, plural, shortName } from "./format.js";
import { health, issuesOf } from "./state.js";
import { app, hrefOf, hrefOfGroup, inGroup, proxiesIn, to, ui } from "./store.js";

const ROOM_ITEMS = 12;
const ISSUES = 6;

function meter(label, used, limit, unlimited, fmt) {
  if (!app.snap.total.podsMeasured) {
    return h("div", { class: "meter" }, h("span", { class: "meter-label" }, label), h("span", { class: "dim" }, "not measured"));
  }
  const share = pct(used, limit);
  return h(
    "div",
    { class: "meter" },
    h("span", { class: "meter-label" }, label),
    limit && !unlimited ? h("span", { class: "meter-track" }, h("span", { class: "meter-fill", style: { width: `${Math.min(100, share)}%` } })) : null,
    h("span", null, limit && !unlimited ? `${fmt(used)} of ${fmt(limit)}` : `${fmt(used)}, some pods have no limit`)
  );
}

function meters() {
  const u = app.snap.total;
  const partly = u.podsMeasured > 0 && u.podsMeasured < u.pods;
  return h("div", { class: "meters" }, partly ? h("span", { class: "dim" }, `${u.podsMeasured} of ${u.pods} pods measured`) : null, meter("CPU", u.cpuUsedMillicores, u.cpuLimitMillicores, u.cpuUnlimited, cores), meter("Memory", u.memoryUsedBytes, u.memoryLimitBytes, u.memoryUnlimited, bytes));
}

function issueList() {
  const issues = issuesOf(app.snap);
  if (!issues.length) return h("p", { class: "all-good" }, icon("check"), "Nothing needs attention");
  const shown = ui.unfold.has("issues") ? issues : issues.slice(0, ISSUES);
  return h(
    "ul",
    { class: "issues", "aria-label": "Needs attention" },
    shown.map((i) => {
      const inside = [levelIcon(i.level), h("span", null, h("b", null, i.name), `${i.type ? ":" : ""} ${i.text}`)];
      const attrs = { class: `issue ${i.level}`, title: i.text };
      return h("li", { "data-key": `${i.page}/${i.name}/${i.type ?? ""}` }, i.page === "network" ? h("div", attrs, inside) : h("a", { ...attrs, href: to(i.page, i.name) }, inside));
    }),
    issues.length > ISSUES
      ? h("li", { "data-key": "more" }, h("button", { type: "button", class: "issue more", "data-act": "unfold", "data-what": "issues" }, shown.length < issues.length ? `${issues.length - shown.length} more` : "Show fewer"))
      : null
  );
}

export function kindText(g) {
  const running = plural(g.replicas, "server");
  if (g.kind === "Ephemeral") {
    return g.pinned ? `${running}, pinned for ${age(g.pinnedUntilUnix - Date.now() / 1000)}` : `${running}, scales from ${g.minReplicas ?? 0} to ${g.maxReplicas ?? 0}`;
  }
  return g.kind === "OnDemand" ? `${running} running${g.maxInstances ? `, up to ${g.maxInstances}` : ""}` : running;
}

// The bar gives way to the reason when something is up with an instance.
function item(x) {
  const s = health(x);
  const short = shortName(x);
  return h(
    "a",
    { class: `room-item ${s.level}`, href: hrefOf(x), "data-key": x.name, "data-tip": x.name, "aria-label": `${x.name}, ${x.players} of ${places(x)} players${s.word ? `, ${s.word}` : ""}` },
    h("span", { class: "room-name" }, /^\d+$/.test(short) ? x.name : short),
    s.word ? h("span", { class: "room-word" }, levelIcon(s.level), s.word) : h("span", { class: "room-bar" }, h("span", { style: { width: `${Math.min(100, pct(x.players, places(x)))}%` } })),
    h("b", null, x.ready || x.players ? num(x.players) : "")
  );
}

export function groupChart(g, proxy) {
  const history = app.groupHistory;
  const series = (proxy ? history?.proxyGroups : history?.groups)?.[g.name] ?? { players: [], slots: [], ready: [] };
  const say = (i) =>
    series.players[i] === null ? ["not recorded"] : [`${plural(series.players[i], "player")}, ${plural(series.slots[i], "slot")}`, `${series.ready[i]} running`];
  return roomChart(`room/${proxy ? "proxy" : "server"}/${g.name}`, `Players and slots in ${g.name} over the last hour`, series, history?.stepSeconds ?? 60, say);
}

function row(g, proxy) {
  const members = proxy ? proxiesIn(g.name) : inGroup(g.name);
  const players = proxy ? g.connectedPlayers : g.onlinePlayers;
  const room = members.filter((x) => x.ready && !x.retiring && !x.draining).reduce((n, x) => n + Math.max(0, places(x) - x.players), 0);
  const free = proxy ? room : g.freeSlots;
  const what = `room/${proxy}/${g.name}`;
  const loud = members.filter((x) => health(x).level !== "ok");
  const calm = members.filter((x) => health(x).level === "ok").sort((a, b) => b.players - a.players);
  const long = members.length > ROOM_ITEMS;
  const shown = !long || ui.unfold.has(what) ? members : [...loud, ...calm].slice(0, Math.max(ROOM_ITEMS, loud.length));
  const rest = members.length - shown.length;
  return h(
    "div",
    { class: "room-row", "data-key": g.name },
    h(
      "div",
      { class: "room-who" },
      h("a", { class: "group-name", href: hrefOfGroup(g) }, g.name),
      h("p", { class: "room-sum" }, h("b", null, num(players)), proxy ? " connected, " : " playing, ", h("b", null, num(free)), " free"),
      h("p", { class: "dim" }, proxy ? g.address || "no address yet" : kindText(g))
    ),
    h(
      "div",
      { class: "room-items" },
      members.length ? shown.map(item) : h("p", { class: "empty" }, proxy ? "No proxy is running" : "No server is running"),
      rest ? h("button", { type: "button", class: "room-more", "data-act": "unfold", "data-what": what }, `${rest} more, at most ${plural(calm[shown.length - loud.length]?.players ?? 0, "player")} each`) : null,
      long && !rest ? h("button", { type: "button", class: "room-more", "data-act": "unfold", "data-what": what }, "Show fewer") : null
    ),
    groupChart(g, proxy)
  );
}

function section(title, groups, proxy) {
  if (!groups.length) return null;
  return h(
    "section",
    { class: "room", "data-key": title },
    h(
      "div",
      { class: "room-head" },
      h("h2", null, title),
      h("span", null, "Players on each one now"),
      h("div", { class: "room-axis" }, h("span", null, "1 h ago"), h("span", { class: "key people-key" }, "Players"), h("span", { class: "key slot-key" }, "Slots"), h("span", null, "now"))
    ),
    groups.map((g) => row(g, proxy))
  );
}

export function networkPage() {
  const { totals, serverGroups, proxyGroups } = app.snap;
  return [
    h("div", { class: "headline" }, h("h1", null, `${plural(totals.players, "player")} on ${plural(totals.readyServers, "server")} through ${plural(totals.readyProxies, "proxy", "proxies")}`), meters()),
    issueList(),
    section("Server groups", serverGroups, false),
    section("Proxies", proxyGroups, true),
    serverGroups.length + proxyGroups.length ? null : h("p", { class: "empty" }, "This network has no groups yet. A ProxyGroup and a ServerGroup that name it in spec.networkRef show up here."),
  ];
}
