import { linksOf } from "./failure.js";
import { href } from "./routes.js";
import { groupPageOf, isProxy } from "./state.js";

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
  // The last instance shown, so that its page can still lead to its group
  // once it is gone.
  opened: { name: "", group: "" },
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
  eventFilter: "",
  warningsOnly: false,
  scalePick: {},
  scaleFor: "3600",
};

export const namespaces = () => (app.me?.networks ?? []).map((n) => n.namespace);
const access = () => app.me?.networks.find((n) => n.namespace === app.ns);
export const can = (role) => access()?.capabilities.includes(role) ?? false;

export const to = (page, name = "") => href({ ns: app.ns, page, name });
export const hrefOf = (x) => to(isProxy(x) ? "proxy" : "server", x.name);
export const canEnter = (s) => Boolean(can("watch") && s.ready && s.worldView);
export const hrefInto = (s) => (canEnter(s) ? to("world", s.name) : hrefOf(s));
export const hrefOfGroup = (g) => to(groupPageOf(g), g.name);

export const findServer = (name) => app.snap.servers.find((s) => s.name === name);
export const findProxy = (name) => app.snap.proxies.find((p) => p.name === name);
export const findInstance = (name) => findServer(name) || findProxy(name);
// A ServerGroup and a ProxyGroup may share a name.
export const findServerGroup = (name) => app.snap.serverGroups.find((g) => g.name === name);
export const findProxyGroup = (name) => app.snap.proxyGroups.find((g) => g.name === name);

const byNumber = (a, b) => (a.number || 0) - (b.number || 0) || a.name.localeCompare(b.name, "en", { numeric: true });
export const inGroup = (name) => app.snap.servers.filter((s) => s.group === name).sort(byNumber);
export const proxiesIn = (name) => app.snap.proxies.filter((p) => p.group === name).sort(byNumber);

// Where an event's subject leads, if it still exists.
export function hrefFor(name) {
  const x = findInstance(name);
  if (x) return hrefOf(x);
  const g = findServerGroup(name) || findProxyGroup(name);
  return g ? hrefOfGroup(g) : null;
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
