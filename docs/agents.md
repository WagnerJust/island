# Agent instructions — island

Applies to all work in this repo.

## Build & test

- `just build` produces `./island`; `just install` installs it and refreshes
  any installed copies of the skill.
- Run `just check` (gofmt, `go vet`, `go test ./...`) before claiming a change
  is done.
  Two tests keep the maintainer's own machines and tools out of tracked
  files and templates. Their list is `.local/owner-setup.txt`, gitignored
  because a tracked list would publish the names; without it they skip.
- Unit tests cover config, mounts and templates without docker. Anything that
  touches the network boundary is not done until `island check <name>` passes
  against a real island. Its controls must come back blocked, not just its
  routes connected.

## Conventions

- Go 1.26, stdlib only. Single binary is the point; a dependency needs a reason
  in an ADR.
- Built-in templates live in `templates/<name>/` and are embedded. A user's
  own live in `$ISLAND_TEMPLATES/<name>/` (default
  `~/.config/island-templates/`), or at any path given to `--from`. Both kinds
  go through one rendering path, not a copy of it: rendered once at
  `island new` with `text/template`, with fields `.User`, `.Home`, `.UID`,
  `.GID`, `.Name` and `.Dir`, so a literal double brace in a template file
  must be escaped. There is no `.Cwd`: the session's working directory is
  `${cwd}` in `island.json`, expanded at session start (ADR 0012).
- A session's env and mounts come from `SessionEnv` and `SessionMounts`,
  never `s.Env` or `ResolveMounts` directly, so every backend expands
  `${cwd}` and orders mounts under it after the working directory.
- `skill/SKILL.md` is embedded and describes the CLI. Change it in the same
  commit as any change to commands, `island.json` keys or template behaviour.
- State hygiene: open work is not tracked in git. Outside contributors use
  GitHub issues; the maintainer's `.local/todo.md` holds open work only and is
  injected every session. When a task is done, move its line to
  `.local/done.md` (the archive is routed, not injected) so the per-session
  context stays small.

## Do NOT

- Never let a forwarder resolve its own upstream. It carries the route's host
  name as an alias on the island network, so it would resolve to itself;
  upstreams are resolved on the host at `up` time.
- Never let docker create a missing mount source. It makes an empty root-owned
  directory on the host; `ResolveMounts` errors instead.
- Never let rendering a template write outside the island directory or
  through a link. Writes go through an `os.Root` on it, and `X.symlink` links
  are made after every other file.
- Never recreate a forwarder that is already correct. Running sessions share
  it, and recreating it cuts their connections.
