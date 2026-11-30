# ADR 0005: `island add`: tools pinned in tools.json, added at build

- **Status:** accepted (2026-11-15). Tested on the Mac: adds from a GitHub
  release, a single asset link, a repo, a local script and a local skill, a
  `vm` (Apple `container`) build and session using all of them, and `check`
  with every control blocked. Not yet built on a linux/amd64 host (docker
  or krun).
- **Date:** 2026-11-15

## Context

Putting a binary in an island meant writing Dockerfile lines by hand: a
download URL per architecture, a sha256 per architecture, an unpack step
(one calling tool's Dockerfile block for `just` is the model), or a `COPY` of a file that had to be a
Linux build for the right chip. Skills had no standard place. The owner wants
one step for each, which works for `container` and `vm` on both hosts.

The alternatives:

- **Generate Dockerfile lines** (`curl` + `sha256sum -c` + `tar`). This keeps
  everything in the Dockerfile, but every format (zip, xz, a bare binary, a
  tree) needs its own shell in every image, the image needs `curl`, and edits
  to the Dockerfile collide with the owner's.
- **A drop-in `bin/` directory.** Simple, but it takes no link and doesn't pin.
- **Fetch on the host at build, add with `COPY`.** Chosen.

## Decision

- `island add NAME SOURCE` pins what SOURCE names in the island directory,
  checking it before anything is written:
  - a GitHub release, an asset link, or `owner/repo[@tag]` pins the Linux
    amd64 and arm64 assets by URL and sha256 in `tools.json`, and opens each
    to confirm it holds a binary for its architecture;
  - a repo or folder link pins the source tarball at a commit, as a package,
    or vendors it into `skills/` when it is a skill;
  - another URL pins that file;
  - a local file or directory is copied into `tools/` (or `skills/`).
- `island build` stages, for the host's architecture, the binaries
  (`.island-build/bin`) and packages (`.island-build/src`) in the island
  directory, and writes `.island-build/Dockerfile`: the island's own
  Dockerfile plus `COPY` lines to `/usr/local/bin`, `/opt/src` and
  `/opt/skills`, and `ENV PATH` for packages' `bin/`. It builds with `-f`
  pointing there, and removes the staging afterwards.
- The context stays the island directory. `container build` has `-f` but no
  `--build-context`, and copying the directory elsewhere would copy what it
  holds (a `pi` island's `agent/auth.json`).
- Downloads are cached by sha256 in the user cache directory, and a mismatch
  fails the build.

## Consequences

- One mechanism serves docker, krun and Apple `container`. Seatbelt has no
  image and says so at build.
- The image needs nothing for this (no `curl`, `tar` or `xz`). Only `COPY`s
  are added, and they work under any `USER`.
- Archives are opened on the host with Go's standard library. For xz and
  zstd, the host's `xz` or `zstd` only decompresses into the same extractor;
  without them, the host's `tar` unpacks into a scratch directory that is then
  copied the same way. Every write and read of an unpacked tree goes through an `os.Root`, so
  no path, however its symlinks chain, reaches outside it. Checking each
  link's text isn't enough: a review found `p -> q/../../../x`, which reads as
  inside but leaves when `q` is itself a link, and the tests now hold that
  archive. `..`, absolute paths, hard links and devices are dropped too.
- The architecture staged is the host's, or the one `--platform` names in
  the build args. A `FROM --platform=` in the Dockerfile isn't seen.
  **Update (2026-11-29):** an island made for another machine (ADR 0011)
  stages its target's architecture: `build` adds `--platform` for it.
- A binary built for the wrong architecture fails at `add` (both are checked),
  not halfway through a build on the other host.
- GitHub's source tarballs are pinned by sha256. If GitHub ever regenerates
  one, the build fails with a message saying to add it again.
- An island can't hold a skill or tool directory named `.island-build`, and
  two concurrent builds of one island would share it.
