import {
  deleteMember,
  endMatch,
  forceStopInstance,
  getMe,
  openNetworkEvents,
  resetGroupScale,
  retireInstance,
  scaleGroup,
  startMatch,
  startMember,
  stopServer,
  unretireServer,
} from "./api.js";
import { createConsoleDrawer } from "./console.js";

const THEME_KEY = "spawnery.ui.theme";
const NETWORK_KEY = "spawnery.ui.network";
const MAX_EVENTS = 500;

const state = {
  me: null,
  namespace: "",
  snapshot: null,
  events: [],
  activeTab: "fleet",
  filter: "",
  eventGroupFilter: "",
  eventWarningsOnly: false,
  sseHandle: null,
  modalOpen: false,
};

const els = {
  networkSelect: document.getElementById("network-select"),
  sseDot: document.getElementById("sse-dot"),
  sseLabel: document.getElementById("sse-label"),
  totalPlayers: document.getElementById("total-players"),
  totalServers: document.getElementById("total-servers"),
  totalProxies: document.getElementById("total-proxies"),
  totalCpuFill: document.getElementById("total-cpu-fill"),
  totalCpuText: document.getElementById("total-cpu-text"),
  totalMemFill: document.getElementById("total-mem-fill"),
  totalMemText: document.getElementById("total-mem-text"),
  themeToggle: document.getElementById("theme-toggle"),
  userName: document.getElementById("user-name"),
  capList: document.getElementById("cap-list"),
  globalFilter: document.getElementById("global-filter"),
  statusBanner: document.getElementById("status-banner"),
  panelFleet: document.getElementById("panel-fleet"),
  panelMatches: document.getElementById("panel-matches"),
  panelEvents: document.getElementById("panel-events"),
  modalBackdrop: document.getElementById("modal-backdrop"),
  modalTitle: document.getElementById("modal-title"),
  modalBody: document.getElementById("modal-body"),
  modalFoot: document.getElementById("modal-foot"),
  modalClose: document.getElementById("modal-close"),
  toastStack: document.getElementById("toast-stack"),
};

function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null || v === false) {
        continue;
      }
      if (k === "className") {
        node.className = v;
      } else if (k === "text") {
        node.textContent = String(v);
      } else if (k.startsWith("on") && typeof v === "function") {
        node.addEventListener(k.slice(2).toLowerCase(), v);
      } else if (v === true) {
        node.setAttribute(k, "");
      } else {
        node.setAttribute(k, String(v));
      }
    }
  }
  for (const child of children) {
    if (child === undefined || child === null || child === false) {
      continue;
    }
    if (typeof child === "string" || typeof child === "number") {
      node.appendChild(document.createTextNode(String(child)));
    } else if (Array.isArray(child)) {
      for (const item of child) {
        if (item) {
          node.appendChild(item);
        }
      }
    } else {
      node.appendChild(child);
    }
  }
  return node;
}

function clearNode(node) {
  while (node.firstChild) {
    node.removeChild(node.firstChild);
  }
}

function showToast(message, kind = "ok") {
  const toast = el("div", { className: `toast ${kind}`, text: message });
  els.toastStack.appendChild(toast);
  window.setTimeout(() => {
    if (toast.parentNode) {
      toast.parentNode.removeChild(toast);
    }
  }, 4200);
}

function setBanner(message) {
  if (!message) {
    els.statusBanner.classList.add("hidden");
    els.statusBanner.textContent = "";
    return;
  }
  els.statusBanner.textContent = message;
  els.statusBanner.classList.remove("hidden");
}

const consoleDrawer = createConsoleDrawer({ onToast: showToast });

function currentNetworkAccess() {
  if (!state.me || !Array.isArray(state.me.networks)) {
    return null;
  }
  return state.me.networks.find((n) => n.namespace === state.namespace) || null;
}

function hasCap(role) {
  const net = currentNetworkAccess();
  if (!net || !Array.isArray(net.capabilities)) {
    return false;
  }
  return net.capabilities.includes(role);
}

function isExecuteEnabled() {
  if (state.snapshot && state.snapshot.network) {
    return Boolean(state.snapshot.network.executeEnabled);
  }
  const net = currentNetworkAccess();
  return Boolean(net && net.executeEnabled);
}

/* Formatters */

function fmtCPU(milli) {
  if (!milli || milli <= 0) {
    return "0m";
  }
  if (milli >= 1000) {
    return `${(milli / 1000).toFixed(2)}c`;
  }
  return `${Math.round(milli)}m`;
}

function fmtBytes(bytes) {
  if (!bytes || bytes <= 0) {
    return "0B";
  }
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx += 1;
  }
  const digits = val >= 100 || idx === 0 ? 0 : 1;
  return `${val.toFixed(digits)}${units[idx]}`;
}

function fmtAge(sec) {
  if (!sec || sec < 0) {
    return "0s";
  }
  if (sec < 60) {
    return `${sec}s`;
  }
  const mins = Math.floor(sec / 60);
  if (mins < 60) {
    return `${mins}m`;
  }
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) {
    return `${hrs}h${mins % 60}m`;
  }
  const days = Math.floor(hrs / 24);
  return `${days}d${hrs % 24}h`;
}

function fmtClock(iso) {
  if (!iso) {
    return "-";
  }
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return iso;
  }
  return d.toLocaleTimeString([], { hour12: false });
}

function fmtUntil(unixSec) {
  if (!unixSec) {
    return "";
  }
  const diff = Math.max(0, Math.round(unixSec - Date.now() / 1000));
  if (diff <= 0) {
    return "expiring";
  }
  return `for ${fmtAge(diff)}`;
}

function isMeasured(metricsAvailable, u) {
  return Boolean(metricsAvailable && u && u.podsMeasured > 0);
}

function hasHardLimit(limit, unlimited) {
  return Boolean(!unlimited && limit > 0);
}

function usageTooltip({ used, requested, limit, unlimited, pods, podsMeasured }, metricsAvailable, fmt) {
  const parts = [];
  if (!metricsAvailable) {
    parts.push("metrics.k8s.io unavailable");
  } else if (!(podsMeasured > 0)) {
    parts.push("waiting for first metrics sample");
  } else {
    const partial = pods > 0 && podsMeasured < pods ? ` (${podsMeasured}/${pods} pods measured)` : "";
    parts.push(`${fmt(used)} used${partial}`);
  }
  if (hasHardLimit(limit, unlimited)) {
    parts.push(`limit ${fmt(limit)}`);
  } else if (unlimited) {
    parts.push("no limit");
  }
  if (requested > 0) {
    parts.push(`requested ${fmt(requested)}`);
  }
  return parts.join(" · ");
}

