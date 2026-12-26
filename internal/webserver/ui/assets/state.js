import { age, bytes, pct, plural } from "./format.js";

export const isProxy = (x) => !("phase" in x);
export const isProxyGroup = (g) => !("kind" in g);
export const groupPageOf = (g) => (isProxyGroup(g) ? "proxygroup" : "group");
export const heapShare = (x) => pct(x.heapUsedBytes, x.heapMaxBytes);
export const cpuShare = (x) => (x.usage.podsMeasured ? pct(x.usage.cpuUsedMillicores, x.usage.cpuLimitMillicores) : 0);
export const memoryShare = (x) => (x.usage.podsMeasured ? pct(x.usage.memoryUsedBytes, x.usage.memoryLimitBytes) : 0);

const OK = { level: "ok", word: "", say: "" };

// The first rule that holds decides. `say` continues a sentence that starts
// with the instance's name.
export function health(x) {
  if (x.unschedulable) {
    const asks = x.usage.memoryRequestedBytes ? `, it asks for ${bytes(x.usage.memoryRequestedBytes)} of memory` : "";
    return { level: "bad", word: "No node fits", say: `cannot start, no node has room for it${asks}` };
  }
  if (x.phase === "Failed") return { level: "bad", word: "Failed", say: "has failed" };
  if (x.silent) return { level: "warn", word: "No report", say: "has stopped reporting" };
  if (x.phase === "Terminating") return { level: "busy", word: "Stopping", say: "is stopping" };
  if (x.phase === "Finished") return { level: "busy", word: "Finished", say: "has finished its round" };
  if (x.retiring || x.draining) {
    return { level: "busy", word: "Retiring", say: x.players ? `is retiring, ${plural(x.players, "player")} still on it` : "is retiring" };
  }
  if (x.lostReady) return { level: "warn", word: "Not ready", say: "was ready before and takes no new players now" };
  if (!x.ready && isProxy(x)) return { level: "busy", word: "Not ready", say: "takes no players yet" };
  if (!x.ready) return { level: "busy", word: "Starting", say: `has been starting for ${age(x.ageSeconds)}` };
  if (x.tps > 0 && x.tps < 18) {
    const tps = `${x.tps.toFixed(1)} TPS`;
    return { level: x.tps < 15 ? "bad" : "warn", word: tps, say: `runs at ${tps} with ${plural(x.players, "player")}` };
  }
  if (heapShare(x) >= 90) return { level: "warn", word: `Heap ${heapShare(x)}%`, say: `uses ${heapShare(x)}% of its heap` };
  if (cpuShare(x) >= 97) return { level: "warn", word: `CPU ${cpuShare(x)}%`, say: `uses ${cpuShare(x)}% of its CPU limit` };
  if (x.joinsClosed) return { level: "note", word: "Closed", say: "takes no new players" };
  if (x.held) return { level: "note", word: "Held", say: "is held, scaling leaves it alone" };
  if (x.stale) return { level: "note", word: "Outdated", say: "runs an earlier version of its group's settings" };
  return OK;
}

// Condition type: the status that is a problem, and how bad it is.
export const PROBLEMS = {
  Accepted: ["False", "bad"],
  Degraded: ["True", "bad"],
  ForwardingSecretResolved: ["False", "bad"],
  BackingOff: ["True", "warn"],
  Bedrock: ["False", "warn"],
  ForwardingSecretRotationPending: ["True", "warn"],
  GameConflict: ["True", "warn"],
  GamesHosted: ["False", "warn"],
  MatchesWaiting: ["False", "warn"],
  OrdinalBlocked: ["True", "warn"],
  ReadinessDiverged: ["True", "warn"],
  RescueWindowShort: ["True", "warn"],
  SoftwareReady: ["False", "warn"],
  StorageResize: ["False", "warn"],
  Voice: ["False", "warn"],
};

// Condition types that describe normal work, or that no group carries.
export const ORDINARY = ["Ready", "ScalingLimited", "ChangingOver", "Progressing", "NodeDraining", "HeapMismatch", "SoftwareTested"];

export function problems(conditions) {
  return conditions
    .filter((c) => PROBLEMS[c.type]?.[0] === c.status && c.reason !== "Preparing")
    .map((c) => ({ level: PROBLEMS[c.type][1], type: c.type, text: c.message || c.reason || c.type }));
}

const RANK = { bad: 0, warn: 1 };

export function issuesOf(snap) {
  const out = problems(snap.network.conditions).map((p) => ({ ...p, page: "network", name: snap.network.name }));
  for (const g of [...snap.proxyGroups, ...snap.serverGroups]) {
    out.push(...problems(g.conditions).map((p) => ({ ...p, page: groupPageOf(g), name: g.name })));
  }
  for (const x of [...snap.proxies, ...snap.servers]) {
    const { level, say } = health(x);
    if (level in RANK) out.push({ level, text: say, page: isProxy(x) ? "proxy" : "server", name: x.name });
  }
  return out.sort((a, b) => RANK[a.level] - RANK[b.level]);
}

export const worst = (issues) => (issues.length ? issues[0].level : "ok");
