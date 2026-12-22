import { logsStreamURL, sendConsoleCommand, whyRefused } from "./api.js";
import { h } from "./dom.js";
import { app, can } from "./store.js";

const MAX_LINES = 2000;
const TAIL = 250;
const RETRY_MS = 10_000;
const ANSI = /\u001b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\u0007\u001b]*(?:\u0007|\u001b\\))/g;
const COLOR_CODE = /\u00a7[0-9a-fk-orx]/gi;
const LOG_LINE = /^\[(\d\d:\d\d:\d\d)(?: |\] \[[^\]]*\/)(INFO|WARN|ERROR)\]:? (.*)$/s;

const clean = (raw) => String(raw).replace(ANSI, "").replace(COLOR_CODE, "");

let open = null;

// One console exists at a time. Its element stays in the page while the page
// around it is redrawn, so the log, the filter and a half-typed command stay.
export function consoleFor(x) {
  const id = `${app.ns}/${x.name}`;
  if (open?.id !== id) {
    closeConsole();
    open = { id, ...makeConsole(x.name) };
  }
  open.update(x);
  return open.node.isConnected ? h("section", { "data-keep": open.node.dataset.keep }) : open.node;
}

export function closeConsole() {
  open?.stop();
  open = null;
}

// Whether there was an enlarged console to shrink.
export const shrinkConsole = () => open?.shrink() ?? false;

function toggle(label) {
  return h("button", { type: "button", "aria-pressed": "false" }, label);
}
const isOn = (button) => button.getAttribute("aria-pressed") === "true";

