import { readout } from "./charts.js";
import { $, h } from "./dom.js";
import { age, bytes, cores, perTick, places } from "./format.js";
import { badge } from "./parts.js";
import { canEnter, findInstance } from "./store.js";
import { afterwards, pointAt } from "./topology.js";

let hot = null;

function show(x, y, content) {
  const tip = $("tip");
  tip.replaceChildren(...content.filter(Boolean));
  tip.hidden = false;
  const r = tip.getBoundingClientRect();
  tip.style.left = `${Math.max(8, Math.min(innerWidth - r.width - 8, x + 14))}px`;
  tip.style.top = `${y + r.height + 24 > innerHeight ? y - r.height - 12 : y + 16}px`;
}

export function hideTip() {
  $("tip").hidden = true;
  hot?.removeAttribute("data-hot");
  hot = null;
}

function describe(target) {
  const plain = target.closest("[data-tip-text]");
  if (plain) return [plain.dataset.tipText];
  const name = target.closest("[data-tip]")?.dataset.tip;
  if (!name) return null;
  const after = target.closest("#topo") && afterwards(name);
  if (after) return [after];
  const x = findInstance(name);
  if (!x) return null;
  return [
    h("b", { class: "mono" }, x.name),
    badge(x) && h("div", null, badge(x)),
    h("div", null, `${x.players} of ${places(x)} players`),
    x.tps ? h("div", null, `${x.tps.toFixed(1)} TPS, ${perTick(x.mspt)}`) : null,
    x.usage.podsMeasured ? h("div", null, `${cores(x.usage.cpuUsedMillicores)}, ${bytes(x.usage.memoryUsedBytes)}`) : null,
    h("div", { class: "dim" }, x.node ? `${x.node}, up for ${age(x.ageSeconds)}` : `waiting for ${age(x.ageSeconds)}`),
    target.closest("#topo") && canEnter(x) ? h("div", { class: "dim" }, "Click to fly into its world") : null,
  ];
}

// The explanation of a button, below it, for whoever has no pointer over it.
function explain(target) {
  const about = target.closest("[data-tip-text]");
  if (!about) return;
  const r = about.getBoundingClientRect();
  show(r.left - 14, r.bottom - 8, [about.dataset.tipText]);
}

export function setUpHover() {
  document.addEventListener("pointermove", (e) => {
    if (e.pointerType === "touch" || !(e.target instanceof Element)) return;
    const chart = e.target.closest("[data-chart]");
    if (hot !== chart) hideTip();
    if (chart) {
      const r = chart.getBoundingClientRect();
      const read = readout(chart.dataset.chart, (e.clientX - r.left) / r.width);
      if (!read) return;
      const cross = chart.querySelector(".cross");
      cross.setAttribute("x1", read.x);
      cross.setAttribute("x2", read.x);
      chart.setAttribute("data-hot", "");
      hot = chart;
      show(e.clientX, e.clientY, [...read.lines.map((line, i) => h(i ? "div" : "b", null, line)), h("div", { class: "dim" }, read.when)]);
      return;
    }
    const content = describe(e.target);
    if (content) show(e.clientX, e.clientY, content);
    else hideTip();
  });
  document.documentElement.addEventListener("pointerleave", hideTip);
  document.addEventListener("pointerover", (e) => e.pointerType !== "touch" && pointAt(e.target));
  document.addEventListener("focusin", (e) => {
    if (!e.target.matches(":focus-visible")) return;
    pointAt(e.target);
    explain(e.target);
  });
  document.addEventListener("focusout", hideTip);
  document.addEventListener("pointerdown", (e) => {
    hideTip();
    if (e.pointerType === "touch" && e.target instanceof Element) explain(e.target);
  });
}
