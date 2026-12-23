const LISTS = ["topology", "matches", "players", "events"];
const DETAILS = ["server", "proxy", "group", "proxygroup", "world"];

function decode(part) {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
}

// ns is null for an address that names none of the user's namespaces.
export function parse(hash, namespaces) {
  const parts = hash.replace(/^#?\/?/, "").split("/").filter(Boolean).map(decode);
  const ns = namespaces.includes(parts[0]) ? parts.shift() : null;
  const [page, name] = parts;
  if (DETAILS.includes(page) && name) return { ns, page, name };
  return { ns, page: LISTS.includes(page) ? page : "network", name: "" };
}

// Always with the namespace, so that a link means the same to a user with
// other networks.
export function href({ ns, page, name }) {
  const parts = [ns];
  if (page !== "network") parts.push(page);
  if (name) parts.push(name);
  return `#/${parts.map(encodeURIComponent).join("/")}`;
}
