import { ACTIONS, closeDialogs, FORMS, toast } from "./actions.js";
import { getHistory, getInstanceHistory, getMe, openNetworkEvents } from "./api.js";
import { closeConsole, shrinkConsole } from "./console.js";
import { $, h, icon, mergeChildren } from "./dom.js";
import { clock } from "./format.js";
import { groupPage } from "./group.js";
import { hideTip, setUpHover } from "./hover.js";
import { instancePage } from "./instance.js";
import { eventsPage, matchesPage, playersPage } from "./lists.js";
import { networkPage } from "./network.js";
import { gone, tip } from "./parts.js";
import { parse } from "./routes.js";
import { openSearch, setUpSearch } from "./search.js";
import { issuesOf, worst } from "./state.js";
import { app, canEnter, findProxy, findProxyGroup, findServer, findServerGroup, hrefOf, namespaces, onRedraw, redraw, to, ui } from "./store.js";
import { drawTopology, focusAt, setWhatIf, showMoves, toggleFailure, topologyPage } from "./topology.js";
import { makeWorldView } from "./world/view.js";

const THEME = "spawnery.ui.theme";
const NETWORK = "spawnery.ui.network";
const MAX_EVENTS = 500;
const GROUP_HISTORY_MS = 30_000;
const INSTANCE_HISTORY_MS = 15_000;

const TABS = [
  ["network", "Network"],
  ["topology", "Topology"],
  ["matches", "Matches"],
  ["players", "Players"],
  ["events", "Events"],
];