function barTone(pct) {
  if (pct >= 90) {
    return "crit";
  }
  if (pct >= 75) {
    return "warn";
  }
  return "";
}

function makeBarCell(usedText, maxText, pct, { greenDefault = false, allowAlarm = true, title = "" } = {}) {
  const tone = allowAlarm ? barTone(pct) || (greenDefault ? "green" : "") : greenDefault ? "green" : "";
  const fill = el("div", { className: `bar-fill ${tone}`.trim() });
  fill.style.width = `${Math.max(0, Math.min(100, pct))}%`;
  const label = maxText ? `${usedText} / ${maxText}` : usedText;
  return el(
    "div",
    { className: "bar-cell", title: title || undefined },
    el("span", { className: "bar-text", text: label }),
    el("div", { className: "bar-track" }, fill)
  );
}

function renderResourceCell(u, metricsAvailable, kind) {
  const isCPU = kind === "cpu";
  const used = (isCPU ? u?.cpuUsedMillicores : u?.memoryUsedBytes) || 0;
  const requested = (isCPU ? u?.cpuRequestedMillicores : u?.memoryRequestedBytes) || 0;
  const limit = (isCPU ? u?.cpuLimitMillicores : u?.memoryLimitBytes) || 0;
  const unlimited = Boolean(isCPU ? u?.cpuUnlimited : u?.memoryUnlimited);
  const pods = u?.pods || 0;
  const podsMeasured = u?.podsMeasured || 0;
  const fmt = isCPU ? fmtCPU : fmtBytes;

  const hard = hasHardLimit(limit, unlimited);
  const measured = isMeasured(metricsAvailable, u);
  const title = usageTooltip({ used, requested, limit, unlimited, pods, podsMeasured }, metricsAvailable, fmt);

  if (measured && hard) {
    const pct = Math.min(100, Math.round((used / limit) * 100));
    return makeBarCell(fmt(used), fmt(limit), pct, { allowAlarm: true, title });
  }
  if (measured) {
    const pct = requested > 0 ? Math.min(100, Math.round((used / requested) * 100)) : 0;
    const label = requested > 0 ? `${fmt(used)} (req ${fmt(requested)})` : fmt(used);
    return makeBarCell(label, "", pct, { allowAlarm: false, title });
  }
  const label = hard ? `– / ${fmt(limit)}` : requested > 0 ? `– (req ${fmt(requested)})` : "–";
  return makeBarCell(label, "", 0, { allowAlarm: false, title });
}

function makePill(text, tone = "muted") {
  return el("span", { className: `pill pill-${tone}`, text });
}

function phaseTone(p) {
  switch ((p || "").toLowerCase()) {
    case "ready":
    case "open":
    case "running":
      return "green";
    case "starting":
    case "scaling":
    case "draining":
    case "retiring":
      return "yellow";
    case "degraded":
    case "failed":
    case "unschedulable":
      return "red";
    default:
      return "muted";
  }
}

/* Theme */

function applyTheme(theme) {
  const normalized = theme === "latte" ? "latte" : "mocha";
  document.documentElement.dataset.theme = normalized;
  els.themeToggle.textContent = normalized;
  try {
    window.localStorage.setItem(THEME_KEY, normalized);
  } catch {
    // Ignore storage errors.
  }
}

function initTheme() {
  let saved = "mocha";
  try {
    saved = window.localStorage.getItem(THEME_KEY) || "mocha";
  } catch {
    saved = "mocha";
  }
  applyTheme(saved);
  els.themeToggle.addEventListener("click", () => {
    const next = document.documentElement.dataset.theme === "mocha" ? "latte" : "mocha";
    applyTheme(next);
  });
}

/* Modal */

function closeModal() {
  state.modalOpen = false;
  els.modalBackdrop.classList.add("hidden");
  clearNode(els.modalBody);
  clearNode(els.modalFoot);
}

function openModal({ title, bodyNodes, actions }) {
  state.modalOpen = true;
  els.modalTitle.textContent = title;
  clearNode(els.modalBody);
  clearNode(els.modalFoot);
  for (const node of bodyNodes) {
    if (node) {
      els.modalBody.appendChild(node);
    }
  }
  for (const act of actions) {
    const btn = el("button", {
      type: "button",
      className: `btn ${act.variant || ""}`.trim(),
      text: act.label,
      onClick: async () => {
        if (act.onClick) {
          btn.disabled = true;
          try {
            const shouldClose = await act.onClick();
            if (shouldClose !== false) {
              closeModal();
            }
          } finally {
            btn.disabled = false;
          }
        } else {
          closeModal();
        }
      },
    });
    els.modalFoot.appendChild(btn);
  }
  els.modalBackdrop.classList.remove("hidden");
}

function confirmDestructive({ title, description, target, playerCount, confirmLabel, onConfirm }) {
  const playersLine =
    typeof playerCount === "number"
      ? `Current players on ${target}: ${playerCount}.`
      : `Target: ${target}.`;

  openModal({
    title,
    bodyNodes: [
      el("div", { className: "modal-warn", text: playersLine }),
      el("p", { text: description }),
    ],
    actions: [
      { label: "Cancel", variant: "btn-ghost" },
      {
        label: confirmLabel,
        variant: "btn-danger",
        onClick: async () => {
          await onConfirm();
          return true;
        },
      },
    ],
  });
}

/* Action dialogs */

