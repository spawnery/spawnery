const LISTS = ["topology", "matches", "players", "events"];
const DETAILS = ["server", "proxy", "group"];

function decode(part) {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
}

// The address names the namespace only for a user with more than one network.
export function parse(hash, namespaces) {
  const parts = hash.replace(/^#?\/?/, "").split("/").filter(Boolean).map(decode);
  const ns = namespaces.length > 1 && namespaces.includes(parts[0]) ? parts.shift() : null;
  const [page, name] = parts;
  if (DETAILS.includes(page) && name) return { ns, page, name };
  return { ns, page: LISTS.includes(page) ? page : "network", name: "" };
}

export function href({ ns, page, name }, namespaces) {
  const parts = namespaces.length > 1 && ns ? [ns] : [];
  if (page !== "network") parts.push(page);
  if (name) parts.push(name);
  return `#/${parts.map(encodeURIComponent).join("/")}`;
}
