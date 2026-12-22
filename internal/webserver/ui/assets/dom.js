// Parsed rather than written out: no asset may contain a URL.
const SVG_NS = new DOMParser().parseFromString("<svg></svg>", "text/html").body.firstChild.namespaceURI;
const SVG_TAGS = new Set(["svg", "path", "line", "circle", "text", "g", "rect"]);

export const $ = (id) => document.getElementById(id);

export function h(tag, attrs, ...children) {
  const node = SVG_TAGS.has(tag) ? document.createElementNS(SVG_NS, tag) : document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "style") {
      // The CSP refuses a style attribute, but not the CSSOM.
      for (const [prop, val] of Object.entries(v)) node.style.setProperty(prop, String(val));
    } else {
      node.setAttribute(k, v === true ? "" : String(v));
    }
  }
  for (const child of children.flat(Infinity)) {
    if (child === undefined || child === null || child === false || child === "") continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
  return node;
}

const keyOf = (n) => (n.nodeType === 1 ? n.getAttribute("data-key") : null);
const compatible = (a, b) => a.nodeType === b.nodeType && a.nodeName === b.nodeName && keyOf(a) === keyOf(b);

// Attributes that belong to the live page rather than to a render.
const LIVE = new Set(["open", "data-hot", "x1", "x2"]);

function merge(from, to) {
  if (from.nodeType === 3) {
    if (from.data !== to.data) from.data = to.data;
    return;
  }
  if (from.hasAttribute("data-keep") && from.getAttribute("data-keep") === to.getAttribute("data-keep")) return;
  for (const { name, value } of [...to.attributes]) {
    if (name === "style") {
      if (from.style.cssText !== to.style.cssText) from.style.cssText = to.style.cssText;
    } else if (from.getAttribute(name) !== value) {
      from.setAttribute(name, value);
      // A slider the user has moved no longer follows its attribute.
      if (name === "value" && from.type === "range") from.value = value;
    }
  }
  for (const { name } of [...from.attributes]) {
    if (!to.hasAttribute(name) && !LIVE.has(name)) from.removeAttribute(name);
  }
  mergeChildren(from, to);
}

// Brings the children of `from` to the shape of those of `to` in place, so
// focus, typed text, scroll positions and selections survive a new snapshot.
export function mergeChildren(from, to) {
  // Moving a node takes the focus from what is in it. So whatever is no longer
  // wanted goes first, and what stays is in its place already.
  const wanted = new Set([...to.childNodes].map(keyOf));
  const keyed = new Map();
  for (const c of [...from.childNodes]) {
    const k = keyOf(c);
    if (k && !wanted.has(k)) c.remove();
    else if (k) keyed.set(k, c);
  }
  let cursor = from.firstChild;
  for (const want of [...to.childNodes]) {
    const k = keyOf(want);
    const have = k ? keyed.get(k) : cursor;
    keyed.delete(k);
    if (have && compatible(have, want)) {
      while (k && cursor && cursor !== have && !keyOf(cursor)) {
        const next = cursor.nextSibling;
        cursor.remove();
        cursor = next;
      }
      if (have !== cursor) from.insertBefore(have, cursor);
      else cursor = cursor.nextSibling;
      merge(have, want);
    } else {
      from.insertBefore(want, cursor);
    }
  }
  while (cursor) {
    const next = cursor.nextSibling;
    cursor.remove();
    cursor = next;
  }
}

const ICONS = {
  alert: ["M8 2.2 14.6 13.6H1.4Z", "M8 6.4v3.4M8 11.7v.1"],
  busy: ["M8 2.5a5.5 5.5 0 1 1-5.5 5.5"],
  lock: ["M4 7.5h8v6H4Z", "M5.7 7.5V5.2a2.3 2.3 0 0 1 4.6 0v2.3"],
  check: ["M3 8.6 6.4 12 13 4.6"],
  back: ["M9.8 3.2 5 8l4.8 4.8"],
  search: ["M7 2.6a4.4 4.4 0 1 1 0 8.8 4.4 4.4 0 0 1 0-8.8", "M10.3 10.3 13.6 13.6"],
  sun: ["M8 5.2a2.8 2.8 0 1 1 0 5.6 2.8 2.8 0 0 1 0-5.6", "M8 1.6v1.2M8 13.2v1.2M1.6 8h1.2M13.2 8h1.2M3.5 3.5l.8.8M11.7 11.7l.8.8M12.5 3.5l-.8.8M4.3 11.7l-.8.8"],
  moon: ["M13 9.6A5.4 5.4 0 0 1 6.4 3 5.4 5.4 0 1 0 13 9.6Z"],
};

export function icon(name) {
  return h("svg", { class: "icon", viewBox: "0 0 16 16", "aria-hidden": "true" }, ICONS[name].map((d) => h("path", { d })));
}

const LEVEL_ICON = { bad: "alert", warn: "alert", busy: "busy", note: "lock", ok: "check" };
export const levelIcon = (level) => icon(LEVEL_ICON[level]);