// A browser that refuses to store anything throws on the first access.
function recall(key) {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function remember(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {}
}

/* Drawing */

function content({ page, name }) {
  switch (page) {
    case "server":
    case "proxy": {
      const x = page === "server" ? findServer(name) : findProxy(name);
      if (!x) return gone(name);
      app.opened = { name, group: x.group };
      return instancePage(x);
    }
    case "group":
    case "proxygroup": {
      const g = page === "group" ? findServerGroup(name) : findProxyGroup(name);
      return g ? groupPage(g) : gone(name);
    }
    case "topology":
      return topologyPage();
    case "matches":
      return matchesPage();
    case "players":
      return playersPage();
    case "events":
      return eventsPage();
    default:
      return networkPage();
  }
}

/* Inside a world */

// The page underneath stays as it was, so the way out ends where it began.
let under = { page: "topology", name: "" };
const beneath = () => (app.route.page === "world" ? under : app.route);
let toFollow = "";
let leaving = false;

const world = makeWorldView({
  server: findServer,
  details: hrefOf,
  backName: () => (under.page === "topology" ? "Topology" : "Back"),
  leave() {
    location.hash = to(under.page, under.name);
  },
  lost(name) {
    toast(`${name} is no longer running`);
    location.hash = to("topology");
  },
  chase(player) {
    const s = findServer(player.server);
    const ok = Boolean(s) && canEnter(s);
    toast(ok ? `${player.name} moved to ${player.server}` : `${player.name} moved to ${player.server}, whose world cannot be shown`);
    if (ok) {
      toFollow = player.uuid;
      location.replace(to("world", s.name));
    }
    return ok;
  },
});

const wayInto = (name) => document.querySelector(`#topo [data-tip="${CSS.escape(name)}"]`) || document.querySelector(".peek");

function placeOf(name) {
  const r = wayInto(name)?.getBoundingClientRect();
  return r?.width && r.bottom > 60 && r.top < innerHeight ? r : null;
}

function visitWorld() {
  const { page, name } = app.route;
  const zooming = under.page === "topology";
  if (page !== "world") {
    if (!world.name || leaving) return;
    leaving = true;
    const from = world.name;
    world.close(placeOf(from), zooming).then((closed) => {
      leaving = false;
      if (closed && document.activeElement === document.body) (wayInto(from) ?? $("page")).focus({ preventScroll: true });
    });
    return;
  }
  if (world.name === name && !leaving) {
    world.update(app.snap.players);
    return;
  }
  const s = findServer(name);
  if (s && canEnter(s)) {
    leaving = false;
    world.open(app.ns, s, { rect: placeOf(name), zooming, player: toFollow });
    toFollow = "";
  } else {
    if (!s) toast(`${name} is not running`);
    location.replace(s ? hrefOf(s) : to("topology"));
  }
}

function drawBar(issues) {
  const { page } = beneath();
  const active = TABS.some(([t]) => t === page) ? page : "network";
  mergeChildren(
    $("tabs"),
    h(
      "nav",
      null,
      TABS.map(([page, label], i) =>
        h(
          "a",
          { href: to(page), "aria-current": page === active ? "page" : null },
          h("span", { class: "tab-num", "aria-hidden": "true" }, i + 1),
          label,
          page === "network" && issues.length ? h("span", { class: `tab-count ${worst(issues)}`, "aria-label": `${issues.length} need attention` }, issues.length) : null
        )
      )
    )
  );
  $("brand").setAttribute("href", to("network"));
}

function drawSignal(issues) {
  const level = worst(issues);
  const file = level === "ok" ? "./favicon.svg" : `./favicon-${level}.svg`;
  if ($("favicon").getAttribute("href") !== file) $("favicon").setAttribute("href", file);
  const where = app.route.name || app.snap.network.name || "Spawnery";
  document.title = `${issues.length ? `(${issues.length}) ` : ""}${where}`;
}

function drawBanner() {
  const lost = app.connection === "reconnecting";
  $("banner").hidden = !lost;
  if (lost) $("banner").textContent = app.snap ? `The connection to the operator is lost. This is the state of ${clock(app.snap.generatedAt)}.` : "The operator cannot be reached. Trying again.";
}

let drawn = "";
function render() {
  drawBanner();
  if (!app.snap) return;
  const { page, name } = beneath();
  const id = `${app.ns}/${page}/${name}`;
  const next = h("main", null, h("div", { class: `page p-${page}`, "data-key": id }, content({ page, name })));
  const moved = drawn !== id;
  const hadFocus = $("page").contains(document.activeElement);
  mergeChildren($("page"), next);
  drawn = id;
  if (moved) {
    scrollTo(0, 0);
    if (hadFocus && document.activeElement === document.body) $("page").focus({ preventScroll: true });
  }
  if (!$("page").querySelector(".console")) closeConsole();
  const issues = issuesOf(app.snap);
  drawBar(issues);
  drawSignal(issues);
  drawTopology();
  visitWorld();
}

// Shown in place of a page when there is nothing to draw one from.
function notice(title, text) {
  $("page").replaceChildren(h("div", { class: "page" }, h("div", { class: "gone" }, h("h1", null, title), h("p", null, text), h("button", { type: "button", "data-act": "reload" }, "Try again"))));
}

/* Data */

let stream = null;
let eventId = 0;
const withId = (e) => ({ ...e, id: (eventId += 1) });

function openNetwork(ns) {
  stream?.close();
  closeConsole();
  closeDialogs();
  world.end();
  under = { page: "topology", name: "" };
  if (ui.whatif) setWhatIf(false);
  Object.assign(app, { ns, connection: "connecting", snap: null, events: [], groupHistory: null, instanceHistory: { name: "", data: null }, opened: { name: "", group: "" } });
  Object.assign(ui, { node: "", playerFilter: "", eventGroup: "", eventFilter: "", scalePick: {} });
  ui.unfold.clear();
  drawn = "";
  remember(NETWORK, ns);
  $("network").value = ns;
  drawBanner();
  $("page").replaceChildren(h("div", { class: "page" }, h("p", { class: "empty" }, "Loading the network")));
  stream = openNetworkEvents(ns, {
    onSnapshot(snap) {
      const before = app.snap;
      app.snap = snap;
      render();
      showMoves(before, snap);
    },
    onRecent(list) {
      app.events = list.map(withId).reverse();
      redraw();
    },
    onCloudEvent(e) {
      app.events = [withId(e), ...app.events].slice(0, MAX_EVENTS);
      redraw();
    },
    onStatus(status) {
      // A new attempt is not a connection yet, so the banner stays.
      if (status === "connecting" || app.connection === status) return;
      app.connection = status;
      drawBanner();
    },
  });
  loadGroupHistory();
}

async function loadGroupHistory() {
  const { ns } = app;
  if (!ns || document.hidden) return;
  const data = await getHistory(ns).catch(() => null);
  if (!data || app.ns !== ns) return;
  app.groupHistory = data;
  redraw();
}

async function loadInstanceHistory() {
  const { ns, route } = app;
  if (document.hidden || !["server", "proxy"].includes(route.page)) return;
  const data = await getInstanceHistory(ns, route.name).catch(() => null);
  if (!data || app.ns !== ns || app.route.name !== route.name) return;
  app.instanceHistory = { name: route.name, data };
  redraw();
}

/* Getting around */

function follow() {
  const before = app.route;
  const { ns, page, name } = parse(location.hash, namespaces());
  if (page === "world" && before.page !== "world") under = before;
  app.route = { page, name };
  hideTip();
  if (page !== "topology" && ui.whatif) setWhatIf(false);
  const other = Boolean(ns) && ns !== app.ns;
  if (other) openNetwork(ns);
  else render();
  if (other || name !== before.name || page !== before.page) loadInstanceHistory();
}

function setTheme(theme) {
  document.documentElement.dataset.theme = theme;
  remember(THEME, theme);
  $("theme").replaceChildren(icon(theme === "mocha" ? "sun" : "moon"));
}

const SHELL = {
  search: openSearch,
  theme: () => setTheme(document.documentElement.dataset.theme === "mocha" ? "latte" : "mocha"),
  reload: () => location.reload(),
};

document.addEventListener("click", (e) => {
  if (ui.whatif && focusAt(e.target)) {
    e.preventDefault();
    toggleFailure(e.target);
    return;
  }
  const button = e.target.closest("[data-act]");
  if (button) {
    if (button.closest("summary")) e.preventDefault();
    const { act } = button.dataset;
    if (SHELL[act]) {
      SHELL[act]();
      return;
    }
    ACTIONS[act](button.dataset);
    redraw();
    return;
  }
  const row = e.target.closest("tr[data-href]");
  if (row && !e.target.closest("a") && !String(getSelection())) location.hash = row.dataset.href;
});

document.addEventListener("input", (e) => {
  const { field, range } = e.target.dataset;
  if (range) ui.scalePick[range] = Number(e.target.value);
  else if (field) ui[field] = e.target.value;
  else return;
  redraw();
});

document.addEventListener("submit", (e) => {
  const run = FORMS[e.target.dataset.form];
  if (!run) return;
  e.preventDefault();
  run(e.target);
});

document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
    e.preventDefault();
    if (!document.querySelector("dialog[open]")) openSearch();
    return;
  }
  if (e.key === " " && ui.whatif && e.target.matches("#topo a")) {
    e.preventDefault();
    e.target.click();
    return;
  }
  if (e.key === "Escape" && !document.querySelector("dialog[open]") && shrinkConsole()) return;
  if (!app.snap || e.ctrlKey || e.metaKey || e.altKey || e.target.matches("input, select, textarea") || document.querySelector("dialog[open]")) return;
  if (app.route.page === "world" && world.key(e)) return;
  if (e.key === "/") {
    e.preventDefault();
    openSearch();
  } else if (TABS[Number(e.key) - 1]) {
    location.hash = to(TABS[Number(e.key) - 1][0]);
  } else if (e.key === "Escape" && ui.whatif) {
    setWhatIf(false);
    redraw();
  } else if (e.key === "Escape" && app.route.name) {
    location.hash = to("network");
  }
});

