# ADR 0009: Re-resolve route upstreams while a session runs

- **Status:** accepted. Unit-tested; a route's address changing under a
  running session has not yet been run live.
- **Date:** 2026-11-21

## Context

ADR 0002 resolves a route's upstream on the host at `up` and bakes the address
into its forwarder. If an upstream's address changes (a VPN node's, a DHCP lease's), sessions fail until
the next `up`. Constraints:

- There is no daemon. Docker and Apple `container` sessions replace the
  `island` process with the engine's CLI (`syscall.Exec`), so no island
  process outlives session start. Seatbelt's proxy lives in its session's own
  process.
- A docker forwarder is shared by every running session of an island, and
  recreating one cuts their connections. So a recreation must happen only when
  the address is really gone, and once, however many sessions notice.
- The forwarder must never resolve its own upstream (it would find itself).
- Apple `container` sessions allow their forwarders by address in an nftables
  ruleset and map route names in `/etc/hosts`, both fixed at session start.

Alternatives considered: a daemon (a new long-lived thing to install and
supervise, against the rest of the design); running the session as a child of
`island` instead of exec'ing it (changes signal and exit-code handling for
every session); having the forwarder read its upstream per connection from a
file the host updates (changes the forwarder, its log format and `check`).

## Decision

- **Where the timer lives.** Just before exec'ing the engine's CLI, a docker or
  Apple `container` session starts a detached copy of `island`
  (`__refresh-routes`), in its own session, that watches the session's pid (the
  CLI keeps it) and exits with it. Seatbelt runs the same loop as a goroutine
  beside its proxy. So routes are refreshed exactly while some session runs.
- **When to recreate.** A pure rule (`Decide`): keep while the forwarder's
  address is among the fresh answers, in any position; keep on a failed or
  empty lookup, without counting it; recreate only after `ConfirmAfter` (2)
  successful lookups in a row, `RefreshEvery` (30 s) apart, have lacked it.
  Flapping answers reset the count.
- **Serialising.** One refresher per session; recreation happens under an
  flock on `<state dir>/forwarders.lock`, which `up` also takes, and the
  forwarder's label is re-read under it, so a forwarder another refresher
  already fixed is left alone.
- **Docker recreates by running `up`**, which now also keeps a forwarder whose
  address is still answered rather than only an exact match on the first
  answer, and which, from a refresher, leaves stale forwarders alone. That
  keeps one definition of a forwarder.
- **Apple `container` does not recreate.** A new forwarder need not get the old
  one's address on the island network, and running sessions can reach only the
  old one, so recreation can't help them and would cut what still works. The
  refresher reports the move; the next session's `up` recreates it.
- **Seatbelt re-points its in-process route table.** Nothing is cut.
- Every move is reported on the session's terminal and in
  `sessions/<session>.routes` in the state dir, with the route and the old and
  new address. (The live copy goes to the session's stderr only when that is
  a terminal or a file, never a pipe: ADR 0013's 2026-11-24 addendum.)

**Update (2026-11-29):** docker and Apple `container` sessions no longer
exec the engine's CLI. Since ADR 0006 the `island` process runs it as a
child and waits for it, then audits. The refresher still starts just before
the CLI, but watches that `island` process's pid, which lives until the
session has ended and been audited. Since ADR 0013 and ADR 0014 it also
waits, once that pid is gone, while the session's forwarders are still in
use, and then reaps them.

## Consequences

- A moved upstream on docker costs up to about a minute of failed connections,
  then one cut of the connections through that forwarder.
- When the refresher's `up` runs, it applies the same rule to every route at
  once, so a second moved route is recreated on a single observation rather
  than two. An `up` that fails on one route's lookup leaves the later routes
  unrefreshed until the next tick.
- On Apple `container` running sessions still lose a moved route; they now say
  why. If `container` can pin a forwarder's address, this can become a real
  recreation.
- Sessions started from `island args` output have no refresher.
- Each session runs one extra small process and one lookup per route every 30 s.
