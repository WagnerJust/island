# ADR 0004: Hosts, and backends per isolation

- **Status:** superseded by ADR-0010 (2026-11-22), except *Backends*, the
  `"isolations"` key, `island resolve` (without `host=`) and a local
  `island install`, which stand. *Hosts*, the per-host `"hosts"` overrides
  in `island.json`, the host's default isolation, and the `hosts` and `--on`
  commands were removed: island is local-only. Originally accepted 2026-11-14: all three backends
  pass `check` with their controls: seatbelt and `vm/apple-container` on the
  Mac, `vm/docker` (krun) on a Linux amd64 host, `container` on both. A
  calling tool ran an agent task to a commit in each.
- **Date:** 2026-11-14

## Context

The owner runs islands on two machines that differ in ways a definition
can't ignore:

| | Mac | Linux host |
|---|---|---|
| user | 501:20, `/Users/alice` | 1000:100, `/home/alice` |
| container | Docker Desktop | docker |
| vm | Apple `container` (M2: no nested virt, no krun) | docker + krun (ADR 0003) |
| seatbelt | yes (macOS only) | no |
| the Linux host's name resolves to | its address on the network | loopback, so routes need `upstream` |

They want hosts declared once, the way a machine-configuration repository
declares its hosts, with per-host options, and any template installable on any host under any isolation that
host and template both support.

## Decision

### Backends

`internal/island/backend.go` defines `Backend` (Build, Up, Down, Check, Args,
Run) and a registry keyed `isolation/engine`. Isolations: `seatbelt`,
`container`, `vm`. Engines: `docker` (container and vm; vm adds krun),
`apple-container` (vm on macOS), `seatbelt`. Each non-docker backend lives in
its own package (`internal/seatbelt`, `internal/applecontainer`) and registers
from `init`; `cmd/island/backend_<name>.go` imports it. `internal/island`
never imports a backend package.

Every backend keeps ADR 0002's boundary and its `Check` proves it with
controls that must fail: the internet by address and by name, each route's
real address bypassing the forwarder or proxy, and for backends with no
mount namespace (seatbelt) reads of `~/.ssh` and writes outside the allowed
paths.

### Hosts

`~/.config/island/hosts.json`, a machine fact, so its source lives in the
owner's dotfiles and is linked; `island hosts sync` copies it to the others.

```json
{
  "hosts": {
    "mac": {
      "match": ["alices-macbook"],
      "isolation": {
        "container": {"engine": "docker"},
        "vm": {"engine": "apple-container"},
        "seatbelt": {"engine": "seatbelt"}
      },
      "default": "container"
    },
    "homeserver": {
      "match": ["homeserver"],
      "ssh": "homeserver",
      "bin": "~/.local/bin/island",
      "isolation": {
        "container": {"engine": "docker"},
        "vm": {"engine": "docker"}
      },
      "default": "container",
      "upstream": {"homeserver": "homeserver.example.net"}
    }
  }
}
```

- The current host is `$ISLAND_HOST` if set, else the entry whose `match`
  holds the short, lowercased `os.Hostname()`. No `hosts.json`, or no match:
  the anonymous host `local`, offering every registered engine. A Mac without
  a pinned `HostName` takes its name from DHCP or Bonjour (seen changing from
  `Mac.localdomain` to `MacBook-Pro-2.local` within an hour), so pin it
  (`scutil --set HostName`) or set `$ISLAND_HOST`. `island hosts self`
  prints the answer.
- `ssh` is the target for `--on`; `bin` is the remote `island`.
- `upstream` fills `Route.Upstream` for routes with that host and no
  `upstream` of their own.

### island.json additions

- `"isolations"`: which isolations the definition supports. Default
  `["container", "vm"]`, because a Dockerfile-based definition can't run
  under seatbelt. Seatbelt is opt-in: it runs host binaries, with no image,
  and can't remap paths (every mount's `dst` must equal its `src`).
- `"hosts": {"<host>": {...}}`: per-host overrides. `mounts` and `routes`
  append; `env` merges; `isolation`, `memory` and `cpus` replace. Unknown
  keys are an error, as elsewhere.

Isolation resolves in this order: `$ISLAND_ISOLATION`, then `--isolation`,
then `hosts.<self>.isolation`, then `isolation`, then the host's `default`,
then `container`. The result must be in the definition's `isolations` and
offered by the host, or Load errors naming both lists.

### Commands

- `island hosts`: each host, which is this one, whether it is reachable,
  its isolations, and the engines its binary has.
- `island hosts sync`: copy `hosts.json` to every remote host.
- `island resolve <name>`: one line, `host=… isolation=… engine=…`. What
  callers check instead of grepping `args` (the workaround in ADR 0003).
- `--on <host|all>` for `install`, `build`, `check`, `up`, `down`, `list`,
  `args` and `resolve`: run the same command on that host over ssh with its
  `bin`. Refuses if the remote `island version --short` differs.
- `island install <template|dir> [--as name] [--isolation X] [--on …]`:
  a built-in template is rendered there with that host's user and paths, if
  not already present; a directory is copied there with rsync (no
  `--delete`, so state the island writes survives). Then build and check.
- `run` and `shell` never take `--on`: the working directory doesn't exist on
  the other host, so a session runs where its project is.

## Consequences

- Round 3: `Stopper` and `island stop`, for every backend; working
  directories are compared as real paths on both sides (macOS `/tmp`). Docker's
  backend gained a second container per session, the sidecar, whose image is
  the boundary's second pinned image after the forwarder's: built per host
  from a digest-pinned Alpine with exact package pins, which fail the build
  when Alpine supersedes them.

- Observability (round 2): backends implement `Observer` (`Sessions`, `Logs`)
  with one log line format. Seatbelt ties kernel denials to a session by
  tagging every deny rule with `(with message "<tag>")` and follows
  `log stream` live, with a canary denial to prove the stream is live,
  because `log show` takes about 9 s per hour of history. Its write rules are
  ordered by depth, and every directory between a writable root and a
  read-only mount refuses rename and unlink: without both, a nested read-only
  mount could be written or moved aside (found while a caller nested a
  read-only mount inside a writable one).

- Seatbelt is allow-default with denies, but it also denies Mach service
  lookups except libinfo, notify, logging and dirhelper, plus AppleEvents and
  signals outside the island. With file and network denies alone, a confined
  `open -a <app>` launched the app outside the island (tested 2026-11-14):
  LaunchServices was a way out. `check` also runs each control outside the
  island, and a control that fails there too counts as a failure.

- One definition, rendered per host. Mac-only extras go in `hosts.mac`
  overrides, not in a forked copy.
- Callers stop parsing `docker run` lines.
- A remote command is only as current as the remote binary; the version
  check refuses rather than running mismatched code.
