# ADR 0010: island is local-only

- **Status:** accepted
- **Date:** 2026-11-22

## Context

ADR 0004 gave island a second job besides running islands: running itself
on other machines. It grew an ssh runner (`--on <host|all>`), a machine
registry (`hosts.json`, with hostname matching, `$ISLAND_HOST`, a per-host
default isolation and per-host route upstreams), per-host override blocks in
`island.json`, a version handshake that refused a remote binary built from
different source (the source digest, compared over ssh), file pushing with
rsync for `install` and `add`, and `island hosts` / `hosts sync` to inspect
and distribute the registry.

That is a remote-execution tool inside an island tool. Tools that install a
binary on a machine and run commands there already exist, and the owner uses
one. Carrying a second one here widened what had to be tested: every command
had a local and a remote path, isolation resolution had six inputs instead of
four, and the version handshake had its own failure modes. None of it changed
the boundary, which is what this repository is for.

Alternatives considered:

- **Keep it, unused.** Code nobody runs still has to stay correct, and the
  docs describing it still steer readers toward it.
- **Keep `hosts.json` for the per-machine facts only** (default isolation,
  upstreams), drop the ssh side. A second file per machine for two settings
  the definition can hold itself, since a definition is installed per
  machine anyway.

## Decision

island runs on the machine it is installed on, and nowhere else. To use it
on another machine, install it there and run it there with whatever runs
commands on that machine.

Removed: `--on`, `island hosts` and `hosts sync`, the undocumented `engines`
command, `hosts.json` and `$ISLAND_HOSTS` / `$ISLAND_HOST`, the `"hosts"`
block in `island.json`, the host-level `upstream` map, and the build
comparison (`buildinfo.Compare`, `Parse`). An `island.json` that still has a
`"hosts"` block is refused with a message saying to move it into the
definition.

Kept: `island install` (local: render or copy, build, check), `--isolation`
and `$ISLAND_ISOLATION`, `island resolve`, and the source digest in
`island version`, which still says what a binary was built from.

Isolation resolves in this order: `$ISLAND_ISOLATION`, `--isolation`, the
definition's `"isolation"`, then the strongest the definition supports
(`vm` by default; a machine that can't run it refuses). It must be in the definition's
`"isolations"`. The engine is `DefaultEngine(isolation)`: docker for
container; for vm, Apple `container` on macOS and docker with krun on Linux;
seatbelt for seatbelt. A backend this build or machine lacks is reported when
the island's backend is looked up. (For an island rendered for another
machine, the engine is the one the target's OS uses: ADR 0011.)

## Consequences

- A definition is per machine. Where a route's host resolves to loopback on
  that machine, the definition there gives the route its own `"upstream"`.
- The default isolation no longer comes from a file per machine. It is the
  strongest the definition supports, `vm` unless it says otherwise, and a
  machine without a VM runtime refuses until `--isolation` or the
  definition's `"isolation"` names a weaker one. `island doctor` reports
  what a machine can run.
- A definition with a `"hosts"` block no longer loads until it is moved into
  the definition itself.
- `island resolve` prints `isolation=… engine=… (from …)`, without `host=`.
- Running island on several machines, and keeping their binaries in step, is
  the remote-execution tool's job. `island version` (with `--json`) shows the
  source digest for it to compare.
