// The connection to one server's world. It asks for an area, asks again when
// that has moved, and comes back by itself after a break.

import { moveWorldView, whyRefused, worldStreamURL } from "../api.js";
import { worthAsking } from "./camera.js";

const ASK_EVERY_MS = 250;
// Nobody looks at a hidden tab, so the server need not read for it.
const HIDDEN_MS = 30_000;

export class WorldStream {
  // on: view, info, chunks, players, state, and broken(text), where the text
  // is empty while it tries again by itself.
  constructor(ns, name, on) {
    Object.assign(this, { ns, name, on, id: "", source: null, asked: null, wanted: null, timer: 0, wait: 1000, moving: false, due: false, fresh: false, closed: false });
    this.seen = () => {
      clearTimeout(this.hiding);
      if (document.hidden) this.hiding = setTimeout(() => this.disconnect(), HIDDEN_MS);
      else if (this.wanted && !this.source && !this.timer) this.connect();
    };
    document.addEventListener("visibilitychange", this.seen);
  }

  // area without x and z is the spawn of its world.
  open(area) {
    this.wanted = area;
    this.wait = 1000;
    this.connect();
  }

  connect() {
    this.disconnect();
    if (this.closed) return;
    this.asked = this.wanted;
    this.due = this.fresh = false;
    const url = worldStreamURL(this.ns, this.name, this.asked);
    const source = new EventSource(url);
    this.source = source;
    const mine = (fn) => (e) => {
      if (this.source === source) fn(e);
    };
    source.addEventListener("view", mine((e) => {
      this.id = JSON.parse(e.data).view;
      this.wait = 1000;
      this.on.view();
    }));
    for (const name of ["info", "chunks", "players", "state"]) source.addEventListener(name, mine((e) => this.on[name](JSON.parse(e.data))));
    source.addEventListener("lost", mine(() => {
      this.disconnect();
      this.on.broken("The server no longer answers.");
    }));
    source.addEventListener("error", mine(async () => {
      const refused = source.readyState === EventSource.CLOSED;
      this.disconnect();
      this.on.broken("");
      const again = {};
      this.again = again;
      const why = refused ? await whyRefused(url) : { status: 0 };
      if (this.again !== again || this.closed) return;
      if (why.status >= 400 && why.status !== 502 && why.status !== 503) this.on.broken(why.error);
      else this.retry();
    }));
  }

  retry() {
    this.timer = setTimeout(() => {
      this.timer = 0;
      if (!document.hidden) this.connect();
    }, this.wait);
    this.wait = Math.min(this.wait * 2, 15_000);
  }

  disconnect() {
    this.source?.close();
    clearTimeout(this.timer);
    Object.assign(this, { source: null, id: "", timer: 0, again: null });
  }

  // The next look asks for every chunk, also for those that were sent before.
  renew() {
    this.due = this.fresh = true;
  }

  // Called on every picture. force asks even for an area the server has.
  look(area, force = false) {
    this.wanted = area;
    this.due ||= force;
    if (!this.id || this.moving || (!this.due && !worthAsking(this.asked, area))) return;
    const { id, fresh } = this;
    this.due = this.fresh = false;
    this.moving = true;
    this.asked = area;
    moveWorldView(this.ns, this.name, id, { ...area, fresh })
      .catch(() => {
        if (this.id !== id) return;
        this.due = true;
        this.fresh ||= fresh;
      })
      .finally(() => setTimeout(() => (this.moving = false), ASK_EVERY_MS));
  }

  close() {
    this.closed = true;
    clearTimeout(this.hiding);
    document.removeEventListener("visibilitychange", this.seen);
    this.disconnect();
  }
}
