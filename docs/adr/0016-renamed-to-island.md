# ADR 0016: The tool is renamed from `sandbox` to `island`

- **Status:** accepted
- **Date:** 2026-11-29

## Context

The tool was called `sandbox`, and so was its noun: a definition directory
was "a sandbox". "Sandbox" is also a generic word, and the name of every
other isolation mechanism this tool runs beside or is discussed with: Claude
Code's sandbox, Codex's sandbox mode, macOS `sandbox-exec`. In docs, greps
and conversation, "the sandbox" could mean any of them, and a search for the
tool's own name returned all of them. The alternatives were a qualified name
(`agent-sandbox` and the like), which keeps the collision in prose, or living
with it.

## Decision

Rename the tool, its noun and everything derived from them to `island`
(`island.json`, `ISLAND_*`, `island.*` labels, `island-*` images and
containers, `~/.config/island` and the state and cache dirs, the skill's
name), on 2026-11-29.

- The public repository starts from a fresh root commit. The history before
  the public release, including every commit under the old name, is not
  published.
- A clean cut: nothing reads the old directories, labels, env vars or image
  names. No aliases, fallbacks or deprecation notes.
- Existing installs are migrated once, by hand or by a one-shot migrate
  task on each machine. Every image is rebuilt or re-imported under its new
  name.

## Consequences

- The unpublished commits before the rename use the old name, in code and
  in these ADRs; the ADRs themselves were reworded to the new one.
- An old `sandbox` binary and an `island` binary don't see each other's
  forwarders, labels, state or images, so neither reaps, lists or stops the
  other's. They must not run side by side on one machine; remove the old
  binary when migrating.
- Anything outside this repo that named the old CLI, paths or env vars
  (deploy scripts, packaging, installed skill copies) has to change with it,
  or it breaks rather than falling back.
