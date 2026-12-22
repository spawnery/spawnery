import { h } from "./dom.js";
import { age } from "./format.js";

const POINTS = 60;

// Newest at the right edge, whatever the length.
const slots = (values) => values.map((v, i) => [POINTS - values.length + i, v]);

// Splits at the gaps, so a value nobody measured is not drawn as a line.
function runs(values) {
  const out = [];
  let run = null;
  for (const [slot, v] of slots(values)) {
    if (v === null) {
      run = null;
      continue;
    }
    if (!run) out.push((run = []));
    run.push([slot, v]);
  }
  return out;
}

// What the pointer reads off each chart on the page, by its data-chart.
const readouts = new Map();

export function readout(id, fraction) {
  const r = readouts.get(id);
  if (!r) return null;
  const slot = Math.max(POINTS - r.length, Math.min(POINTS - 1, Math.round(fraction * (POINTS - 1))));
  const back = (POINTS - 1 - slot) * r.step;
  return { x: slot, lines: r.say(slot - (POINTS - r.length)), when: back ? `${age(back)} ago` : "now" };
}

function plot(id, className, height, label, length, step, say, ...marks) {
  readouts.set(id, { length, step, say });
  return h(
    "svg",
    { viewBox: `0 0 ${POINTS - 1} ${height}`, preserveAspectRatio: "none", class: className, "data-chart": id, role: "img", "aria-label": label },
    marks,
    h("line", { class: "cross", y1: 0, y2: height })
  );
}

const at = (y) => ([slot, v]) => `${slot} ${y(v).toFixed(2)}`;
const lineOf = (all, y) => all.map((run) => `M${(run.length === 1 ? [run[0], run[0]] : run).map(at(y)).join("L")}`).join("");
const areaOf = (all, y, floor) => all.map((run) => `M${run[0][0]} ${floor}L${run.map(at(y)).join("L")}V${floor}Z`).join("");

export function spark(id, label, series, { step, max, fmt }) {
  const height = 44;
  const all = runs(series);
  if (!all.length) return h("p", { class: "dim small no-chart" }, "Nothing has been recorded yet.");
  const top = max || Math.max(1, ...series.filter((v) => v !== null)) * 1.15;
  const y = (v) => height - 2 - (Math.min(v, top) / top) * (height - 4);
  const say = (i) => [series[i] === null ? "not measured" : fmt(series[i])];
  return plot(id, "spark", height, `${label} over the last ${age(step * POINTS)}`, series.length, step, say, h("path", { class: "area", d: areaOf(all, y, height) }), h("path", { class: "line", d: lineOf(all, y) }));
}

export function roomChart(id, label, series, step, say) {
  const players = runs(series.players);
  const room = runs(series.slots);
  if (!room.length) return h("p", { class: "dim small no-chart" }, "The curve starts within a minute.");
  const top = Math.max(1, ...series.players, ...series.slots) * 1.08;
  const y = (v) => 100 - (v / top) * 100;
  const stairs = (run) => run.map(([slot, v], i) => `${i ? "H" : "M"}${slot}${i ? "V" : " "}${y(v).toFixed(2)}`).join("");
  const edge = room.map((run) => (run.length === 1 ? `${stairs(run)}h0` : stairs(run))).join("");
  const area = room.map((run) => `${stairs(run)}V100H${run[0][0]}Z`).join("");
  return plot(
    id,
    "room-chart",
    100,
    label,
    series.players.length,
    step,
    say,
    h("path", { class: "slots", d: area }),
    h("path", { class: "area", d: areaOf(players, y, 100) }),
    h("path", { class: "slot-line", d: edge }),
    h("path", { class: "line", d: lineOf(players, y) })
  );
}
