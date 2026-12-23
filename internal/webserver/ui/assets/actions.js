import * as api from "./api.js";
import { $, h } from "./dom.js";
import { plural } from "./format.js";
import { heldIn, pickOf } from "./group.js";
import { sortBy } from "./parts.js";
import { app, findInstance, findServerGroup, inGroup, redraw, ui } from "./store.js";
import { setWhatIf } from "./topology.js";

const TOAST_MS = 5000;

export function toast(text, kind = "") {
  const node = h("div", { class: `toast ${kind}` }, text);
  $("toasts").append(node);
  setTimeout(() => node.remove(), TOAST_MS);
}

const running = new Set();

// Runs one request at a time per id, so a second click does nothing.
async function attempt(id, request, done, refused = (text) => toast(text, "err")) {
  if (running.has(id)) return false;
  running.add(id);
  try {
    toast(done(await request()));
    return true;
  } catch (err) {
    refused(sentenceOf(err.message));
    return false;
  } finally {
    running.delete(id);
  }
}

const sentenceOf = (message) => message.charAt(0).toUpperCase() + message.slice(1);

function dialog(title, ...content) {
  const d = $("dialog");
  d.replaceChildren(h("h2", { id: "dialog-title" }, title), ...content);
  d.showModal();
  return d;
}

function confirm(title, text, label, run) {
  const cancel = h("button", { type: "button" }, "Cancel");
  const go = h("button", { type: "button", class: "danger" }, label);
  const d = dialog(title, h("p", null, text), h("div", { class: "actions" }, cancel, go));
  cancel.addEventListener("click", () => d.close());
  go.addEventListener("click", () => {
    d.close();
    run();
  });
  cancel.focus();
}

function parseAttributes(text) {
  const out = {};
  for (const pair of text.split(",").map((s) => s.trim()).filter(Boolean)) {
    const at = pair.indexOf("=");
    if (at < 1) throw new Error(`"${pair}" is not of the form name=value.`);
    out[pair.slice(0, at).trim()] = pair.slice(at + 1).trim();
  }
  return out;
}

function matchDialog(game) {
  const { ns } = app;
  const attributes = h("input", { type: "text", placeholder: "map=desert, mode=duo", autocomplete: "off", spellcheck: "false" });
  const wrong = h("p", { class: "form-error", role: "alert", hidden: true });
  const cancel = h("button", { type: "button" }, "Cancel");
  const form = h("form", null, h("label", null, h("span", null, "Attributes, if the game needs any"), attributes), wrong, h("div", { class: "actions" }, cancel, h("button", { type: "submit", class: "primary" }, "Start match")));
  const d = dialog(`Start a ${game} match`, form);
  const shown = () => d.open && form.isConnected;
  const complain = (text) => {
    wrong.textContent = text;
    wrong.hidden = false;
  };
  cancel.addEventListener("click", () => d.close());
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    let parsed;
    try {
      parsed = parseAttributes(attributes.value);
    } catch (err) {
      complain(err.message);
      return;
    }
    const refused = (text) => (shown() ? complain(text) : toast(text, "err"));
    if ((await attempt(`match/${game}`, () => api.startMatch(ns, game, parsed), (m) => `Started ${m.game} ${m.number} on ${m.server}`, refused)) && shown()) d.close();
  });
  attributes.focus();
}

function deleteWorld(ns, group, key) {
  const players = inGroup(group).find((s) => s.key === key)?.players;
  const leave = players ? `${plural(players, "player")} on it will have to leave. ` : "";
  confirm(`Delete the world of ${key}?`, `The server stops if it runs, and its world in ${group} is deleted for good. ${leave}This cannot be undone.`, "Delete world", () =>
    attempt(`world/${group}/${key}`, () => api.deleteMember(ns, group, key), (r) => (r.worldDeleted ? `Deleted ${r.name} and its world` : `Deleted ${r.name}, it had no world`))
  );
}