function openScaleDialog(group) {
  const replicasInput = el("input", {
    type: "number",
    min: "0",
    max: group.maxReplicas > 0 ? String(group.maxReplicas) : "100",
    value: String(group.pinned ? group.pinnedReplicas : group.replicas),
  });
  const durationSelect = el(
    "select",
    null,
    el("option", { value: "900", text: "15 minutes" }),
    el("option", { value: "3600", text: "1 hour", selected: true }),
    el("option", { value: "14400", text: "4 hours" }),
    el("option", { value: "43200", text: "12 hours" }),
    el("option", { value: "86400", text: "24 hours" }),
    el("option", { value: "604800", text: "7 days" })
  );

  const hint =
    group.maxReplicas > 0
      ? `Allowed range: 0 to ${group.maxReplicas} replicas.`
      : "Pin the group replica count temporarily.";

  openModal({
    title: `Scale ${group.name}`,
    bodyNodes: [
      el("p", { text: hint }),
      el(
        "div",
        { className: "field-grid" },
        el("div", { className: "field" }, el("label", { text: "Replicas" }), replicasInput),
        el("div", { className: "field" }, el("label", { text: "Duration" }), durationSelect)
      ),
    ],
    actions: [
      { label: "Cancel", variant: "btn-ghost" },
      {
        label: "Apply pin",
        variant: "btn-accent",
        onClick: async () => {
          const replicas = Number.parseInt(replicasInput.value, 10);
          const durationSeconds = Number.parseInt(durationSelect.value, 10);
          if (Number.isNaN(replicas) || replicas < 0) {
            showToast("Replicas must be a non-negative integer", "err");
            return false;
          }
          const runPin = async () => {
            try {
              await scaleGroup(state.namespace, group.name, replicas, durationSeconds);
              showToast(`Pinned ${group.name} to ${replicas} replicas`);
            } catch (err) {
              showToast(err.message, "err");
            }
          };
          if (replicas === 0) {
            closeModal();
            confirmDestructive({
              title: `Scale ${group.name} to 0`,
              description: "Scaling this group to 0 will drain and remove all running servers in the group.",
              target: group.name,
              playerCount: group.onlinePlayers || 0,
              confirmLabel: "Scale to 0",
              onConfirm: runPin,
            });
            return false;
          }
          await runPin();
          return true;
        },
      },
    ],
  });
}

function openStartMemberDialog(group) {
  const keyInput = el("input", { type: "text", placeholder: "e.g. world-alpha" });
  const cpuReq = el("input", { type: "text", placeholder: "e.g. 500m" });
  const cpuLim = el("input", { type: "text", placeholder: group.memberResources?.maxCpu || "e.g. 2" });
  const memReq = el("input", { type: "text", placeholder: "e.g. 1Gi" });
  const memLim = el("input", { type: "text", placeholder: group.memberResources?.maxMemory || "e.g. 2Gi" });
  const heapInput = el("input", { type: "text", placeholder: "e.g. 1536Mi" });

  const body = [
    el("div", { className: "field" }, el("label", { text: "Member key" }), keyInput),
  ];

  if (group.memberResources) {
    body.push(
      el(
        "div",
        { className: "field-grid" },
        el("div", { className: "field" }, el("label", { text: "CPU request (optional)" }), cpuReq),
        el("div", { className: "field" }, el("label", { text: "CPU limit (optional)" }), cpuLim),
        el("div", { className: "field" }, el("label", { text: "Memory request (optional)" }), memReq),
        el("div", { className: "field" }, el("label", { text: "Memory limit (optional)" }), memLim),
        el("div", { className: "field" }, el("label", { text: "Heap (optional)" }), heapInput)
      )
    );
  }

  openModal({
    title: `Start member in ${group.name}`,
    bodyNodes: body,
    actions: [
      { label: "Cancel", variant: "btn-ghost" },
      {
        label: "Start member",
        variant: "btn-accent",
        onClick: async () => {
          const key = keyInput.value.trim();
          if (!key) {
            showToast("Member key is required", "err");
            return false;
          }
          let resources = null;
          if (group.memberResources) {
            const r = {
              cpuRequest: cpuReq.value.trim(),
              cpuLimit: cpuLim.value.trim(),
              memoryRequest: memReq.value.trim(),
              memoryLimit: memLim.value.trim(),
              heap: heapInput.value.trim(),
            };
            if (Object.values(r).some(Boolean)) {
              resources = r;
            }
          }
          try {
            const res = await startMember(state.namespace, group.name, key, resources);
            const msg = res.alreadyRunning
              ? `${res.name} is already running`
              : `Started ${res.name}`;
            showToast(msg);
            return true;
          } catch (err) {
            showToast(err.message, "err");
            return false;
          }
        },
      },
    ],
  });
}

function openDeleteWorldDialog(group, servers) {
  const keyInput = el("input", { type: "text", placeholder: "Member key to delete" });
  const runningKeys = servers.map((s) => s.key).filter(Boolean);
  if (runningKeys.length > 0) {
    keyInput.value = runningKeys[0];
  }

  openModal({
    title: `Delete world in ${group.name}`,
    bodyNodes: [
      el("p", { text: "Enter the on-demand member key whose server and stored world should be deleted." }),
      el("div", { className: "field" }, el("label", { text: "Member key" }), keyInput),
    ],
    actions: [
      { label: "Cancel", variant: "btn-ghost" },
      {
        label: "Continue",
        variant: "btn-danger",
        onClick: async () => {
          const key = keyInput.value.trim();
          if (!key) {
            showToast("Member key is required", "err");
            return false;
          }
          const matching = servers.find((s) => s.key === key);
          const players = matching ? matching.players : 0;
          closeModal();
          confirmDestructive({
            title: `Delete world "${key}"`,
            description: `This stops the server (if running) and permanently deletes the synced world for key "${key}" in ${group.name}.`,
            target: `${group.name}/${key}`,
            playerCount: players,
            confirmLabel: "Delete world",
            onConfirm: async () => {
              try {
                const res = await deleteMember(state.namespace, group.name, key);
                showToast(`Deleted ${res.name}${res.worldDeleted ? " and its world" : ""}`);
              } catch (err) {
                showToast(err.message, "err");
              }
            },
          });
          return false;
        },
      },
    ],
  });
}

function openStartMatchDialog() {
  const games = [];
  if (state.snapshot && Array.isArray(state.snapshot.serverGroups)) {
    for (const g of state.snapshot.serverGroups) {
      for (const game of g.games || []) {
        if (!games.includes(game.name)) {
          games.push(game.name);
        }
      }
    }
  }

  const gameField =
    games.length > 0
      ? el(
          "select",
          null,
          ...games.map((name) => el("option", { value: name, text: name }))
        )
      : el("input", { type: "text", placeholder: "Game name" });

  const attrsInput = el("input", {
    type: "text",
    placeholder: "key=value, map=oasis (optional)",
  });

  openModal({
    title: "Start match",
    bodyNodes: [
      el("div", { className: "field" }, el("label", { text: "Game" }), gameField),
      el("div", { className: "field" }, el("label", { text: "Attributes (comma-separated k=v)" }), attrsInput),
    ],
    actions: [
      { label: "Cancel", variant: "btn-ghost" },
      {
        label: "Start match",
        variant: "btn-accent",
        onClick: async () => {
          const game = gameField.value.trim();
          if (!game) {
            showToast("Game is required", "err");
            return false;
          }
          const attributes = {};
          const rawAttrs = attrsInput.value.trim();
          if (rawAttrs) {
            for (const pair of rawAttrs.split(",")) {
              const idx = pair.indexOf("=");
              if (idx <= 0) {
                continue;
              }
              const k = pair.slice(0, idx).trim();
              const v = pair.slice(idx + 1).trim();
              if (k) {
                attributes[k] = v;
              }
            }
          }
          try {
            const res = await startMatch(state.namespace, game, attributes);
            showToast(`Started match ${res.game} #${res.number} on ${res.server}`);
            return true;
          } catch (err) {
            showToast(err.message, "err");
            return false;
          }
        },
      },
    ],
  });
}

