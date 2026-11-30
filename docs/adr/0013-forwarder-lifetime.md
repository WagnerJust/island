# ADR 0013: Docker forwarders live only while something uses them

- **Status:** accepted. Run live on macOS Docker Desktop (runc); on Linux
  docker, only `check` under krun, including the addendum's fix. Not yet run
  live: a krun VM session, a reboot, an http route, `sudo island` against a
  user's forwarders, a session under a parent that reads its output to EOF.
  The interleavings with no use, check containers and inspect errors are
  tested through a fake docker only.
- **Date:** 2026-11-23 (revised the same day after an adversarial review)

## Context

A forwarder is the one deliberate way out of an island's `--internal` network
(ADR 0002). On docker, `up` created each one with `--restart unless-stopped`
and nothing removed it but `down`, so a forwarder made by one `check` ran
from then on, and dockerd started it again at every boot. Seen on a Linux
host (docker 29.8.0): `island-pi-iot-fwd-model-80`, made by the first `check`,
ran through four reboots with no session.

The constraints:

- A forwarder is shared by every session of its island, and recreating or
  removing one under a running session cuts it (docs/agents.md).
- No daemon (ADR 0009).
- A session or check that is starting must never be left without its
  forwarder. A docker session's start is not one step: `up` (under
  `LockForwarders`), then the sidecar (seconds; its image is built on first
  use), then the docker client, which creates and then starts the session
  container. Without a sidecar the session runs on the island network
  directly. Anything that removes forwarders after seeing "no sessions"
  anywhere in that gap breaks the starter.
- Forwarders already on users' hosts carry `unless-stopped`, and `up` keeps a
  correct one.

## Decision