function makeConsole(name) {
  const ns = app.ns;
  const out = h("div", { class: "console-out", role: "log", tabindex: "0", "aria-label": `Log of ${name}` });
  const state = h("span", { class: "dim", role: "status" });
  const filter = h("input", { type: "search", placeholder: "Filter lines", "aria-label": "Filter lines" });
  const problems = toggle("Problems only");
  const previous = toggle("Before last restart");
  const large = toggle("Enlarge");
  const jump = h("button", { type: "button", class: "console-jump", hidden: true }, "Newest lines");
  const input = h("input", { type: "text", placeholder: "Type a command, for example list", maxlength: 256, autocomplete: "off", spellcheck: "false", "aria-label": `Command for ${name}` });
  const send = h("button", { type: "submit" }, "Send");
  const form = h("form", null, h("span", { class: "prompt", "aria-hidden": "true" }, ">"), input, send);
  const refusal = h("p", { class: "console-refusal", hidden: true });
  const node = h(
    "section",
    { class: "console", "data-keep": `console-${ns}/${name}`, "aria-label": "Console" },
    h("div", { class: "console-tools" }, h("h2", null, "Console"), state, filter, problems, previous, large),
    h("div", { class: "console-body" }, out, jump),
    form,
    refusal
  );

  let stream = null;
  let follow = true;
  let sending = false;
  let tried = 0;
  // Set once the container behind the log has stopped, "down" once the
  // instance has left Ready since.
  let ended = "";
  const sent = [];
  let at = 0;
  let draft = "";

  const show = (line) => {
    const text = filter.value.trim().toLowerCase();
    const loud = !isOn(problems) || line.classList.contains("WARN") || line.classList.contains("ERROR");
    line.hidden = !(loud && (!text || line.textContent.toLowerCase().includes(text)));
  };
  const pin = () => {
    if (follow) out.scrollTop = out.scrollHeight;
    jump.hidden = follow;
  };
  const refilter = () => {
    for (const line of out.children) show(line);
    pin();
  };
  let level = "";
  const add = (raw, kind) => {
    const text = clean(raw);
    const m = kind ? null : LOG_LINE.exec(text);
    // A stack trace belongs to the line above it.
    if (m) level = m[2];
    const line = h("div", { class: kind || level || null }, h("time", null, m ? m[1] : ""), h("span", null, m ? m[3] : text));
    show(line);
    out.append(line);
    while (out.childElementCount > MAX_LINES) out.firstElementChild.remove();
    pin();
  };

  const stop = () => {
    stream?.close();
    stream = null;
  };
  // A retry finds the same thing over and over while a pod is down.
  const note = (text) => out.lastElementChild?.lastChild.textContent !== text && add(text, "note");
  // The old lines stay until there are new ones: the last words of a container
  // that crashed are what one came to read.
  let outdated = false;
  const start = () => {
    stop();
    tried = Date.now();
    ended = "";
    outdated = true;
    follow = true;
    const old = isOn(previous);
    state.textContent = "Connecting";
    const url = logsStreamURL(ns, name, { tail: TAIL, previous: old });
    const es = new EventSource(url);
    stream = es;
    let dropped = false;
    es.addEventListener("open", () => {
      state.textContent = "";
      // The browser reconnects by itself and gets the tail again.
      if (dropped) outdated = true;
      dropped = false;
    });
    es.addEventListener("line", (e) => {
      if (outdated) {
        out.replaceChildren();
        level = "";
        outdated = false;
      }
      add(JSON.parse(e.data).text ?? "");
    });
    es.addEventListener("end", () => {
      state.textContent = old ? "" : "Ended";
      ended = "stopped";
      add(old ? "That was the end of the previous container." : "The container has stopped.", "note");
      if (stream === es) stop();
    });
    es.addEventListener("error", async (e) => {
      if (e.data) {
        state.textContent = "";
        note(JSON.parse(e.data).error || "The log cannot be read.");
        if (stream === es) stop();
        return;
      }
      if (es.readyState !== EventSource.CLOSED) {
        dropped = true;
        state.textContent = "Reconnecting";
        return;
      }
      const { status, error } = await whyRefused(url);
      if (stream !== es) return;
      stop();
      state.textContent = "";
      const none = old ? "This container has not restarted, so there is no earlier log." : "There is no log to read yet.";
      note(status === 404 || !error ? none : `The log cannot be read: ${error}`);
    });
  };

  const update = (x) => {
    const why = !can("console")
      ? "You can read this log. Sending commands needs the console role."
      : app.snap.network.executeEnabled
        ? ""
        : "Sending commands is off for this network. Set spec.commands.execute on the Network to turn it on.";
    form.hidden = Boolean(why);
    refusal.hidden = !why;
    refusal.textContent = why;
    if (ended && !x.ready) ended = "down";
    // The container may have started or restarted since. Whoever has scrolled
    // up is reading and keeps the log they have.
    const worthIt = !ended || (ended === "down" && x.phase !== "Failed");
    if (!stream && !isOn(previous) && follow && worthIt && Date.now() - tried > RETRY_MS) start();
  };

  out.addEventListener("scroll", () => {
    follow = out.scrollHeight - out.scrollTop - out.clientHeight < 24;
    jump.hidden = follow;
  });
  jump.addEventListener("click", () => {
    follow = true;
    pin();
  });
  filter.addEventListener("input", refilter);
  for (const button of [problems, previous, large]) {
    button.addEventListener("click", () => button.setAttribute("aria-pressed", String(!isOn(button))));
  }
  problems.addEventListener("click", refilter);
  previous.addEventListener("click", () => {
    out.replaceChildren();
    start();
  });
  large.addEventListener("click", () => {
    node.classList.toggle("large", isOn(large));
    large.textContent = isOn(large) ? "Shrink" : "Enlarge";
    pin();
  });
  input.addEventListener("keydown", (e) => {
    if ((e.key !== "ArrowUp" && e.key !== "ArrowDown") || !sent.length) return;
    e.preventDefault();
    if (at === sent.length) draft = input.value;
    at = Math.max(0, Math.min(sent.length, at + (e.key === "ArrowUp" ? -1 : 1)));
    input.value = sent[at] ?? draft;
  });
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const command = input.value.trim();
    if (!command || sending) return;
    sending = true;
    send.disabled = true;
    input.value = "";
    at = sent.length;
    try {
      const res = await sendConsoleCommand(ns, name, command);
      const ran = res?.command || command;
      const newest = at === sent.length;
      if (sent.at(-1) !== ran) sent.push(ran);
      if (newest) at = sent.length;
      follow = true;
      add(`> ${ran}`, "cmd");
    } catch (err) {
      if (!input.value) input.value = command;
      add(`Not sent: ${err.message}`, "ERROR");
    }
    sending = false;
    send.disabled = false;
  });

  const shrink = () => {
    if (!isOn(large)) return false;
    large.click();
    return true;
  };

  start();
  return { node, update, stop, shrink };
}