/* Rendering */

function renderTopbar() {
  const snap = state.snapshot;
  const access = currentNetworkAccess();

  els.userName.textContent = (state.me && state.me.user) || "-";
  clearNode(els.capList);
  for (const cap of (access && access.capabilities) || []) {
    const tone = cap === "console" ? "accent" : cap === "operate" ? "blue" : "muted";
    els.capList.appendChild(makePill(cap, tone));
  }

  if (!snap) {
    els.totalPlayers.textContent = "-";
    els.totalServers.textContent = "-";
    els.totalProxies.textContent = "-";
    els.totalCpuText.textContent = "-";
    els.totalMemText.textContent = "-";
    els.totalCpuFill.style.width = "0%";
    els.totalMemFill.style.width = "0%";
    els.totalCpuFill.className = "mini-bar-fill";
    els.totalMemFill.className = "mini-bar-fill";
    if (els.totalCpuText.parentElement) {
      els.totalCpuText.parentElement.title = "";
    }
    if (els.totalMemText.parentElement) {
      els.totalMemText.parentElement.title = "";
    }
    return;
  }

  els.totalPlayers.textContent = String(snap.totals.players);
  els.totalServers.textContent = `${snap.totals.readyServers}/${snap.totals.servers}`;
  els.totalProxies.textContent = `${snap.totals.readyProxies}/${snap.totals.proxies}`;

  const total = snap.total || {};
  const measured = isMeasured(snap.metricsAvailable, snap.total);
  const pods = total.pods || 0;
  const podsMeasured = total.podsMeasured || 0;

  const topResources = [
    {
      fill: els.totalCpuFill,
      text: els.totalCpuText,
      used: total.cpuUsedMillicores || 0,
      req: total.cpuRequestedMillicores || 0,
      lim: total.cpuLimitMillicores || 0,
      unlim: Boolean(total.cpuUnlimited),
      fmt: fmtCPU,
    },
    {
      fill: els.totalMemFill,
      text: els.totalMemText,
      used: total.memoryUsedBytes || 0,
      req: total.memoryRequestedBytes || 0,
      lim: total.memoryLimitBytes || 0,
      unlim: Boolean(total.memoryUnlimited),
      fmt: fmtBytes,
    },
  ];

  for (const r of topResources) {
    const hard = hasHardLimit(r.lim, r.unlim);
    if (measured) {
      const denom = hard ? r.lim : r.req;
      const pct = denom > 0 ? Math.min(100, Math.round((r.used / denom) * 100)) : 0;
      const tone = hard ? barTone(pct) : "";
      r.fill.style.width = `${pct}%`;
      r.fill.className = `mini-bar-fill ${tone}`.trim();
      r.text.textContent = hard ? `${r.fmt(r.used)} / ${r.fmt(r.lim)}` : r.fmt(r.used);
    } else {
      r.fill.style.width = "0%";
      r.fill.className = "mini-bar-fill";
      r.text.textContent = snap.metricsAvailable ? "–" : "n/a";
    }
    if (r.text.parentElement) {
      r.text.parentElement.title = usageTooltip(
        {
          used: r.used,
          requested: r.req,
          limit: r.lim,
          unlimited: r.unlim,
          pods,
          podsMeasured,
        },
        snap.metricsAvailable,
        r.fmt
      );
    }
  }
}

function matchesSearch(...fields) {
  const q = state.filter.trim().toLowerCase();
  if (!q) {
    return true;
  }
  return fields.some((f) => f && String(f).toLowerCase().includes(q));
}