function pin(name) {
  const { ns } = app;
  const g = findServerGroup(name);
  const held = heldIn(name);
  const n = pickOf(g);
  const run = async () => {
    if (await attempt(`scale/${name}`, () => api.scaleGroup(ns, name, n, Number(ui.scaleFor)), () => `Pinned ${name} at ${n}`)) {
      delete ui.scalePick[name];
      redraw();
    }
  };
  if (n > 0) run();
  else if (held) confirm(`Pin ${name} at 0?`, `Every server of the group retires, except ${plural(held, "held server")}. ${plural(g.onlinePlayers, "player")} on it now can finish.`, "Pin at 0", run);
  else confirm(`Pin ${name} at 0?`, `Every server of the group retires. ${plural(g.onlinePlayers, "player")} on it now can finish, nobody new can join.`, "Pin at 0", run);
}

export const ACTIONS = {
  sort: (d) => sortBy(d.column),
  unfold: (d) => {
    if (!ui.unfold.delete(d.what)) ui.unfold.add(d.what);
  },
  warnings: () => {
    ui.warningsOnly = !ui.warningsOnly;
  },
  node: (d) => {
    ui.node = ui.node === d.node ? "" : d.node;
  },
  whatif: () => setWhatIf(!ui.whatif),
  pick: (d) => {
    ui.scalePick[d.group] = Number(d.n);
  },
  pin: (d) => pin(d.group),
  unpin: (d) => {
    const { ns } = app;
    attempt(`scale/${d.group}`, () => api.resetGroupScale(ns, d.group), () => `${d.group} scales by itself again`);
  },
  retire: (d) => {
    const { ns } = app;
    attempt(d.name, () => api.retireInstance(ns, d.name), () => `Retiring ${d.name}`);
  },
  unretire: (d) => {
    const { ns } = app;
    attempt(d.name, () => api.unretireServer(ns, d.name), () => `${d.name} takes players again`);
  },
  stop: (d) => {
    const { ns } = app;
    const run = () => attempt(d.name, () => api.stopServer(ns, d.name), () => `Stopping ${d.name}`);
    const { players } = findInstance(d.name);
    if (!players) run();
    else confirm(`Stop ${d.name}?`, `${plural(players, "player")} will have to leave. The world stays.`, "Stop", run);
  },
  forcestop: (d) => {
    const { ns } = app;
    const { players } = findInstance(d.name);
    confirm(
      `Force stop ${d.name}?`,
      players ? `${plural(players, "player")} will be disconnected at once, and anything not saved is lost. Retire lets them finish first.` : "Nobody is on it right now. Anything not saved is lost.",
      "Force stop",
      () => attempt(d.name, () => api.forceStopInstance(ns, d.name), () => `Force-stopped ${d.name}`)
    );
  },
  deleteworld: (d) => deleteWorld(app.ns, d.group, d.member),
  startmatch: (d) => matchDialog(d.game),
  endmatch: (d) => {
    const { ns } = app;
    const count = Number(d.count);
    confirm(`End ${d.label}?`, count ? `${plural(count, "player")} will leave the match.` : "Nobody is in it.", "End match", () => attempt(`match/${d.id}`, () => api.endMatch(ns, d.id), () => `Ended ${d.label}`));
  },
};

export const FORMS = {
  member: async (form) => {
    const { ns } = app;
    const { group } = form.dataset;
    const { key, ...rest } = Object.fromEntries([...new FormData(form)].map(([k, v]) => [k, v.trim()]));
    const resources = Object.fromEntries(Object.entries(rest).filter(([, v]) => v));
    const asked = Object.keys(resources).length ? resources : undefined;
    if (await attempt(`member/${group}`, () => api.startMember(ns, group, key, asked), (r) => (r.alreadyRunning ? `${r.name} is already running` : `Starting ${r.name}`))) form.reset();
  },
  world: (form) => {
    const key = form.elements.key.value.trim();
    if (key) deleteWorld(app.ns, form.dataset.group, key);
  },
};

export function closeDialogs() {
  for (const d of document.querySelectorAll("dialog[open]")) d.close();
}
