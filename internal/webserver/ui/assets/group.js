import { h, icon, levelIcon } from "./dom.js";
import { age, bytes, cores, num, plural } from "./format.js";
import { groupChart, kindText } from "./network.js";
import { eventRows, facts, instanceTable } from "./parts.js";
import { isProxyGroup, problems } from "./state.js";
import { app, can, inGroup, proxiesIn, to, ui } from "./store.js";

const TIMES = [
  ["900", "15 minutes"],
  ["3600", "1 hour"],
  ["14400", "4 hours"],
  ["43200", "12 hours"],
  ["86400", "1 day"],
  ["604800", "7 days"],
];

export const pickOf = (g) => ui.scalePick[g.name] ?? (g.pinned ? g.pinnedReplicas ?? 0 : g.replicas);

const OVER = ["Failed", "Finished", "Terminating"];
const staying = (name) => inGroup(name).filter((s) => !s.retiring && !s.draining && !OVER.includes(s.phase));
// Scaling never removes a held server, a pin does not either.
export const heldIn = (name) => staying(name).filter((s) => s.held).length;

function scale(g) {
  const max = g.maxReplicas ?? 0;
  const pick = pickOf(g);
  const live = staying(g.name).length;
  const held = heldIn(g.name);
  const diff = pick - live;
  const go = Math.min(-diff, live - held);
  const stay = held ? ` ${plural(held, "held server stays", "held servers stay")}.` : "";
  const outcome =
    diff === 0 ? `Holds the group at ${pick}, whatever the load.` : diff > 0 ? `Starts ${plural(diff, "server")}.` : `${go ? `Retires ${plural(go, "server")}, emptiest first.` : "Retires nothing."}${stay}`;
  const range = `${g.minReplicas ?? 0} to ${max}`;
  return h(
    "section",
    { class: "panel scale", "data-key": "scale" },
    h("h2", null, "Size"),
    h("p", null, g.pinned ? `Pinned at ${g.pinnedReplicas ?? 0} for another ${age(g.pinnedUntilUnix - Date.now() / 1000)}. Afterwards it scales from ${range} again.` : `Scales by free slots, from ${range}.`),
    can("operate")
      ? [
          max <= 24
            ? h("div", { class: "steps", role: "group", "aria-label": "Servers to pin" }, Array.from({ length: max + 1 }, (_, n) => h("button", { type: "button", "data-act": "pick", "data-group": g.name, "data-n": n, "aria-pressed": String(n === pick), class: n > 0 && n <= live ? "on" : null }, n)))
            : h("div", { class: "form-row" }, h("input", { type: "range", min: 0, max, value: pick, "data-range": g.name, "aria-label": "Servers to pin" }), h("b", null, pick)),
          h("p", { class: "dim" }, outcome),
          h(
            "div",
            { class: "form-row" },
            h("select", { "data-field": "scaleFor", "aria-label": "How long" }, TIMES.map(([value, label]) => h("option", { value, selected: value === ui.scaleFor }, `for ${label}`))),
            h("button", { type: "button", class: "primary", "data-act": "pin", "data-group": g.name }, `Pin at ${pick}`),
            g.pinned || g.boostedReplicas ? h("button", { type: "button", "data-act": "unpin", "data-group": g.name }, g.pinned ? "Remove pin" : "Remove boosts") : null
          ),
        ]
      : null
  );
}

function members(g) {
  if (!can("operate")) return null;
  const r = g.memberResources;
  const field = (name, label, placeholder) => h("label", null, h("span", null, label), h("input", { type: "text", name, placeholder, autocomplete: "off", spellcheck: "false" }));
  return [
    h(
      "form",
      { class: "panel scale", "data-key": "member", "data-form": "member", "data-group": g.name },
      h("h2", null, "Start a server"),
      h("p", null, `${g.replicas}${g.maxInstances ? ` of ${g.maxInstances}` : ""} are running. The key names the server and its world.`),
      h("div", { class: "form-row" }, h("input", { type: "text", name: "key", required: true, placeholder: "Key, for example mossfox", "aria-label": "Key", autocomplete: "off", spellcheck: "false" }), h("button", { type: "submit", class: "primary" }, "Start")),
      r
        ? h(
            "details",
            { class: "more" },
            h("summary", null, "Give it other resources"),
            h("div", { class: "fields" }, field("cpuRequest", "CPU request", "500m"), field("cpuLimit", "CPU limit", r.maxCpu ? `at most ${r.maxCpu}` : "2"), field("memoryRequest", "Memory request", "1Gi"), field("memoryLimit", "Memory limit", r.maxMemory ? `at most ${r.maxMemory}` : "2Gi"), field("heap", "Heap", "1536Mi"))
          )
        : null
    ),
    h(
      "form",
      { class: "panel scale", "data-key": "world", "data-form": "world", "data-group": g.name },
      h("h2", null, "Delete a world"),
      h("p", null, "Stops the server with this key, if it runs, and deletes its world for good."),
      h("div", { class: "form-row" }, h("input", { type: "text", name: "key", required: true, placeholder: "Key", "aria-label": "Key of the world to delete", autocomplete: "off", spellcheck: "false" }), h("button", { type: "submit", class: "danger" }, "Delete"))
    ),
  ];
}