function renderProxyGroupCard(group, proxies, metricsAvailable) {
  const canLogs = hasCap("logs");
  const canOperate = hasCap("operate");
  const canConsole = hasCap("console");
  const execOn = isExecuteEnabled();

  const headerPills = [makePill(group.phase || "Unknown", phaseTone(group.phase))];
  if (group.changeover) {
    headerPills.push(makePill(`changeover: ${group.changeover}`, "yellow"));
  }
  if (group.changeoverStage > 0) {
    headerPills.push(makePill(`stage ${group.changeoverStage}`, "muted"));
  }

  const subParts = [];
  if (group.displayName) {
    subParts.push(group.displayName);
  }
  if (group.software) {
    subParts.push(group.software);
  }
  if (group.address) {
    subParts.push(group.address);
  }
  if (group.voiceAddress) {
    subParts.push(`voice: ${group.voiceAddress}`);
  }

  const stats = el(
    "div",
    { className: "stats-row" },
    el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "ready" }), el("span", { className: "stat-v", text: `${group.readyReplicas}/${group.replicas}` })),
    el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "players" }), el("span", { className: "stat-v", text: String(group.connectedPlayers) }))
  );
  if (isMeasured(metricsAvailable, group.usage)) {
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "cpu" }), el("span", { className: "stat-v", text: fmtCPU(group.usage.cpuUsedMillicores) }))
    );
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "ram" }), el("span", { className: "stat-v", text: fmtBytes(group.usage.memoryUsedBytes) }))
    );
  }

  const tbody = el("tbody");
  for (const p of proxies) {
    const pills = [];
    if (p.ready) {
      pills.push(makePill("Ready", "green"));
    } else {
      pills.push(makePill("NotReady", "yellow"));
    }
    if (p.retiring) {
      pills.push(makePill("Retiring", "yellow"));
    }
    if (p.draining) {
      pills.push(makePill("Draining", "yellow"));
    }
    if (p.acceptsTransfers) {
      pills.push(makePill("Transfers", "blue"));
    }

    const actions = el("div", { className: "row-actions" });
    if (canLogs) {
      actions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Console",
          onClick: () =>
            consoleDrawer.open({
              namespace: state.namespace,
              name: p.name,
              role: "proxy",
              canConsole,
              executeEnabled: execOn,
            }),
        })
      );
    }
    if (canOperate && !p.retiring && !p.draining) {
      actions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Retire",
          onClick: async () => {
            try {
              await retireInstance(state.namespace, p.name);
              showToast(`Retiring ${p.name}`);
            } catch (err) {
              showToast(err.message, "err");
            }
          },
        })
      );
    }
    if (canConsole) {
      actions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-danger",
          text: "Force stop",
          onClick: () =>
            confirmDestructive({
              title: `Force stop ${p.name}`,
              description: "This deletes the proxy pod immediately and disconnects players currently routed through it.",
              target: p.name,
              playerCount: p.players || 0,
              confirmLabel: "Force stop",
              onConfirm: async () => {
                try {
                  await forceStopInstance(state.namespace, p.name);
                  showToast(`Force-stopped ${p.name}`);
                } catch (err) {
                  showToast(err.message, "err");
                }
              },
            }),
        })
      );
    }

    const heapPct = p.heapMaxBytes > 0 ? Math.min(100, Math.round((p.heapUsedBytes / p.heapMaxBytes) * 100)) : 0;

    tbody.appendChild(
      el(
        "tr",
        null,
        el(
          "td",
          null,
          el("span", { className: "instance-name", text: p.name }),
          p.serverVersion ? el("span", { className: "instance-meta", text: p.serverVersion }) : null
        ),
        el("td", null, el("div", { className: "pills" }, pills)),
        el("td", { text: p.slots > 0 ? `${p.players}/${p.slots}` : String(p.players) }),
        el("td", null, renderResourceCell(p.usage, metricsAvailable, "cpu")),
        el("td", null, renderResourceCell(p.usage, metricsAvailable, "mem")),
        el("td", null, p.heapMaxBytes > 0 ? makeBarCell(fmtBytes(p.heapUsedBytes), fmtBytes(p.heapMaxBytes), heapPct, { greenDefault: true }) : el("span", { className: "bar-text", text: "-" })),
        el("td", { text: p.node || "-" }),
        el("td", { text: fmtAge(p.ageSeconds) }),
        el("td", null, actions)
      )
    );
  }

  const tableBlock =
    proxies.length > 0
      ? el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "zen-table" },
            el(
              "thead",
              null,
              el(
                "tr",
                null,
                el("th", { text: "Proxy" }),
                el("th", { text: "State" }),
                el("th", { text: "Players" }),
                el("th", { text: "CPU" }),
                el("th", { text: "RAM" }),
                el("th", { text: "Heap" }),
                el("th", { text: "Node" }),
                el("th", { text: "Age" }),
                el("th", { text: "Actions" })
              )
            ),
            tbody
          )
        )
      : el("div", { className: "empty-state", text: "No matching proxies in this group." });

  return el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-head" },
      el(
        "div",
        null,
        el("div", { className: "card-title-row" }, el("h3", { className: "card-title", text: group.name }), headerPills),
        subParts.length > 0 ? el("div", { className: "card-sub", text: subParts.join(" · ") }) : null
      )
    ),
    stats,
    tableBlock
  );
}

