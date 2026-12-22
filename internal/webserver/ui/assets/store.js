import { linksOf } from "./failure.js";
import { href } from "./routes.js";
import { isProxy } from "./state.js";

export const app = {
  me: null,
  ns: "",
  snap: null,
  route: { page: "network", name: "" },
  connection: "connecting",
  // Newest first.
  events: [],
  groupHistory: null,
  instanceHistory: { name: "", data: null },
};

// What the user has set on the pages, kept while they move between them.
export const ui = {
  node: "",
  whatif: false,
  fail: new Set(),
  unfold: new Set(),
  sort: "name",
  sortDir: 1,
  playerFilter: "",
  eventGroup: "",
  warningsOnly: false,
  scalePick: {},
  scaleFor: "3600",
};

export const namespaces = () => (app.me?.networks ?? []).map((n) => n.namespace);
const access = () => app.me?.networks.find((n) => n.namespace === app.ns);
export const can = (role) => access()?.capabilities.includes(role) ?? false;

export const to = (page, name = "") => href({ ns: app.ns, page, name }, namespaces());
export const hrefOf = (x) => to(isProxy(x) ? "proxy" : "server", x.name);

export const findServer = (name) => app.snap.servers.find((s) => s.name === name);
export const findProxy = (name) => app.snap.proxies.find((p) => p.name === name);
export const findInstance = (name) => findServer(name) || findProxy(name);
export const findGroup = (name) => app.snap.serverGroups.find((g) => g.name === name) || app.snap.proxyGroups.find((g) => g.name === name);

const byNumber = (a, b) => (a.number || 0) - (b.number || 0) || a.name.localeCompare(b.name, "en", { numeric: true });
export const inGroup = (name) => app.snap.servers.filter((s) => s.group === name).sort(byNumber);
export const proxiesIn = (name) => app.snap.proxies.filter((p) => p.group === name).sort(byNumber);

// Where an event's subject leads, if it still exists.
export function hrefFor(name) {
  const x = findInstance(name);
  if (x) return hrefOf(x);
  return findGroup(name) ? to("group", name) : null;
}

const links = new WeakMap();
export function linkCount(proxy, server) {
  if (!links.has(app.snap)) links.set(app.snap, linksOf(app.snap.players));
  return links.get(app.snap)(proxy, server);
}

let draw = () => {};
export const onRedraw = (fn) => {
  draw = fn;
};
export const redraw = () => draw();