function games(g) {
  if (!g.games?.length) return null;
  return h(
    "section",
    { class: "panel", "data-key": "games" },
    h("h2", null, "Games"),
    h(
      "div",
      { class: "bars" },
      g.games.map((x) =>
        h("div", { class: "game", "data-key": x.name }, h("span", { class: "mono" }, x.name), h("span", { class: "dim" }, `${x.waiting} waiting${x.openMatches ? `, keeps ${x.openMatches}` : ""}, ${plural(x.maxPlayers, "player")} each`), can("operate") ? h("button", { type: "button", "data-act": "startmatch", "data-game": x.name }, "Start match") : null)
      )
    )
  );
}

export function groupPage(g) {
  const proxy = isProxyGroup(g);
  const mine = proxy ? proxiesIn(g.name) : inGroup(g.name);
  const events = app.events.filter((e) => e.group === g.name || e.subject === g.name).slice(0, 12);
  const u = g.usage;
  const measured = u.podsMeasured > 0;
  const summary = proxy
    ? `${plural(g.connectedPlayers, "player")} on ${plural(g.replicas, "proxy", "proxies")}, reached at ${g.address || "no address yet"}.`
    : `${plural(g.onlinePlayers, "player")}, ${num(g.freeSlots)} slots free. ${kindText(g)}.`;
  return [
    h("nav", { class: "crumbs", "aria-label": "Path" }, h("a", { href: to("network") }, icon("back"), "Network")),
    h("header", { class: "title-row" }, h("div", null, h("h1", { class: "mono" }, g.name), h("p", { class: "status" }, g.displayName && g.displayName !== g.name ? `${g.displayName}. ` : "", summary))),
    problems(g.conditions).map((p) => h("p", { class: `issue flat ${p.level}`, "data-key": p.type }, levelIcon(p.level), h("span", null, p.text))),
    mine.length ? instanceTable(mine) : h("p", { class: "empty" }, proxy ? "No proxy is running." : "No server is running."),
    h(
      "div",
      { class: "under", "data-key": "under" },
      h("section", { class: "panel", "data-key": "hour" }, h("h2", null, "The last hour"), groupChart(g, proxy), h("div", { class: "vital-axis hour-axis dim" }, h("span", null, "1 h ago"), h("span", { class: "key people-key" }, "Players"), h("span", { class: "key slot-key" }, "Slots"), h("span", null, "now"))),
      g.kind === "Ephemeral" ? scale(g) : null,
      g.kind === "OnDemand" ? members(g) : null,
      games(g),
      h(
        "section",
        { class: "panel", "data-key": "setup" },
        h("h2", null, "Setup"),
        facts([
          ["Kind", g.kind || "Proxy group"],
          ["Phase", g.phase],
          ["Software", g.software],
          ["Routing", g.routingStrategy],
          ["New players go to", g.fallbackGroups?.join(", ")],
          ["Voice", g.voiceAddress],
          ["Bedrock", g.bedrockAddress],
          ["Lowest TPS", g.lowestTps?.toFixed(1)],
          ["Changeover", g.changeover],
          ["Changeover stage", g.changeoverStage],
          ["Matches", g.hostsMatches ? `${g.matches ?? 0} running or open, ${g.freeMatchPlaces ?? 0} places free` : ""],
          ["CPU in use", measured ? cores(u.cpuUsedMillicores) : "not measured"],
          ["Memory in use", measured ? bytes(u.memoryUsedBytes) : "not measured"],
        ])
      ),
      h("section", { class: "panel", "data-key": "events" }, h("h2", null, "What happened"), events.length ? eventRows(events) : h("p", { class: "empty" }, "Nothing has been recorded about it."))
    ),
  ];
}