function renderServerGroupCard(group, servers, metricsAvailable) {
  const canLogs = hasCap("logs");
  const canOperate = hasCap("operate");
  const canConsole = hasCap("console");
  const execOn = isExecuteEnabled();
  const isEphemeral = group.kind === "Ephemeral";
  const isOnDemand = group.kind === "OnDemand";

  const headerPills = [
    makePill(group.kind || "ServerGroup", "accent"),
    makePill(group.phase || "Unknown", phaseTone(group.phase)),
  ];
  if (group.routingStrategy) {
    headerPills.push(makePill(group.routingStrategy, "muted"));
  }
  if (group.changeover) {
    headerPills.push(makePill(`changeover: ${group.changeover}`, "yellow"));
  }
  if (group.changeoverStage > 0) {
    headerPills.push(makePill(`stage ${group.changeoverStage}`, "muted"));
  }

  const cardActions = el("div", { className: "card-actions" });
  if (canOperate && isEphemeral) {
    cardActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Scale",
        onClick: () => openScaleDialog(group),
      })
    );
    if (group.pinned || group.boostedReplicas > 0) {
      cardActions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-ghost",
          text: "Reset",
          onClick: async () => {
            try {
              await resetGroupScale(state.namespace, group.name);
              showToast(`Reset scale override on ${group.name}`);
            } catch (err) {
              showToast(err.message, "err");
            }
          },
        })
      );
    }
  }
  if (canOperate && isOnDemand) {
    cardActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-accent",
        text: "Start member",
        onClick: () => openStartMemberDialog(group),
      })
    );
    cardActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Delete world",
        onClick: () => openDeleteWorldDialog(group, servers),
      })
    );
  }

  const subParts = [];
  if (group.displayName) {
    subParts.push(group.displayName);
  }
  if (group.software) {
    subParts.push(group.software);
  }

  const replicaBounds =
    group.maxReplicas > 0
      ? ` (${group.minReplicas}-${group.maxReplicas})`
      : group.maxInstances > 0
        ? ` (max ${group.maxInstances})`
        : "";

  const stats = el(
    "div",
    { className: "stats-row" },
    el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "ready" }), el("span", { className: "stat-v", text: `${group.readyReplicas}/${group.replicas}${replicaBounds}` })),
    el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "players" }), el("span", { className: "stat-v", text: String(group.onlinePlayers) })),
    el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "free slots" }), el("span", { className: "stat-v", text: String(group.freeSlots) }))
  );
  if (group.lowestTps > 0) {
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "lowest tps" }), el("span", { className: "stat-v", text: group.lowestTps.toFixed(1) }))
    );
  }
  if (group.hostsMatches) {
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "matches" }), el("span", { className: "stat-v", text: `${group.matches} (${group.freeMatchPlaces} free)` }))
    );
  }
  if (isMeasured(metricsAvailable, group.usage)) {
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "cpu" }), el("span", { className: "stat-v", text: fmtCPU(group.usage.cpuUsedMillicores) }))
    );
    stats.appendChild(
      el("div", { className: "stat-item" }, el("span", { className: "stat-k", text: "ram" }), el("span", { className: "stat-v", text: fmtBytes(group.usage.memoryUsedBytes) }))
    );
  }

  let pinBanner = null;
  if (group.pinned) {
    const untilText = fmtUntil(group.pinnedUntilUnix);
    pinBanner = el(
      "div",
      { className: "pin-banner" },
      el("span", { text: `Pinned at ${group.pinnedReplicas} replicas ${untilText}`.trim() }),
      canOperate
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Reset pin",
            onClick: async () => {
              try {
                await resetGroupScale(state.namespace, group.name);
                showToast(`Reset pin on ${group.name}`);
              } catch (err) {
                showToast(err.message, "err");
              }
            },
          })
        : null
    );
  }

  const tbody = el("tbody");
  for (const s of servers) {
    const pills = [];
    if (s.ready) {
      pills.push(makePill("Ready", "green"));
    } else if (s.phase) {
      pills.push(makePill(s.phase, phaseTone(s.phase)));
    }
    if (s.retiring) {
      pills.push(makePill("Retiring", "yellow"));
    }
    if (s.draining) {
      pills.push(makePill("Draining", "yellow"));
    }
    if (s.held) {
      pills.push(makePill("Held", "blue"));
    }
    if (s.stale) {
      pills.push(makePill("Stale", "yellow"));
    }
    if (s.joinsClosed) {
      pills.push(makePill("Closed", "muted"));
    }
    if (s.unschedulable) {
      pills.push(makePill("Unschedulable", "red"));
    }
    if (s.state) {
      pills.push(makePill(s.state, "accent"));
    }

    const actions = el("div", { className: "row-actions" });
    if (canLogs) {
      actions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Console",
          onClick: () =>
            consoleDrawer.open({
              namespace: state.namespace,
              name: s.name,
              role: "server",
              canConsole,
              executeEnabled: execOn,
            }),
        })
      );
    }
    if (canOperate) {
      if (s.retiring && !s.draining) {
        actions.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Unretire",
            onClick: async () => {
              try {
                await unretireServer(state.namespace, s.name);
                showToast(`Cancelled retirement on ${s.name}`);
              } catch (err) {
                showToast(err.message, "err");
              }
            },
          })
        );
      } else if (!s.retiring && !s.draining) {
        actions.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Retire",
            onClick: async () => {
              try {
                await retireInstance(state.namespace, s.name);
                showToast(`Retiring ${s.name}`);
              } catch (err) {
                showToast(err.message, "err");
              }
            },
          })
        );
      }
      if (isOnDemand) {
        actions.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Stop",
            onClick: async () => {
              try {
                await stopServer(state.namespace, s.name);
                showToast(`Stopping ${s.name}`);
              } catch (err) {
                showToast(err.message, "err");
              }
            },
          })
        );
      }
    }
    if (canConsole) {
      actions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-danger",
          text: "Force stop",
          onClick: () =>
            confirmDestructive({
              title: `Force stop ${s.name}`,
              description: "This terminates the server immediately without waiting for players to drain.",
              target: s.name,
              playerCount: s.players || 0,
              confirmLabel: "Force stop",
              onConfirm: async () => {
                try {
                  await forceStopInstance(state.namespace, s.name);
                  showToast(`Force-stopped ${s.name}`);
                } catch (err) {
                  showToast(err.message, "err");
                }
              },
            }),
        })
      );
    }

    const slotDenom = s.playableSlots > 0 ? s.playableSlots : s.slots;
    const playersText = slotDenom > 0 ? `${s.players}/${slotDenom}` : String(s.players);
    const tpsText = s.tps > 0 ? `${s.tps.toFixed(1)} / ${s.mspt.toFixed(1)}ms` : "-";
    const matchesText = s.matchPlaces > 0 ? `${s.matches || 0}/${s.matchPlaces}` : "-";
    const heapPct = s.heapMaxBytes > 0 ? Math.min(100, Math.round((s.heapUsedBytes / s.heapMaxBytes) * 100)) : 0;

    const metaBits = [];
    if (s.number > 0) {
      metaBits.push(`#${s.number}`);
    }
    if (s.key) {
      metaBits.push(`key:${s.key}`);
    }
    if (s.serverVersion) {
      metaBits.push(s.serverVersion);
    }

    tbody.appendChild(
      el(
        "tr",
        null,
        el(
          "td",
          null,
          el("span", { className: "instance-name", text: s.name }),
          metaBits.length > 0 ? el("span", { className: "instance-meta", text: metaBits.join(" · ") }) : null
        ),
        el("td", null, el("div", { className: "pills" }, pills)),
        el("td", { text: playersText }),
        el("td", { text: tpsText }),
        el("td", null, renderResourceCell(s.usage, metricsAvailable, "cpu")),
        el("td", null, renderResourceCell(s.usage, metricsAvailable, "mem")),
        el("td", null, s.heapMaxBytes > 0 ? makeBarCell(fmtBytes(s.heapUsedBytes), fmtBytes(s.heapMaxBytes), heapPct, { greenDefault: true }) : el("span", { className: "bar-text", text: "-" })),
        el("td", { text: matchesText }),
        el("td", { text: s.node || "-" }),
        el("td", { text: fmtAge(s.ageSeconds) }),
        el("td", null, actions)
      )
    );
  }

  const tableBlock =
    servers.length > 0
      ? el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "zen-table" },
            el(
              "thead",
              null,
              el(
                "tr",
                null,
                el("th", { text: "Server" }),
                el("th", { text: "Status" }),
                el("th", { text: "Players" }),
                el("th", { text: "TPS / MSPT" }),
                el("th", { text: "CPU" }),
                el("th", { text: "RAM" }),
                el("th", { text: "Heap" }),
                el("th", { text: "Matches" }),
                el("th", { text: "Node" }),
                el("th", { text: "Age" }),
                el("th", { text: "Actions" })
              )
            ),
            tbody
          )
        )
      : el("div", { className: "empty-state", text: "No matching servers in this group." });

  return el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-head" },
      el(
        "div",
        null,
        el("div", { className: "card-title-row" }, el("h3", { className: "card-title", text: group.name }), headerPills),
        subParts.length > 0 ? el("div", { className: "card-sub", text: subParts.join(" · ") }) : null
      ),
      cardActions
    ),
    stats,
    pinBanner,
    tableBlock
  );
}

