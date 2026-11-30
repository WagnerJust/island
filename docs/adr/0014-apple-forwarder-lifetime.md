# ADR 0014: Apple container forwarders live only while something uses them

- **Status:** accepted. Run live on a Mac (container 1.7.1). Not yet run
  live: a reboot or `container system stop` and `start`, the start grace for
  a VM whose client died just before it started (unit-tested only), and log
  rotation.
- **Date:** 2026-11-23

## Context

ADR 0013 gave docker forwarders a lifetime: a use per session and check, a
reap when none is held. Apple `container` (isolation `vm` on macOS) kept the
old one: `up` started forwarders and only `down` removed them. Seen on a Mac
(container 1.7.1): three forwarders of `pi`, running since 2026-11-19 and
11-21 with no session.

What differs from docker, each established on 1.7.1 unless marked:

- **A session pins each forwarder's address.** Apple's internal network
  has no DNS, so a session's `/etc/hosts` (`ISLAND_HOSTS`) and its nftables
  firewall (`ISLAND_NFT`) name the forwarder's own address on the island
  network, fixed when the session's `container run` arguments are built
  (`forwarders`, then `runArgs`). A forwarder recreated under a running
  session is a different container at, in general, a different address:
  container hands out a fresh one (one of `pi`'s forwarders, recreated,
  has `.130.7`; its two others, made together, `.130.2` and `.130.3`). The
  session can't reach it, nor anything that later takes the old address.
  So on this backend "in use" must cover every moment from reading the
  addresses until the session's VM is gone, and "lost a forwarder" means
  removed *or recreated*.
- **A VM outlives its client.** `kill -9` of `container run` leaves the
  container running.
- **A container is listed `stopped` before it runs.** From creation until
  its VM is up (about a second here). A client killed in that time leaves it
  stopped and, with `--rm`, never removed; killed late in that time, the
  container still started: stopped at the kill, running 0.1 s later.
- **No restart policy.** `container run` 1.7.1 has no `--restart`
  (upstream: open PR apple/container#1258, tracking issue #2142). Each
  container's runtime is a launchd job the apiserver loads from
  `~/Library/Application Support/com.apple.container/containers/<id>/service.plist`,
  with `RunAtLoad` false and outside `~/Library/LaunchAgents`, and the
  apiserver's own plist is there too, so nothing starts at login unless
  `container system start` (or the Homebrew service) is run. Whether
  `system start` starts containers that were running before a reboot or a
  `system stop` is **not verified**: the docs don't say, and this Mac
  wasn't restarted to find out.
- The refresher (ADR 0009) already runs per session here, and never
  recreates (`errPinned`). A check started none.
- `up` replaced a correct forwarder "when no session runs": one that
  doesn't log, or whose log passed 10 MiB, since container can't rotate a
  log. It counted only `session` containers: not a check's, and not a
  session still starting.

## Decision

The same pieces as ADR 0013, used, not copied: `ClaimForwardersWith`
(docker's claim with this engine's `up` and reap), the reap decision,
`Reap` with its `island.state` rule, the refresher as the reaper of last
resort (`ForwarderReaper.InUse`). Shaped for the pinning:

- **The claim is one lock section**: take the use, decide whether idle,
  `up`, and read the addresses the session will pin, then unlock. Like
  docker's, it fails, rather than run unprotected, when the lock or the use
  can't be had.
- **The use is handed to the `container` client** (as fd 3,
  `exec.Cmd.ExtraFiles`) for the session and for each of check's probe
  VMs. A flock belongs to the open file, so the use lasts while either
  `island` or its client lives: `kill -9` of `island` while the client is
  still creating the VM doesn't free it. The refresher doesn't get it.
- **"In use"**, read under the lock: a live use, or a container of the
  island labelled `session` or `check` that is not stopped, or is stopped
  but was created less than two minutes ago (`AbandonedAfter`, docker's
  bound on a `created` container, which is this state's counterpart).
  That counts a VM that
  outlived its client, a session from `island args`, an older binary's
  session or check, and a VM whose client died just before it started.
- **Idle is that, and nothing else.** `up` replaces a correct forwarder
  (not logging, or its log past the bound) only when nothing uses the
  forwarders, the same predicate as the reap; the claimant's own use
  excluded. In practice the reap archives every forwarder's log whenever
  the island goes idle, so rotation only meets one left behind.
- **The refresher** reaps after its watch ends, as on docker. It waits
  while the starter's pid lives, while the use is held (by a client that
  outlived `island`), or while a container labelled `island.use=<id>` is
  live. A check starts one now. A failed lookup counts as "still in use",
  as on docker: a container system that never answers again keeps one idle
  refresher waiting, a leak and never a removal.
- **State dirs.** Each forwarder is labelled `island.state=<state dir>`
  as on docker. A reap removes, and an idle `up` replaces, only its own
  state dir's forwarders (or unlabelled ones, from before this). Uses and
  the lock are per state dir, so a reap from another `$XDG_STATE_HOME`
  can't see this one's starters.
- **`down`** refuses while anything is in use, and removes session and
  check containers left stopped and over.

### Why no interleaving breaks a session

What can change a forwarder's address: a reap, `up`'s idle replacement,
`down`, the refresher, and `up` recreating a forwarder that isn't running
or whose upstream left DNS. The first three decide under the lock from "in
use"; the refresher never recreates here.

- A claim's use is taken before its addresses are read, both inside one
  section. A reap or idle replacement is entirely before it (the claim's
  `up` then makes what is missing, and reads that) or after it (and sees
  the use).
- The use is released by `island` only after the client returns, and
  dropped by the kernel only when `island` and the client are both gone.
  Then the VM is running (counted), stopped and young (counted), or stopped
  and never going to run (pins nothing).
- Two sessions ending together: each releases, then decides under the lock;
  only the last sees nothing.
- The refresher's reap is just another reap: it decides under the lock.

## Consequences

- An island's Apple forwarders run while one of its sessions or checks
  does, and are removed (logs archived) when the last ends, by its own
  process, or by its refresher when that process was killed.
- What still leaves forwarders behind, until the next reap of that island
  from the same state dir, or `down`: `island up` alone; a session from
  `island args` once it ends; a refresher that couldn't start or was
  killed along with the session; forwarders made from another state dir;
  a state dir whose lock can't be taken (then no session starts either).
  After a reboot, any that were left behind are stopped, and stay listed
  until a reap or `down` removes them, unless `container system start` turns
  out to start them (unverified).
- Not covered:
  - Upstream moved, or forwarder crashed: `up` recreates it under running
    sessions, as before. Their route is already dead; the refresher tells
    them to start a new session.
  - A route removed from the definition: `up` removes its forwarder under
    sessions started before the edit, as before.
  - Another state dir's starter: one state dir's reap can't see the other's
    use, only its container, so it can remove its own forwarders that the
    other just pinned, in the time between the other's claim and its VM
    being listed (the client's start, well under a second). The other
    direction is closed by the label.
  - An older binary's session in its own start gap (no use, no container
    yet), and an older binary's `up` replacing a forwarder while only a
    check or a starting session uses it.
- `island doctor` lists idle Apple `container` forwarders beside docker's,
  by the same rule (a live use aside, which doctor doesn't read), and `ps`
  notes the running ones.
- A session or check container left stopped by a dead client keeps the
  forwarders, and `down` refuses, for up to two minutes after it was
  created.
