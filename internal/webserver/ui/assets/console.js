import { logsStreamURL, sendConsoleCommand } from "./api.js";

const MAX_LINES = 2000;
const ANSI_PATTERN = /\u001b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\u0007\u001b]*(?:\u0007|\u001b\\))/g;
const MC_COLOR_PATTERN = /\u00a7[0-9a-fk-orx]/gi;

function sanitizeLogLine(raw) {
  return String(raw).replace(ANSI_PATTERN, "").replace(MC_COLOR_PATTERN, "");
}

export function createConsoleDrawer({ onToast }) {
  const shellEl = document.getElementById("app-shell");
  const drawerEl = document.getElementById("console-drawer");
  const roleEl = document.getElementById("console-role");
  const targetEl = document.getElementById("console-target");
  const stateEl = document.getElementById("console-stream-state");
  const btnCurrent = document.getElementById("console-src-current");
  const btnPrevious = document.getElementById("console-src-previous");
  const filterEl = document.getElementById("console-filter");
  const btnClear = document.getElementById("console-clear");
  const btnClose = document.getElementById("console-close");
  const outputEl = document.getElementById("console-output");
  const jumpBtn = document.getElementById("console-jump");
  const formEl = document.getElementById("console-form");
  const inputEl = document.getElementById("console-input");
  const sendBtn = document.getElementById("console-send");
  const disabledNoteEl = document.getElementById("console-disabled-note");

  let active = null;
  let previous = false;
  let stream = null;
  let autoScroll = true;
  let filterText = "";
  const history = [];
  let historyIdx = -1;

  function isNearBottom() {
    const gap = outputEl.scrollHeight - outputEl.scrollTop - outputEl.clientHeight;
    return gap <= 24;
  }

  function updateJumpVisibility() {
    jumpBtn.classList.toggle("hidden", autoScroll);
  }

  function scrollToBottom() {
    outputEl.scrollTop = outputEl.scrollHeight;
    autoScroll = true;
    updateJumpVisibility();
  }

  function matchesFilter(text) {
    if (!filterText) {
      return true;
    }
    return text.toLowerCase().includes(filterText);
  }

  function appendLine(rawText, kind = "") {
    const clean = sanitizeLogLine(rawText);
    const node = document.createElement("div");
    node.className = kind ? `console-line ${kind}` : "console-line";
    node.textContent = clean;
    if (!matchesFilter(clean)) {
      node.classList.add("hidden");
    }
    outputEl.appendChild(node);

    while (outputEl.childElementCount > MAX_LINES) {
      outputEl.removeChild(outputEl.firstElementChild);
    }

    if (autoScroll) {
      outputEl.scrollTop = outputEl.scrollHeight;
    }
  }

  function clearOutput() {
    while (outputEl.firstChild) {
      outputEl.removeChild(outputEl.firstChild);
    }
  }

  function applyFilter() {
    filterText = filterEl.value.trim().toLowerCase();
    for (const node of outputEl.children) {
      node.classList.toggle("hidden", !matchesFilter(node.textContent || ""));
    }
    if (autoScroll) {
      outputEl.scrollTop = outputEl.scrollHeight;
    }
  }

  function closeStream() {
    if (stream) {
      stream.close();
      stream = null;
    }
  }

  function updateInputPermissions() {
    if (!active) {
      return;
    }
    let reason = "";
    if (!active.canConsole) {
      reason = "Read-only log access: console input requires the console capability.";
    } else if (!active.executeEnabled) {
      reason = "Console input is disabled on this network (spec.commands.execute is false).";
    }
    const disabled = reason !== "";
    formEl.classList.toggle("hidden", disabled);
    disabledNoteEl.classList.toggle("hidden", !disabled);
    disabledNoteEl.textContent = reason;
    inputEl.disabled = disabled;
    sendBtn.disabled = disabled;
  }

  function startStream() {
    closeStream();
    clearOutput();
    autoScroll = true;
    updateJumpVisibility();

    if (!active) {
      return;
    }
    stateEl.textContent = "connecting";
    const url = logsStreamURL(active.namespace, active.name, { tail: 250, previous });
    const es = new EventSource(url);
    stream = es;

    es.addEventListener("open", () => {
      if (stream !== es) {
        return;
      }
      stateEl.textContent = previous ? "previous crash" : "streaming";
    });

    es.addEventListener("line", (ev) => {
      if (stream !== es) {
        return;
      }
      try {
        const parsed = JSON.parse(ev.data);
        appendLine(parsed.text ?? "");
      } catch {
        appendLine(ev.data);
      }
    });

    es.addEventListener("end", () => {
      if (stream !== es) {
        return;
      }
      stateEl.textContent = "ended";
      appendLine("--- log stream ended ---", "system");
      closeStream();
    });

    es.addEventListener("error", (ev) => {
      if (stream !== es) {
        return;
      }
      if (ev && ev.data) {
        try {
          const parsed = JSON.parse(ev.data);
          appendLine(`stream error: ${parsed.error || "unknown error"}`, "error");
        } catch {
          appendLine("stream error", "error");
        }
        stateEl.textContent = "error";
        closeStream();
        return;
      }
      if (previous) {
        stateEl.textContent = "unavailable";
        appendLine("No previous container logs available for this instance.", "system");
        closeStream();
        return;
      }
      if (es.readyState === EventSource.CLOSED) {
        stateEl.textContent = "disconnected";
      } else {
        stateEl.textContent = "reconnecting";
      }
    });
  }

  function setPrevious(nextPrev) {
    if (previous === nextPrev) {
      return;
    }
    previous = nextPrev;
    btnCurrent.classList.toggle("active", !previous);
    btnPrevious.classList.toggle("active", previous);
    startStream();
  }

  outputEl.addEventListener("scroll", () => {
    autoScroll = isNearBottom();
    updateJumpVisibility();
  });

  jumpBtn.addEventListener("click", scrollToBottom);
  btnCurrent.addEventListener("click", () => setPrevious(false));
  btnPrevious.addEventListener("click", () => setPrevious(true));
  filterEl.addEventListener("input", applyFilter);
  btnClear.addEventListener("click", clearOutput);
  btnClose.addEventListener("click", close);

  inputEl.addEventListener("keydown", (ev) => {
    if (ev.key === "ArrowUp") {
      if (history.length === 0) {
        return;
      }
      ev.preventDefault();
      if (historyIdx === -1) {
        historyIdx = history.length - 1;
      } else if (historyIdx > 0) {
        historyIdx -= 1;
      }
      inputEl.value = history[historyIdx];
    } else if (ev.key === "ArrowDown") {
      if (historyIdx === -1) {
        return;
      }
      ev.preventDefault();
      if (historyIdx < history.length - 1) {
        historyIdx += 1;
        inputEl.value = history[historyIdx];
      } else {
        historyIdx = -1;
        inputEl.value = "";
      }
    }
  });

  formEl.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!active || !active.canConsole || !active.executeEnabled) {
      return;
    }
    const cmd = inputEl.value.trim();
    if (!cmd) {
      return;
    }
    inputEl.disabled = true;
    sendBtn.disabled = true;
    try {
      const res = await sendConsoleCommand(active.namespace, active.name, cmd);
      const sent = (res && res.command) || cmd;
      if (history[history.length - 1] !== sent) {
        history.push(sent);
        if (history.length > 100) {
          history.shift();
        }
      }
      historyIdx = -1;
      inputEl.value = "";
      appendLine(`> ${sent}`, "command");
    } catch (err) {
      onToast?.(err.message || "Failed to send command", "err");
      appendLine(`command failed: ${err.message || "unknown error"}`, "error");
    } finally {
      updateInputPermissions();
      if (!inputEl.disabled) {
        inputEl.focus();
      }
    }
  });

  function open({ namespace, name, role, canConsole, executeEnabled }) {
    active = { namespace, name, role, canConsole, executeEnabled };
    previous = false;
    btnCurrent.classList.add("active");
    btnPrevious.classList.remove("active");
    roleEl.textContent = role || "server";
    targetEl.textContent = name;
    drawerEl.classList.remove("hidden");
    shellEl.classList.add("with-console");
    updateInputPermissions();
    startStream();
  }

  function updateAccess({ canConsole, executeEnabled }) {
    if (!active) {
      return;
    }
    active.canConsole = canConsole;
    active.executeEnabled = executeEnabled;
    updateInputPermissions();
  }

  function close() {
    closeStream();
    active = null;
    drawerEl.classList.add("hidden");
    shellEl.classList.remove("with-console");
  }

  return {
    open,
    close,
    updateAccess,
    isOpen: () => active !== null,
  };
}