function renderFleetPanel() {
  clearNode(els.panelFleet);
  const snap = state.snapshot;
  if (!snap) {
    els.panelFleet.appendChild(el("div", { className: "empty-state", text: "Waiting for fleet snapshot..." }));
    return;
  }

  const proxiesByGroup = new Map();
  for (const p of snap.proxies || []) {
    if (!proxiesByGroup.has(p.group)) {
      proxiesByGroup.set(p.group, []);
    }
    proxiesByGroup.get(p.group).push(p);
  }

  const serversByGroup = new Map();
  for (const s of snap.servers || []) {
    if (!serversByGroup.has(s.group)) {
      serversByGroup.set(s.group, []);
    }
    serversByGroup.get(s.group).push(s);
  }

  const pgCards = [];
  for (const g of snap.proxyGroups || []) {
    const groupMatches = matchesSearch(g.name, g.displayName, g.phase, g.address, g.software);
    const list = (proxiesByGroup.get(g.name) || []).filter(
      (p) => groupMatches || matchesSearch(p.name, p.group, p.node, p.ready ? "ready" : "notready", p.draining ? "draining" : "", p.retiring ? "retiring" : "")
    );
    if (!state.filter || groupMatches || list.length > 0) {
      pgCards.push(renderProxyGroupCard(g, list, snap.metricsAvailable));
    }
  }

  const sgCards = [];
  for (const g of snap.serverGroups || []) {
    const groupMatches = matchesSearch(g.name, g.displayName, g.kind, g.phase, g.software);
    const list = (serversByGroup.get(g.name) || []).filter(
      (s) =>
        groupMatches ||
        matchesSearch(
          s.name,
          s.group,
          s.key,
          s.phase,
          s.state,
          s.node,
          s.ready ? "ready" : "",
          s.retiring ? "retiring" : "",
          s.draining ? "draining" : "",
          s.held ? "held" : "",
          s.stale ? "stale" : "",
          s.unschedulable ? "unschedulable" : ""
        )
    );
    if (!state.filter || groupMatches || list.length > 0) {
      sgCards.push(renderServerGroupCard(g, list, snap.metricsAvailable));
    }
  }

  if (pgCards.length > 0) {
    els.panelFleet.appendChild(el("div", { className: "section-heading" }, el("span", { text: `Proxy groups (${pgCards.length})` })));
    els.panelFleet.appendChild(el("div", { className: "group-grid" }, pgCards));
  }

  if (sgCards.length > 0) {
    els.panelFleet.appendChild(el("div", { className: "section-heading" }, el("span", { text: `Server groups (${sgCards.length})` })));
    els.panelFleet.appendChild(el("div", { className: "group-grid" }, sgCards));
  }

  if (pgCards.length === 0 && sgCards.length === 0) {
    els.panelFleet.appendChild(el("div", { className: "empty-state", text: "No groups or instances match the current filter." }));
  }
}

function jumpToServer(serverName) {
  if (!serverName) {
    return;
  }
  state.filter = serverName;
  els.globalFilter.value = serverName;
  switchTab("fleet");
}

function renderMatchesPanel() {
  clearNode(els.panelMatches);
  const snap = state.snapshot;
  if (!snap) {
    els.panelMatches.appendChild(el("div", { className: "empty-state", text: "Waiting for fleet snapshot..." }));
    return;
  }

  const canOperate = hasCap("operate");
  const matches = (snap.matches || []).filter((m) =>
    matchesSearch(m.id, m.name, m.game, m.server, m.state)
  );
  const players = (snap.players || []).filter((p) =>
    matchesSearch(p.name, p.uuid, p.server)
  );

  const matchRows = el("tbody");
  for (const m of matches) {
    const attrText = m.attributes
      ? Object.entries(m.attributes)
          .map(([k, v]) => `${k}=${v}`)
          .join(", ")
      : "";
    matchRows.appendChild(
      el(
        "tr",
        null,
        el(
          "td",
          null,
          el("span", { className: "instance-name", text: m.name || `${m.game}-${m.number}` }),
          el("span", { className: "instance-meta", text: m.id })
        ),
        el("td", { text: m.game }),
        el(
          "td",
          null,
          m.server
            ? el("button", { type: "button", className: "link-btn", text: m.server, onClick: () => jumpToServer(m.server) })
            : el("span", { text: "-" })
        ),
        el("td", null, makePill(m.state || "Unknown", phaseTone(m.state))),
        el("td", { text: `${(m.players || []).length}/${m.maxPlayers}` }),
        el("td", { className: "cell-wrap", text: attrText || "-" }),
        el(
          "td",
          null,
          canOperate
            ? el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "End",
                onClick: async () => {
                  try {
                    await endMatch(state.namespace, m.id);
                    showToast(`Ended match ${m.name || m.id}`);
                  } catch (err) {
                    showToast(err.message, "err");
                  }
                },
              })
            : null
        )
      )
    );
  }

  const matchesCard = el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-head" },
      el("div", { className: "card-title-row" }, el("h3", { className: "card-title", text: `Matches (${matches.length})` })),
      canOperate
        ? el("button", {
            type: "button",
            className: "btn btn-sm btn-accent",
            text: "Start match",
            onClick: openStartMatchDialog,
          })
        : null
    ),
    matches.length > 0
      ? el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "zen-table" },
            el(
              "thead",
              null,
              el(
                "tr",
                null,
                el("th", { text: "Match" }),
                el("th", { text: "Game" }),
                el("th", { text: "Server" }),
                el("th", { text: "State" }),
                el("th", { text: "Players" }),
                el("th", { text: "Attributes" }),
                el("th", { text: "" })
              )
            ),
            matchRows
          )
        )
      : el("div", { className: "empty-state", text: "No active matches." })
  );

  const playerRows = el("tbody");
  for (const p of players) {
    playerRows.appendChild(
      el(
        "tr",
        null,
        el(
          "td",
          null,
          el("span", { className: "instance-name", text: p.name }),
          el("span", { className: "instance-meta", text: p.uuid })
        ),
        el(
          "td",
          null,
          p.server
            ? el("button", { type: "button", className: "link-btn", text: p.server, onClick: () => jumpToServer(p.server) })
            : el("span", { text: "-" })
        )
      )
    );
  }

  const playersCard = el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-head" },
      el("div", { className: "card-title-row" }, el("h3", { className: "card-title", text: `Online players (${players.length})` }))
    ),
    players.length > 0
      ? el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "zen-table" },
            el("thead", null, el("tr", null, el("th", { text: "Player" }), el("th", { text: "Server" }))),
            playerRows
          )
        )
      : el("div", { className: "empty-state", text: "No players online." })
  );

  els.panelMatches.appendChild(el("div", { className: "split-grid" }, matchesCard, playersCard));
}

