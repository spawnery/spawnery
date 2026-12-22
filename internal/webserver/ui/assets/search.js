import { $, h } from "./dom.js";
import { plural } from "./format.js";
import { health, isProxyGroup } from "./state.js";
import { app, hrefOf, hrefOfGroup, to } from "./store.js";

const RESULTS = 9;
const RANK = { bad: 0, warn: 1 };

let results = [];
let picked = 0;

export function openSearch() {
  if (!app.snap || $("search").open) return;
  $("search-input").value = "";
  $("search").showModal();
  find();
}

function entries() {
  const { proxyGroups, serverGroups, proxies, servers, players } = app.snap;
  return [
    ...[...proxyGroups, ...serverGroups].map((g) => ({ name: g.name, note: isProxyGroup(g) ? "proxy group" : "group", href: hrefOfGroup(g) })),
    ...[...servers, ...proxies].map((x) => {
      const { word, level } = health(x);
      return { name: x.name, note: word || plural(x.players, "player"), href: hrefOf(x), level };
    }),
    ...players.map((p) => ({ name: p.name, note: p.server ? `on ${p.server}` : "connecting", href: p.server ? to("server", p.server) : p.proxy ? to("proxy", p.proxy) : to("players"), person: true })),
  ];
}

function find() {
  const q = $("search-input").value.trim().toLowerCase();
  const starts = (x) => Number(x.name.toLowerCase().startsWith(q));
  results = q
    ? entries().filter((x) => x.name.toLowerCase().includes(q)).sort((a, b) => starts(b) - starts(a))
    : entries().filter((x) => !x.person).sort((a, b) => (RANK[a.level] ?? 2) - (RANK[b.level] ?? 2));
  results = results.slice(0, RESULTS);
  picked = 0;
  draw();
}

function draw() {
  $("search-results").replaceChildren(
    ...(results.length
      ? results.map((r, i) => h("a", { href: r.href, id: `result-${i}`, role: "option", tabindex: -1, "aria-selected": String(i === picked) }, h("span", { class: r.person ? null : "mono" }, r.name), h("span", { class: "dim" }, r.note)))
      : [h("p", { class: "empty" }, "No server, group or player has that name.")])
  );
  $("search-input").setAttribute("aria-activedescendant", results.length ? `result-${picked}` : "");
}

export function setUpSearch() {
  const input = $("search-input");
  const box = $("search");
  input.addEventListener("input", find);
  input.addEventListener("keydown", (e) => {
    if ((e.key === "ArrowDown" || e.key === "ArrowUp") && results.length) {
      e.preventDefault();
      picked = (picked + (e.key === "ArrowDown" ? 1 : -1) + results.length) % results.length;
      draw();
    } else if (e.key === "Enter" && results[picked]) {
      e.preventDefault();
      box.close();
      location.hash = results[picked].href;
    }
  });
  box.addEventListener("click", (e) => {
    if (e.target === box || e.target.closest("a")) box.close();
  });
}
