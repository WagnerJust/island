# ADR 0012: One image for several definitions, and `${cwd}` in a definition

- **Status:** accepted. Unit-tested; borrowers and `${cwd}` have not yet
  been run live.
- **Date:** 2026-11-22

## Context

The use case is one built image (`pi-iot`: PI, the firmware toolchain,
Ghidra) run as several definitions. An interactive one is used by hand. An
unattended `research` one has its own system prompt, PI settings and
skills, and a script starts its sessions, each in its own working directory
inside a detached tmux session, then checks back hours later. The
definitions differ only in configuration: the command, `env`, mounts,
routes and the PI config files they mount. The definition is the reviewed
boundary that `check` proves. So nothing per-run may widen it: no `--env`
or `--mount` flag, and no session management.

Two gaps.

**Sharing an image.** `island.json` already had `"image"`, defaulting to
`island-<name>`. A definition naming another's image, with no Dockerfile,
ran on docker by accident. `build` failed on the missing Dockerfile, `add`
said to make an island, `check` failed in a probe if the image was missing,
and under `vm` on a Mac `build` tried to build a base it had no Dockerfile
for. The alternatives:

- A new key (`"from": "pi-iot"`, naming the island). It is explicit, but it
  makes one definition depend on another's *directory*: its name, that it
  is installed here, its target. It also duplicates what `image` already
  says. An export of the borrower would then need the owner's directory too.
- A template parameter, or a per-run flag naming the config to use. That is
  session management under another name.
- **`image` (chosen).** The image name is already the thing both
  definitions refer to, and it is what docker and Apple `container` key on.
  A definition with no `Dockerfile` whose image some island under
  `$ISLAND_HOME` builds is a *borrower*. That island is its *owner*,
  found by scanning, not declared. An image nobody here builds has no
  owner, which keeps working for an image built or pulled by hand.

The cost of not declaring the owner: the relationship is inferred, so it
can be ambiguous (two Dockerfiles, one image name: each build replaces the
other) or absent (the owner removed). Both are reported where they matter:
in `check`, `build`, `list` and `down`. None is a load error, except a
borrower rendered for another machine than its owner's (ADR 0011). That
borrower's absolute paths would not mean what the image was built for, so
loading refuses it.

**State in the working directory.** Each unattended session's agent state
(PI's agent dir) should live in that session's working directory, so it
travels with the results. The only way was `"passEnv":
["PI_CODING_AGENT_DIR"]`. That hands the decision, a path the session
writes, to whoever starts the session, invisible to `check`. The
alternatives:

- A template field (`{{.Cwd}}`). Templates render once, at `new`. The
  working directory is not known until a session starts, and differs for
  each.
- A per-run flag. That is exactly the boundary widening this repo refuses.
- **A run-time placeholder (chosen).** `${cwd}` at the start of an `env`
  value or a mount's `dst`. It is expanded when the session's command line
  is assembled, to the absolute working directory the session gets.

## Decision

- **Borrowers.** A definition with no `Dockerfile` runs `image` as it is.
  `build` builds nothing on docker. It succeeds naming the owner when the
  image exists, and fails with `island build <owner>` when it doesn't.
  Under `vm` on a Mac it skips the base build and derives its own
  `island-vm/<name>` from the owner's image, under base tags of its own
  name, so neither prune touches the other's. `check` prints the image and
  who builds it before any probe, and fails there when it's missing. `add`
  and `tools` refuse a borrower and point at the owner. A borrower's target
  must match its owner's in what the image bakes in: os, arch, uid, gid,
  user, home.
- **`${cwd}`.** It is recognised only as `${cwd}` or `${cwd}/<path>` at the
  start of an `env` value or a mount's `dst`, and the path must stay inside
  the working directory once cleaned. Anywhere else it is a load error. So
  is any use with `"cwd": "none"`. It expands in one place, `SessionEnv` and
  `SessionMounts` in `internal/island`, which every backend's session and
  `args` assembly calls. A mount under it goes after the working
  directory's own mount, and its mount point must already exist there,
  with no symlink on the way. Docker would otherwise make it, as root, on
  the host. Seatbelt can't remap paths and takes it in `env` only. `check`
  lists each use with `<working directory>` in its place.

## Consequences

- One image can serve any number of definitions, and each definition still
  states and `check` still proves its whole boundary. Rebuilding the owner
  changes every borrower, immediately on docker and at the borrower's next
  build on a Mac's `vm`.
- The owner is looked up by scanning `$ISLAND_HOME`. An owner kept
  elsewhere (a repo path) is not found, and the borrower reads as having
  none.
- An agent dir under `${cwd}` is writable by the session and read by the
  next session started in the same directory. That is the point: it
  travels with the results. Whoever starts the session seeds it, and an
  unattended setup should seed a fresh directory each time rather than
  reuse one.
- If images ever stop baking in the user (ADR 0011's identity-free
  alternative), the borrower's target check goes away. `${cwd}` and the
  owner lookup stay.