function renderEventsPanel() {
  clearNode(els.panelEvents);

  const groups = Array.from(new Set(state.events.map((e) => e.group).filter(Boolean))).sort();
  const groupSelect = el(
    "select",
    {
      className: "net-select",
      "aria-label": "Filter events by group",
      onChange: (ev) => {
        state.eventGroupFilter = ev.target.value;
        renderEventsPanel();
      },
    },
    el("option", { value: "", text: "All groups", selected: state.eventGroupFilter === "" }),
    ...groups.map((g) => el("option", { value: g, text: g, selected: state.eventGroupFilter === g }))
  );

  const warnCheckbox = el("input", {
    type: "checkbox",
    checked: state.eventWarningsOnly,
    onChange: (ev) => {
      state.eventWarningsOnly = ev.target.checked;
      renderEventsPanel();
    },
  });

  const toolbar = el(
    "div",
    { className: "events-toolbar" },
    groupSelect,
    el("label", { className: "toggle-label" }, warnCheckbox, "Warnings only"),
    el("button", {
      type: "button",
      className: "btn btn-sm btn-ghost",
      text: "Clear feed",
      onClick: () => {
        state.events = [];
        renderEventsPanel();
      },
    })
  );

  const filtered = state.events.filter((ev) => {
    if (state.eventWarningsOnly && !ev.warning) {
      return false;
    }
    if (state.eventGroupFilter && ev.group !== state.eventGroupFilter) {
      return false;
    }
    return matchesSearch(ev.group, ev.subject, ev.kind, ev.reason, ev.message, ev.match);
  });

  const tbody = el("tbody");
  for (const ev of filtered) {
    tbody.appendChild(
      el(
        "tr",
        null,
        el("td", { text: fmtClock(ev.timestamp) }),
        el("td", null, makePill(ev.warning ? "Warning" : "Normal", ev.warning ? "red" : "green")),
        el("td", { text: ev.group || "-" }),
        el("td", { text: ev.subject || "-" }),
        el("td", { className: "cell-wrap", text: ev.message || ev.reason || ev.kind || "-" })
      )
    );
  }

  const card = el(
    "article",
    { className: "card" },
    el("div", { className: "card-head" }, el("h3", { className: "card-title", text: `Live events (${filtered.length})` })),
    toolbar,
    filtered.length > 0
      ? el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "zen-table" },
            el(
              "thead",
              null,
              el(
                "tr",
                null,
                el("th", { text: "Time" }),
                el("th", { text: "Level" }),
                el("th", { text: "Group" }),
                el("th", { text: "Subject" }),
                el("th", { text: "Message" })
              )
            ),
            tbody
          )
        )
      : el("div", { className: "empty-state", text: "No events received yet." })
  );

  els.panelEvents.appendChild(card);
}

function renderActivePanel() {
  renderTopbar();
  if (state.activeTab === "fleet") {
    renderFleetPanel();
  } else if (state.activeTab === "matches") {
    renderMatchesPanel();
  } else if (state.activeTab === "events") {
    renderEventsPanel();
  }
}

function switchTab(tabName) {
  state.activeTab = tabName;
  for (const btn of document.querySelectorAll(".tab")) {
    const active = btn.dataset.tab === tabName;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-selected", active ? "true" : "false");
  }
  els.panelFleet.classList.toggle("hidden", tabName !== "fleet");
  els.panelMatches.classList.toggle("hidden", tabName !== "matches");
  els.panelEvents.classList.toggle("hidden", tabName !== "events");
  renderActivePanel();
}

function setSSEStatus(status) {
  els.sseLabel.textContent = status;
  els.sseDot.className =
    status === "live"
      ? "sse-dot live"
      : status === "reconnecting"
        ? "sse-dot error"
        : "sse-dot";
}

function selectNetwork(namespace) {
  if (state.sseHandle) {
    state.sseHandle.close();
    state.sseHandle = null;
  }
  consoleDrawer.close();
  state.namespace = namespace;
  state.snapshot = null;
  state.events = [];
  state.eventGroupFilter = "";
  try {
    window.localStorage.setItem(NETWORK_KEY, namespace);
  } catch {
    // Ignore storage errors.
  }

  renderActivePanel();
  state.sseHandle = openNetworkEvents(namespace, {
    onStatus: setSSEStatus,
    onSnapshot: (snap) => {
      state.snapshot = snap;
      setBanner("");
      if (consoleDrawer.isOpen()) {
        consoleDrawer.updateAccess({
          canConsole: hasCap("console"),
          executeEnabled: isExecuteEnabled(),
        });
      }
      renderActivePanel();
    },
    onCloudEvent: (ev) => {
      state.events.unshift(ev);
      if (state.events.length > MAX_EVENTS) {
        state.events.length = MAX_EVENTS;
      }
      if (state.activeTab === "events") {
        renderEventsPanel();
      }
    },
  });
}

function initInteractions() {
  for (const btn of document.querySelectorAll(".tab")) {
    btn.addEventListener("click", () => switchTab(btn.dataset.tab));
  }

  els.globalFilter.addEventListener("input", () => {
    state.filter = els.globalFilter.value;
    renderActivePanel();
  });

  els.networkSelect.addEventListener("change", () => {
    selectNetwork(els.networkSelect.value);
  });

  els.modalClose.addEventListener("click", closeModal);
  els.modalBackdrop.addEventListener("click", (ev) => {
    if (ev.target === els.modalBackdrop) {
      closeModal();
    }
  });

  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && state.modalOpen) {
      closeModal();
      return;
    }
    if (state.modalOpen || ev.ctrlKey || ev.metaKey || ev.altKey) {
      return;
    }
    const tag = (document.activeElement && document.activeElement.tagName) || "";
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") {
      return;
    }
    if (ev.key === "1") {
      switchTab("fleet");
    } else if (ev.key === "2") {
      switchTab("matches");
    } else if (ev.key === "3") {
      switchTab("events");
    }
  });
}

async function bootstrap() {
  initTheme();
  initInteractions();

  try {
    const me = await getMe();
    state.me = me;
    const networks = me.networks || [];
    if (networks.length === 0) {
      renderTopbar();
      setSSEStatus("no access");
      setBanner("No accessible Spawnery networks found for your account.");
      return;
    }

    clearNode(els.networkSelect);
    for (const net of networks) {
      els.networkSelect.appendChild(
        el("option", { value: net.namespace, text: `${net.namespace} (${net.name})` })
      );
    }
    els.networkSelect.classList.toggle("hidden", networks.length <= 1);

    let initialNs = networks[0].namespace;
    try {
      const savedNs = window.localStorage.getItem(NETWORK_KEY);
      if (savedNs && networks.some((n) => n.namespace === savedNs)) {
        initialNs = savedNs;
      }
    } catch {
      // Ignore storage errors.
    }
    els.networkSelect.value = initialNs;
    selectNetwork(initialNs);
  } catch (err) {
    setSSEStatus("error");
    setBanner(err.message || "Failed to load session information.");
  }
}

bootstrap();
