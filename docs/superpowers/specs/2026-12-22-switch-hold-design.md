# Holding a match switch

**Status:** design, 2026-12-22
**Builds on:** `2026-12-11-matches-design.md`

## 1. Why

A player switched between two matches on one server keeps the connection, so
no loading screen covers the change: the client jumps to the holding world and
from there into the new match. A plugin can draw a screen of its own, but
nothing tells it that a switch is coming before the quit replay, and the
teleport follows in the same tick, before a fade has begun.

## 2. The API

```java
SwitchHold holdSwitches(Function<UUID, Duration> hold);
```

On `SpawneryApi`, servers only. Any plugin may register, any number of times.
The answer is a duration and not a stage: a fade takes a known time, and a
duration cannot be forgotten, complete on a foreign thread or fail later. It
is capped at 5 seconds, counted in ticks. `SwitchHold` is an `AutoCloseable`
whose `close()` throws nothing, like `GameHosting`.

## 3. Where it sits

In `MatchHosts.switch`, after the wait for a dead player's respawn and before
the quit replay. Until the hold ends no step has run, so an order back into
the old match, or a release, still takes the move back without a trace.

- Asked for every moving seat, a player in the holding world included. A login
  without a seat is refused, so whoever waits there has played a match on this
  server, and their client sees the same jump. A first join is no switch.
- One hold per player at a time. A further order during it starts no second
  one; the seats are read when it ends.
- After the hold a player may be dead, so the respawn is waited for again.
- A quit drops the hold, so its end does nothing to a player who came back.
- A seat back in the old match drops it too, so the next switch asks again.
- When the new match ends during the hold, the player gets the seat in the old
  one back. With no free seat there, the hold ends at once: they would stand in
  a match that no longer counts them.
- With nobody registered, or only zero answers, the switch runs at once, in
  the same task.

## 4. Non-goals

- Telling the plugin that the switch is over or was taken back. The replayed
  join says the first; a screen needs an end of its own for the second.
- Holding the way to the holding world after a match has ended.
