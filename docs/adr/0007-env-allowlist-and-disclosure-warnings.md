# ADR 0007: Named environment only; disclosure warnings, not refusals

- **Status:** accepted (2026-11-21). Unit tests pass; sessions and `check`
  have run with it under `vm` on macOS only. Not yet run live: a probe that
  an unnamed variable doesn't reach a session, and the warnings checked
  against a real island.
- **Date:** 2026-11-21

## Context

ADR 0002 bounds a session's network and filesystem. Two other ways for a
secret to leave stayed unstated: what the session can *read* (its
environment, its mounts, its working directory), and routes whose upstream
can fetch arbitrary URLs, so that anything the session sends through them
can go anywhere.

What each backend did with the environment before this change:

- **docker** (container and vm): `docker run` gives a container the image's
  `ENV`, `-e K=V` for each `env` entry, and `-e K` for each `passEnv` name
  set in the CLI's environment. Nothing else. Already correct.
- **Apple `container`**: the same flags, plus island-init's own
  `ISLAND_*` inputs, which a definition can't set. Already correct,
  given that `container` resolves a bare `-e K` from its own environment as
  docker does.
- **seatbelt**: a native process, so it would inherit everything. The
  session's `exec.Cmd` already set a fixed environment: a base (`PATH`,
  `HOME`, `USER`, `TERM`, `LANG`, `SHELL`), `TMPDIR`, the proxy variables,
  `env` and `passEnv`. Two gaps: the unified-log canary ran
  `sandbox-exec -f <session profile> touch` with the whole host environment,
  and `island args` printed every `passEnv` value in its `env -i` line.
- **Remote commands** (ADR 0004; removed by ADR 0010): ran only `install`,
  `build`, `check`, `up`, `down`, `list`, `args` and `resolve`, never a
  session. They added no variables; ssh sends what `SendEnv` lists (`LANG
  LC_*` by default on macOS), and on the remote host that reached a session
  only through `passEnv`.

Alternatives for secrets that a session can read:

- **Refuse** a mount or name that looks like a secret. A name heuristic is
  wrong both ways, and some matches are intended: the `pi` template mounts
  its own `agent/auth.json`, which PI needs.
- **Read contents** (entropy, key headers). Slower, still heuristic, and it
  means island reads every mounted file.
- **Warn by name in `check`.** Chosen.

For routes, whether an upstream can fetch arbitrary URLs is a fact about a
service island can't observe. Method and path rules would need a proxy that
parses requests, which forwarders deliberately don't.

## Decision

- **Rule:** nothing from the host environment reaches a session unless
  `env` or `passEnv` names it. Seatbelt's base is the one fixed exception,
  because a host binary needs `PATH` and `HOME` the way an image supplies
  them. The canary now runs with an empty environment, and seatbelt's `args`
  prints `K="$K"` for a `passEnv` variable, as docker's prints `-e K`. Each
  backend has a test that an unnamed variable doesn't arrive; seatbelt's runs
  `/usr/bin/env` under `sandbox-exec`.
- **A route field, `"fetches": true`**, set by the owner: a fetching route
  (`CONTEXT.md`). No template marks one.
- **`check` warns, never fails**, after the backend's own probes, for every
  mounted file that looks like a secret, every `env`/`passEnv` name that
  does, and every fetching route. The warnings are printed in
  `cmd/island`, around `Backend.Check`, rather than in each backend, so a
  backend can't lack them.
- **Directory mounts are walked within bounds:** 4 levels, 10,000 entries per
  mount, no `.git` or `node_modules`, no symlinked directories. A walk that
  hits the entry bound says so.
- **The working directory is checked at `run` and `shell`**, on stderr,
  since `check` doesn't run from the directory a session will.

## Consequences

- The warnings are only as good as a name match: a key named `prod.pem`
  passes silently, and a `credentials.go` warns. The list is in
  `internal/island/disclosure.go`.
- A `check` of the `pi` island warns about `agent/auth.json` every time, by
  design: the warning is a disclosure to accept, not a fault to fix.
- `fetches` is an `island.json` key, so renaming it later breaks
  definitions that use it (unknown keys are an error).
- A future request-parsing route type (a TLS-terminating HTTP route) can
  refine a fetching route with method or path rules; this ADR adds none.
