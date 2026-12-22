const number = new Intl.NumberFormat("en-US");

export const num = (n) => number.format(n);
export const plural = (n, one, many = `${one}s`) => `${num(n)} ${n === 1 ? one : many}`;
export const pct = (part, whole) => (whole > 0 ? Math.round((part / whole) * 100) : 0);
export const sentence = (s) => `${s[0].toUpperCase()}${s.slice(1)}.`;

export const perTick = (ms) => `${ms.toFixed(ms < 10 ? 1 : 0)} ms per tick`;

export function cores(millicores) {
  return `${(millicores / 1000).toFixed(millicores >= 995 ? 1 : 2)} cores`;
}

export function bytes(b) {
  return b >= 1024 ** 3 ? `${(b / 1024 ** 3).toFixed(1)} GiB` : `${Math.round(b / 1024 ** 2)} MiB`;
}

export function age(seconds) {
  const s = Math.max(0, Math.floor(seconds));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  return h < 24 ? `${h}h ${m % 60}m` : `${Math.floor(h / 24)}d ${h % 24}h`;
}

const time = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const day = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short" });

export function clock(iso, now = new Date()) {
  const at = new Date(iso);
  const today = at.toDateString() === now.toDateString();
  return today ? time.format(at) : `${day.format(at)} ${time.format(at).slice(0, 5)}`;
}

export function shortName(x) {
  return x.key || (x.name.startsWith(`${x.group}-`) ? x.name.slice(x.group.length + 1) : x.name);
}

export const places = (x) => x.playableSlots || x.slots;