- **Forwarders are created with `--restart no`**, socat and http alike. `up`
  sets a kept forwarder's policy to `no` in place with `docker update
  --restart no`, which, verified on docker 29.6.2, changes the policy of a
  running container without restarting it (same container ID, same
  `StartedAt`), so an older binary's forwarder is fixed under running
  sessions without being recreated.
- **A use.** Every session and every `check` holds a use for as long as it
  runs: a file in `<state dir>/uses/<id>` on which it holds an exclusive
  `flock`. A flock belongs to the open file and is dropped when the last
  descriptor of it closes, however its holders die, so a locked file is a
  live user and an unlocked one is a dead user's leftover (removed when
  found under the lock). A session hands its descriptor to its docker client
  (`ExtraFiles`), so the use lasts until both `island` and the client are
  gone. Nothing else gets it: Go opens files close-on-exec, so the refresher,
  the sidecar's watcher and `recordStart`'s shell never hold it.
- **A claim that can't be protected doesn't start.** If the lock or the use
  can't be taken, the session or check refuses, naming the path and the
  cause. Another process (root's, another user's, one with a working disk)
  may still take both and reap, so running unprotected would mean a session
  that can lose its only way out while it starts.
- **"In use"** means, read under `LockForwarders`: some use is locked, or
  some container of the island labelled `island.role=session` or
  `island.role=check` is live. Live is any state but exited, dead or
  removing, and `created` only while younger than two minutes (below). The
  containers cover users that hold no use: sessions started by hand from
  `island args` output, and an older binary's sessions and file checks.
  Sidecars don't count: one carries no traffic of its own, and each lingers
  about a second after its session, which would stop sessions that end
  together from ever reaping. When either list can't be read, the
  forwarders are in use.
- **Abandoned `created` containers.** `docker run` creates and then starts in
  two requests. A client killed between them leaves a container in
  `created` for good: `--rm` acts only on exit, and docker never removes it
  (verified: `docker create --rm` stays `created`). One older than two
  minutes, the bound `sweepSidecars` already puts on a session that hasn't
  started, no longer counts for a reap. `down` still refuses while it
  exists, naming it, as it refuses for any session container; it is
  removed with `docker rm`.
- **Ownership.** Each forwarder carries `island.state=<state dir>`, the real
  path of the state dir that made it. Uses and the lock live in that dir, so
  a reap can only see the users of its own dir: it removes the forwarders its
  dir made (and unlabelled ones, from before the label) and keeps another
  dir's, saying so. `up` warns when it keeps a forwarder another state dir
  made.
- **Claim.** `ClaimForwarders` takes `LockForwarders`, takes the use, runs
  `up`, and only then releases the lock. A session holds the use until its
  docker client returns (and, through the client's copy, as long as the
  client runs); a check until its probes are done.
- **Reap.** Under `LockForwarders`: if nothing is in use, remove this state
  dir's forwarders, archiving each log as `removeForwarder` does. The network
  stays (it holds nothing open, and the next `up` reuses it). No lock, no
  reap.
- **Where reaps run.**
  1. The user's own process, when it ends: a session after its client
     returns and before its audit (the audit doesn't need forwarders and can
     be slow), a check after its probes. Also on every refusal after the
     claim. It releases its use first, then reaps.
  2. The detached refresher (ADR 0009), which a check now also starts. It
     watches the starter's pid, and on docker waits on while the use is
     still held (the client's copy) or the session container is live; then
     it reaps. Only "no such container" or a state that is over ends that
     wait: a failed `docker inspect` (a busy or restarting daemon) keeps it
     waiting. This covers an `island` killed with `kill -9`, a pane closed
     under it, or a `check` interrupted, none of which reach case 1.
- **The refresher never recreates when nothing is in use.** A refresher can
  tick between its session's end and noticing it; `Recreate` re-reads "in
  use" under the lock it already holds, and does nothing if unused.
- **`down`** refuses while a use is held, as well as while sessions run: a
  starter in its gap has no container yet.

### Why no interleaving breaks it

Uses are taken only under `LockForwarders`, in the same section as the `up`
that makes the forwarders. Reaps decide and remove under that lock too, so
each reap is ordered entirely before or after each claim. Before: the claim's
`up` sees the forwarders missing and makes them. After: the claimant's use is
locked, so the reap keeps them. The use then stays locked as long as any
process that can still create or run the session lives: `island` itself,
and the docker client, which holds its own descriptor of the same open file.
Once both are gone, the only thing that can still use the forwarders is a
session container that outlived its client, and that counts on its own.

- **Session with a sidecar, and the fallback without one.** The use is held
  from inside the claim to after the client returns; the sidecar, the
  fallback's `runArgs`, `recordStart` and the session container all start
  within it.
- **`island` killed while its client is still creating the session.** The
  client's descriptor keeps the use locked, so a reap keeps the forwarders,
  and the refresher waits on the use, then on the container, then reaps. (With
  a sidecar, the watcher stops that session anyway, because its client pid,
  `island`'s, is gone.)
- **check.** The same, from the claim to after the probes.
- **krun VM sessions on docker.** The same path (`Exec`). After a dead
  client the VM runs until the sidecar's watcher stops it; it is a live
  session container, so the refresher waits for it.
- **Several sessions starting and ending at once.** Each ender releases its
  use before it takes the lock to decide, so the ender that decides last sees
  no use from the others and reaps; any earlier one saw a use and kept. A
  starter is either before a given reap (its `up` recreates) or after it (its
  use is visible).
- **A refresher recreating mid-reap.** Both hold `LockForwarders`, so one
  finishes before the other starts. A recreation after a reap finds no running
  forwarder (`Current` is empty) and leaves it; one whose `up` would run with
  nothing in use does nothing.
- **A reused pid.** A use is a lock, not a pid, so a dead holder's reused pid
  can't keep a use alive, and a new holder that gets an old name takes over
  the unlocked file under the lock.

### What this does not protect

The invariant holds among users of one state dir. These start or run without
a use the reap can see, and can lose a forwarder:

- **A user under another state dir that reuses this dir's forwarder.** `sudo
  island` (root's `$HOME`), a harness or cron job without the shell's
  `$XDG_STATE_HOME`, or two users in the docker group with one island name
  share forwarders by name but not uses. A starter under B that finds A's
  forwarder keeps it (`up` warns), and A's last user's end can remove it while
  B's session is between its `up` and its container, or while B's `check`
  probes. Once B's session container runs, A's reap sees it and keeps the
  forwarder. Two machines on one remote engine are the same case.
- **A session run by hand from `island args` output**, from `island up` until
  its container exists.
- **An older binary's session start**, from its `up` until its container
  exists, and an **older binary's check** until its files section (whose
  containers are `island.role=check`): its route probes run in unlabelled
  containers.

### Rejected

- **Reap only in the sidecar's watcher** (host shell). It survives the client,
  but it is shell, and a session without a sidecar, and every check whose
  sidecar failed, has none.
- **Reap only in the parent process after the session returns.** It never runs
  when that process is killed, and nothing would reap after `kill -9` or an
  interrupted check.
- **Decide from docker alone (session and sidecar containers).** Nothing is
  visible in the gap between `up` and the sidecar, and nothing at all for the
  fallback until the session container exists, nor for a check whose sidecar
  failed. Holding `LockForwarders` through the whole start instead would block
  every refresher and other starter for as long as a sidecar image build.
- **A pid file per user.** A reused pid would look alive; it errs safe (a
  leak), but a lock has no such error.
- **Run unprotected when a use can't be taken**, as the first version of this
  change did. A full state disk is enough to cause it, and the session then
  depends on no other session of its island ending while it starts.
- **Lock and uses in one place per engine instead of per state dir**, to close
  the cross-state-dir case. There is no directory every user of an engine can
  write safely (`/tmp` invites another user to hold or plant the lock), and a
  root-owned use file in a user's state dir would make that user's reaps fail.
  The label turns the cross-dir removal into a kept forwarder from the other
  side, and a warning.
- **A daemon, or a systemd/launchd timer.** Against ADR 0009, and a second
  thing to install on every host.
- **Keep `unless-stopped` and stop forwarders instead of removing them.** A
  stopped container still comes back after `docker start`, and its log
  outlives the definition; the archive already keeps its connections.

## Consequences

- An island's forwarders run while one of its sessions or checks does, and
  never come back by themselves: `--restart no` covers reboots and daemon
  restarts even for forwarders that are left behind.
- A session that starts while no other session of its island runs now makes
  its forwarders: a `docker run` and a `network connect` per route added to
  its start. Each such session leaves one forwarder log archive per route
  (pruned with the state dir), and pays one more lock section at its end.
- A session or check now refuses to start when its state dir can't hold a
  lock or a use (full disk, read-only, another user's).
- `island up` makes forwarders that nothing holds: they run until a session
  or check of the island ends, or `down`.
- What still leaves forwarders behind:
  - A refresher killed, or one that couldn't start: until the next reap.
  - `island up` alone, a session from `island args` after it ends, and a
    session whose container outlived its client with no refresher: until the
    next reap.
  - Another state dir's forwarders: until a reap of the dir that made them.
  - An abandoned `created` session container younger than two minutes at the
    last reap: until the next reap (the refresher of its own session waits it
    out).
  - An older binary's forwarder that no new-binary session or check has
    touched keeps `unless-stopped` and restarts at boot until one does (or
    `down`).
- A refresher whose daemon never answers again waits for good: one idle
  process, which errs towards a leak, not a removal.
- Apple `container` forwarders get the same lifetime in ADR 0014, from
  these pieces, with differences its sessions' pinning of forwarder
  addresses forces. Seatbelt's proxy lives in its session's process and ends
  with it.

## Addendum (2026-11-24): a zombie starter, and the refresher's stderr

**Context.** On a Linux test host under docker,
`out=$(island check pi-iot 2>&1)` never returned. The refresher had the starter's stderr, so it held the
write end of the `$()` pipe. The starter exited, and the shell, still
reading that pipe to EOF, didn't reap it, and `kill(pid, 0)`, how the
refresher told whether its starter lived, succeeds for a zombie. So each
waited on the other for good. The same held for a session under any parent
that reads its output to EOF before it waits; a plain shell step, a
terminal, or `timeout` (which reaps at once) never saw it. (Go's
`Output()` reaps first, so it only waited for the refresher to end.)

**Decision.** Both halves change, each enough on its own:

- A zombie is not alive. On Linux the refresher reads the state in
  `/proc/<pid>/stat` (after the last `)`, since the command name may hold
  one). On darwin the stdlib has no `kinfo_proc` and its exported
  `Syscall6` bypasses libc, so it attaches a kqueue `EVFILT_PROC` to the pid
  instead: that fails with `ESRCH` for an exited process, zombie or not.
  When either can't tell, the process counts as alive, as before.
- The refresher's stderr is its starter's only when that is a terminal or a
  regular file; otherwise `/dev/null` (`refresherStderr`). Stdin and stdout
  were already `/dev/null`. What it would say is in
  `sessions/<session>.routes` too, so a caller that pipes stderr loses only
  the live copy, and a long session's refresher no longer holds a pipe its
  caller waits on.
