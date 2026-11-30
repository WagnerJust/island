# ADR 0011: An island records the machine it is rendered for

- **Status:** accepted. Unit-tested; `new --for`, and a build or export for
  another machine, have not yet been run live.
- **Date:** 2026-11-22

## Context

`island export` and `import` exist for a machine that can't build (no
internet). An export only fits machines with the same architecture, uid,
gid and home path as the one it was made for, because those are baked into
the image. The machine that can't build is exactly the one nobody else
matches. Example: the target is linux/amd64, 1000:1000, `/home/you`; the
builders are a Mac (arm64, 501:20, `/Users/you`) and a Linux machine that
differs in gid only.

Identity came from the running process at three points: `new` rendered the
uid, gid, user and home into the Dockerfile (`user.Current()`), `new`
rendered `{{.Dir}}` (the island's own directory) into `island.json`, and
`export` stamped the manifest from the exporting machine. The last one was
a latent bug: the manifest described the exporter, not what the images were
rendered for.

Two ways to fix it:

- **Identity-free images.** No rendered user: `--user`, `HOME` and a passwd
  entry supplied at session start, and `{{.Dir}}` resolved at load. This is
  the more principled fix: one image fits any user. It is not being done
  now, because it changes how all three backends start a session, and it
  touches the write boundary (mount-point parents under home, tools that
  need a passwd home). None of that has been run live, even in its present
  form.
- **Record the target (chosen).** An island records the machine it is
  rendered for, and every later step uses the record. This is mostly not
  throwaway. The target's architecture, the cross-platform build, the
  cross-platform helper images and a manifest stamped from a record are all
  still needed with identity-free images. Only the uid, gid and home fields
  of the record would go.

## Decision

- `island machine` prints this machine as JSON: `os`, `arch`, `uid`,
  `gid`, `user`, `home`, `root` (the island root, `$ISLAND_HOME`
  honoured). Nobody types the numbers.
- `island new <name> --from <t> --for FILE` validates the file and renders
  the template with the target's user, home, uid and gid, and with `Dir` =
  `<target root>/<name>`. It stores the target as `target.json` in the
  island directory, which is still created under the builder's own root.
  Without `--for` nothing changes and no `target.json` is written. An
  island without one is for the machine it is on, as every existing
  island is.
- An island is **foreign** when its target differs from this machine in os,
  arch, uid, gid, home or `<root>/<name>`. `build`, `export`, `resolve`,
  `list`, `tools` and `add` work on it. `up`, `check`, `run`, `shell` and
  `args` refuse and name each difference, so nothing resolves mounts or
  paths that exist only on the target.
- A foreign island builds for the target: `--platform linux/<target arch>`
  is added unless the user passed a `--platform`, which must then agree.
  Tools are staged for that architecture.
- Its engine is the target's. On Linux, `container` and `vm` both run from
  one docker image, so a Mac builds a Linux target's `vm` with docker. A Mac
  target's `vm` (Apple `container`) is built only on a Mac of the same
  architecture, and refused elsewhere.
- `export` stamps the manifest from the record (arch, uid, gid, home,
  directory, and the isolation and engine the target uses), falling back to
  this machine when there is none. Docker's mover also refuses an image
  whose architecture isn't the one the island is for.
- For another architecture, the forwarder and sidecar images are pulled or
  built under arch-suffixed names (`island-forwarder:<digest>-amd64`,
  `island-sidecar:<hash>-amd64`), so the builder's own tags keep pointing
  at its own images. The builder's own forwarder tag is made first, before
  any pull for another platform. The manifest carries a `retag` map from
  each saved name to its canonical name, and `import` applies it after
  loading. A `retag` may only name images the export carries, and may only
  give helper-image names. An export with a `retag` is written as format 2,
  which older builds refuse rather than load with the helpers unnamed.
- `import` still refuses exactly as before. It warns, naming both source
  digests, when another build of island made the export.

## Consequences

- An export now means "for this target", not "from this machine". The
  manifest's machine fields describe where the images will run.
- This stays inside ADR 0010. The target file is one machine's facts, read
  once at `new`; island never contacts that machine, copies anything to it,
  or runs anything there. The person carries the file both ways.
- Building is where the cost moves. A cross-architecture build runs every
  `RUN` step under emulation, slowly the first time. A builder of the
  target's architecture differs only in identity and emulates nothing, so it
  is the one to prefer.
- Build skew is the normal case unless both machines run the same build.
  The sidecar image's name and, on a Mac, the vm image's init version come
  from the build, so a different build on the target looks for images the
  export doesn't carry and wants the network to rebuild them.
- When identity-free images replace rendering, the record keeps `os`,
  `arch` and `root`. `uid`, `gid`, `user` and `home` go, and with them most
  reasons for an island to be foreign.

## Addendum (2026-11-22): an image is named and labelled for its machine

The image name came from the island's name alone, so two islands of one
name on one builder (two targets, or two `$ISLAND_HOME`s) shared a tag and
the last build won. `export` saved whatever the tag held but stamped the
manifest from `target.json`, so an export could describe one machine and
carry another's image; `import` accepted it and sessions ran with the wrong
uid, gid and home.

- **Name.** An island with a `target.json` and no `"image"` defaults to
  `island-<name>-<arch>-<uid>-<gid>-<8 hex>`, the hex from the digest
  below. It is derived from `target.json` alone, which travels in the
  directory, so builder and target agree on it. Apple `container`'s
  `island-vm/` and `island-vm-base/` names and the export file name take
  the same suffix. Without a `target.json` nothing changes; an explicit
  `"image"` is always used as written.
- **Label.** `build` passes `--label island.target=<sha256 of os, arch, uid,
  gid, user, home, directory>` (from `target.json`, else this machine with
  the island's directory where it is) and readable `island.target.<field>`
  labels, on docker and on both of Apple `container`'s builds. `export`
  refuses a label that differs from that identity, and a missing label when
  there is a `target.json`; `check` prints the comparison as one line, a
  warning when the label is missing. `run` doesn't inspect.
- The name prevents the collision; the label catches what the name can't:
  two `$ISLAND_HOME`s with no `target.json`, an explicit `"image"` shared
  by hand, a tag moved by something else. Verification is a function of
  (labels, expected identity), so an island that borrows another's image
  passes the owner's identity.
- The label records what the build was asked for, not what the Dockerfile
  did: a Dockerfile edited by hand to render another user still passes.
