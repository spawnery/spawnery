import { h } from "./dom.js";
import { plural } from "./format.js";
import { eventRows, matchRow } from "./parts.js";
import { app, can, to, ui } from "./store.js";

const PLAYER_ROWS = 200;

export function matchesPage() {
  const { matches, serverGroups } = app.snap;
  const games = [...new Set([...serverGroups.flatMap((g) => g.games.map((x) => x.name)), ...matches.map((m) => m.game)])].sort();
  if (!games.length) return [h("h1", null, "Matches"), h("p", { class: "empty lead" }, "No group of this network hosts matches. A ServerGroup does once spec.matches lists a game.")];
  return [
    h("header", { class: "title-row" }, h("h1", null, plural(matches.length, "match", "matches"))),
    games.map((game) => {
      const mine = matches.filter((m) => m.game === game).sort((a, b) => a.number - b.number);
      const running = mine.filter((m) => m.state === "Running").length;
      return h(
        "section",
        { class: "match-list", "data-key": game },
        h("div", { class: "match-head" }, h("h2", { class: "mono" }, game), h("span", { class: "dim" }, `${running} running, ${mine.length - running} open`), can("operate") ? h("button", { type: "button", "data-act": "startmatch", "data-game": game }, "Start match") : null),
        mine.length ? mine.map((m) => matchRow(m)) : h("p", { class: "empty" }, "No match is open.")
      );
    }),
  ];
}

export function playersPage() {
  const { players } = app.snap;
  const q = ui.playerFilter.trim().toLowerCase();
  const rows = players.filter((p) => !q || [p.name, p.server, p.proxy, p.uuid].some((f) => f?.toLowerCase().includes(q))).sort((a, b) => a.name.localeCompare(b.name));
  const shown = rows.slice(0, PLAYER_ROWS);
  const link = (page, name) => (name ? h("a", { class: "mono", href: to(page, name) }, name) : h("span", { class: "dim" }, "none"));
  return [
    h("header", { class: "title-row" }, h("h1", null, plural(players.length, "player")), h("input", { type: "search", id: "player-filter", "data-field": "playerFilter", placeholder: "Filter by name, UUID, server or proxy", "aria-label": "Filter players", value: ui.playerFilter })),
    shown.length
      ? h("div", { class: "table-wrap" }, h("table", null, h("thead", null, h("tr", null, ["Name", "Server", "Proxy", "UUID"].map((t) => h("th", null, t)))), h("tbody", null, shown.map((p) => h("tr", { "data-key": p.uuid }, h("td", null, p.name), h("td", null, link("server", p.server)), h("td", null, link("proxy", p.proxy)), h("td", { class: "mono dim" }, p.uuid))))))
      : h("p", { class: "empty" }, players.length ? "No player matches that." : "Nobody is online."),
    rows.length > shown.length ? h("p", { class: "dim lead" }, `Showing ${shown.length} of ${rows.length}. Filter to narrow it down.`) : null,
  ];
}

export function eventsPage() {
  // A group that is gone still has its events, and may be the one picked.
  const groups = [...new Set([...app.snap.proxyGroups.map((g) => g.name), ...app.snap.serverGroups.map((g) => g.name), ...app.events.map((e) => e.group), ui.eventGroup])].filter(Boolean);
  const q = ui.eventFilter.trim().toLowerCase();
  const list = app.events.filter((e) => (!ui.eventGroup || e.group === ui.eventGroup) && (!ui.warningsOnly || e.warning) && (!q || [e.subject, e.group, e.kind, e.message].some((f) => f?.toLowerCase().includes(q))));
  return [
    h(
      "header",
      { class: "title-row" },
      h("h1", null, "Events"),
      h(
        "div",
        { class: "actions" },
        h("input", { type: "search", "data-field": "eventFilter", placeholder: "Filter events", "aria-label": "Filter events", value: ui.eventFilter }),
        h("select", { "data-field": "eventGroup", "aria-label": "Group" }, h("option", { value: "" }, "All groups"), groups.map((g) => h("option", { value: g, selected: ui.eventGroup === g }, g))),
        h("button", { type: "button", "data-act": "warnings", "aria-pressed": String(ui.warningsOnly) }, "Warnings only")
      )
    ),
    list.length ? h("section", { class: "panel" }, eventRows(list)) : h("p", { class: "empty" }, app.events.length ? "No event matches that." : "Nothing has happened since the operator started."),
  ];
}