async function start() {
  onRedraw(render);
  setTheme(recall(THEME) === "latte" ? "latte" : "mocha");
  $("find-icon").append(icon("search"));
  setUpSearch();
  setUpHover();
  try {
    app.me = await getMe();
  } catch (err) {
    notice(err.status === 401 ? "You are not signed in" : "The operator cannot be reached", err.status === 401 ? "The proxy in front of this page has to sign you in." : err.message);
    return;
  }
  const names = namespaces();
  const { user, networks } = app.me;
  $("user").textContent = user;
  if (!names.length) {
    notice("There is no network to show", "Either none exists yet, or none of your groups has a role on one.");
    return;
  }
  for (const [k, v] of Object.entries(tip(networks.map((n) => `${n.name}: ${n.capabilities.join(", ")}`).join("; ")))) $("user").setAttribute(k, v);
  $("user").tabIndex = 0;
  $("network").replaceChildren(...networks.map((n) => h("option", { value: n.namespace }, n.name === n.namespace ? n.name : `${n.name} (${n.namespace})`)));
  $("network").hidden = names.length < 2;
  $("network").addEventListener("change", (e) => {
    const { page } = app.route;
    openNetwork(e.target.value);
    location.hash = to(TABS.some(([t]) => t === page) ? page : "network");
  });

  const { ns, page, name } = parse(location.hash, names);
  app.route = { page, name };
  const last = recall(NETWORK);
  openNetwork(ns || (names.includes(last) ? last : names[0]));
  loadInstanceHistory();
  addEventListener("hashchange", follow);
  setInterval(loadGroupHistory, GROUP_HISTORY_MS);
  setInterval(loadInstanceHistory, INSTANCE_HISTORY_MS);
  document.addEventListener("visibilitychange", () => {
    loadGroupHistory();
    loadInstanceHistory();
  });
  new ResizeObserver(drawTopology).observe($("page"));
  document.fonts.ready.then(drawTopology);
}

start();
