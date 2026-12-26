const UI_HEADER = "X-Spawnery-UI";

function encode(part) {
  return encodeURIComponent(part);
}

export async function apiFetch(method, path, body) {
  const headers = { Accept: "application/json" };
  if (method === "POST" || method === "DELETE") {
    headers[UI_HEADER] = "1";
  }
  const init = { method, headers, credentials: "same-origin" };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }

  const res = await fetch(path, init);
  let data = null;
  const ct = res.headers.get("Content-Type") || "";
  if (ct.includes("application/json")) {
    try {
      data = await res.json();
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    const msg = (data && data.error) || `Request failed (${res.status})`;
    const err = new Error(msg);
    err.status = res.status;
    throw err;
  }
  return data;
}

export function getMe() {
  return apiFetch("GET", "/api/v1/me");
}

export function getHistory(ns) {
  return apiFetch("GET", `/api/v1/networks/${encode(ns)}/history`);
}

export function getInstanceHistory(ns, name) {
  return apiFetch("GET", `/api/v1/networks/${encode(ns)}/instances/${encode(name)}/history`);
}

export function openNetworkEvents(namespace, { onSnapshot, onRecent, onCloudEvent, onStatus }) {
  const url = `/api/v1/networks/${encode(namespace)}/events`;
  let es = null;
  let closed = false;
  let retryTimer = null;
  let backoffMs = 1000;

  function connect() {
    if (closed) {
      return;
    }
    onStatus?.("connecting");
    es = new EventSource(url);

    es.addEventListener("open", () => {
      backoffMs = 1000;
      onStatus?.("live");
    });

    es.addEventListener("snapshot", (ev) => {
      backoffMs = 1000;
      onStatus?.("live");
      onSnapshot(JSON.parse(ev.data));
    });
    es.addEventListener("recent", (ev) => onRecent(JSON.parse(ev.data)));
    es.addEventListener("cloudevent", (ev) => onCloudEvent(JSON.parse(ev.data)));

    es.addEventListener("error", () => {
      if (closed) {
        return;
      }
      onStatus?.("reconnecting");
      if (es && es.readyState === EventSource.CLOSED) {
        es.close();
        es = null;
        retryTimer = window.setTimeout(connect, backoffMs);
        backoffMs = Math.min(backoffMs * 2, 15000);
      }
    });
  }

  connect();

  return {
    close() {
      closed = true;
      if (retryTimer !== null) {
        window.clearTimeout(retryTimer);
        retryTimer = null;
      }
      if (es) {
        es.close();
        es = null;
      }
    },
  };
}

export function retireInstance(ns, name) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/instances/${encode(name)}/retire`);
}

export function unretireServer(ns, name) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/servers/${encode(name)}/unretire`);
}

export function stopServer(ns, name) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/servers/${encode(name)}/stop`);
}

export function forceStopInstance(ns, name) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/instances/${encode(name)}/forcestop`);
}

export function scaleGroup(ns, group, replicas, durationSeconds) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/groups/${encode(group)}/scale`, {
    replicas,
    durationSeconds,
  });
}

export function resetGroupScale(ns, group) {
  return apiFetch("DELETE", `/api/v1/networks/${encode(ns)}/groups/${encode(group)}/scale`);
}

export function startMember(ns, group, key, resources) {
  const payload = { key };
  if (resources) {
    payload.resources = resources;
  }
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/groups/${encode(group)}/members`, payload);
}

export function deleteMember(ns, group, key) {
  return apiFetch("DELETE", `/api/v1/networks/${encode(ns)}/groups/${encode(group)}/members/${encode(key)}`);
}

export function startMatch(ns, game, attributes) {
  const payload = { game };
  if (attributes && Object.keys(attributes).length > 0) {
    payload.attributes = attributes;
  }
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/matches`, payload);
}

export function endMatch(ns, id) {
  return apiFetch("DELETE", `/api/v1/networks/${encode(ns)}/matches/${encode(id)}`);
}

export function sendConsoleCommand(ns, name, command) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/instances/${encode(name)}/console`, {
    command,
  });
}

// An EventSource does not tell why it was refused, so ask once more.
export async function whyRefused(url) {
  const ask = new AbortController();
  try {
    const res = await fetch(url, { credentials: "same-origin", signal: ask.signal });
    const error = res.ok ? "" : (await res.json().catch(() => null))?.error;
    return { status: res.status, error: error ?? `Request failed (${res.status})` };
  } catch {
    return { status: 0, error: "The operator cannot be reached." };
  } finally {
    ask.abort();
  }
}

// Without x and z the server's spawn is in the middle.
export function worldStreamURL(ns, name, { world, x, z, radius }) {
  const params = new URLSearchParams(x === undefined ? { world, radius } : { world, x, z, radius });
  return `/api/v1/networks/${encode(ns)}/servers/${encode(name)}/world?${params}`;
}

export function moveWorldView(ns, name, view, area) {
  return apiFetch("POST", `/api/v1/networks/${encode(ns)}/servers/${encode(name)}/world/view`, { view, ...area });
}

export function logsStreamURL(ns, name, { tail = 250, previous = false } = {}) {
  const params = new URLSearchParams({
    tail: String(tail),
    previous: previous ? "true" : "false",
  });
  return `/api/v1/networks/${encode(ns)}/instances/${encode(name)}/logs?${params.toString()}`;
}
