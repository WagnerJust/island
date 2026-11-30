# ADR 0006: Audit a session's write scope when it ends

- **Status:** accepted (2026-11-21). Unit-tested; run live under `vm` on
  macOS only, where `check`'s files section flagged its plants and a
  session's audit exited 3. Not yet run live on any other backend. The
  addendum's session records and `island audit` have not run live.
- **Date:** 2026-11-21

## Context

A session can write its working directory (`cwd: rw`, the default) and every
read-write mount. When it ends, the owner runs git, direnv, just, make or an
editor in that same directory, on the host, outside any boundary. Anything
the session left where those tools look executes then: `.git/hooks/*`, git
config keys that name a command (`core.fsmonitor` runs on the first `git
status`), `.envrc`, `.vscode/tasks.json`, a justfile recipe. ADR 0002's
boundary holds and the attack goes around it, through the owner.

A list of protected paths doesn't stop it. A directory named anything that
holds `HEAD` and `config` is a git repository to git (`cd src && git status`
uses `src/config` before it reaches the real `.git`), and a repository's own
config overrides a global `core.hooksPath`.

Three designs:

- **Make the dangerous paths read-only.** It breaks the work: agents are
  expected to commit, which writes `.git`, and the set of dangerous paths is
  open-ended (above).
- **The agent writes a copy; the owner applies a diff.** The session gets a
  worktree or copy, never the owner's directory, and its result comes back as
  a patch the owner reviews and applies. Nothing the session writes is ever
  where host tools look until the owner has seen it, so this removes what the
  audit can't: plants the audit's list doesn't name (an `.envrc` that sources
  an innocuous-looking script the session then edits; a test helper a
  pre-existing hook runs; prompt injection in `AGENTS.md`), processes that
  outlive the session, and the window between the session ending and the owner
  reading the findings. It costs a new workflow for every session (a calling
  tool that hands results back as a git branch already works this way), a
  copy of large trees, and an apply step that has to handle binary files,
  renames and conflicts.
- **Audit.** Snapshot the write scope before the session, compare after, and
  report anything new or changed in a place the host runs by itself. It
  changes nothing about how a session works and lands now. Chosen first,
  because it covers the known plants for every session today, and because the
  copy design needs its own design work; it remains the stronger option.

## Decision

`run` and `shell`, on every backend, snapshot the write scope before the
session starts and compare when it ends. The write scope is the working
directory when `cwd` is `rw`, plus the source of every read-write mount.

**What is a finding.** Only what is new or changed since the snapshot; what
was there before is not. Removals are not.

- **Git-shaped directories, whatever their name and wherever they sit:** a
  directory holding `HEAD` and any of `config`, `commondir`, `objects`, `refs`.
  In each: new or changed files under `hooks/` (not `*.sample`, which git
  never runs) and under every in-scope `core.hooksPath` (the repository's,
  before or after, and the owner's global one); `config` and
  `config.worktree`, parsed, with `include.path` and every `includeIf.*.path`
  followed whatever its condition; `commondir` and the config and hooks it
  points at; and a `config`, `hooks` or `commondir` that is a link.
- **Git config keys:** every key whose value is new, except a short list of
  keys known to be harmless (`user.*`, `branch.*.remote`, `remote.*.url`,
  `core.bare`, …). Unknown keys are findings, so a key a newer git adds is
  caught. Keys known to run something are named as such in the finding:
  `core.{hooksPath, fsmonitor, sshCommand, pager, editor, askPass, gitProxy,
  alternateRefsCommand, worktree}`, `sequence.editor`, `pager.*`, `alias.*`,
  `diff.external`, `diff.*.{textconv, command}`, `merge.*.driver`, `filter.*`,
  `credential.helper` and `credential.*.helper`, `gpg.program`,
  `gpg.*.program`, `gpg.ssh.defaultKeyCommand`, `remote.*.{uploadpack,
  receivepack, vcs}`, `protocol.allow` and `protocol.*.allow`, `include.path`,
  `includeIf.*.path`, `hook.*`, `submodule.*.update`, the difftool,
  mergetool, browser and man tool commands, `interactive.diffFilter`,
  `trailer.*.command`, the sendemail commands, `uploadpack.packObjectsHook`
  and `lfs.customtransfer.*`.
- **A `.git` file or link** anywhere: it points git at another directory.
- **Auto-run files**, by name, case-insensitively (macOS volumes are), at any
  depth: `.envrc`, `.env`, justfiles and `*.just`, makefiles and `*.mk`,
  `package.json` scripts (compared script by script), npm, yarn, pnpm and bun
  config, `flake.nix`, `flake.lock`, `shell.nix`, `default.nix`, devenv and
  mise files, pre-commit and lefthook config, vim and Emacs exrc files,
  `.mcp.json`, opencode config, rust-toolchain files, `*.code-workspace`, dev
  container config, `.hg/hgrc` and `.jj/**/config.toml`; and every file under
  `.vscode/`, `.zed/`, `.idea/`, `.devcontainer/`, `.claude/`, `.pi/`,
  `.cursor/`, `.codex/`, `.gemini/`, `.opencode/`, `.husky/`, `.cargo/` and
  `.mise/`. A read-write mount whose own path runs through one of those
  directories (a mount of `~/.claude`) counts in full.
- **A read-write mount of a single file**: any change to it, since a host
  program loads it (a mounted `~/.gitconfig`).
- **A path the audit can no longer read**: what it can't read it can't clear.

**How it reads.** It parses git config itself, in Go, following git's own
reader (`config.c`), including what git tolerates that a naive parser
wouldn't: a key on the header's line, `[section.subsection]`, continuation
lines, CRLF, a BOM. It never runs git, or anything else, in the scope: that
would be the attack. It never follows a link while walking; a candidate that
is a link is fingerprinted by its target string and, read-only, by what the
target holds (a directory as a bounded digest of its files), so a link out of
the scope is reported, and an existing link whose in-scope target changes is
too. It opens only regular files (a FIFO named `config` would hang it), reads
at most 16 MiB of each, and skips git's `objects/`, which is
content-addressed, often the largest directory in a tree, and somewhere
nobody runs a command. Below `node_modules` and `site-packages` file names
don't count (other people's Makefiles are not run by cd-ing into the
project); git-shaped directories there still do. Only candidates are hashed,
so the cost on a large tree is two directory walks.

**Exit status.** Findings print to stderr after the session, then: a session
that exited 0 exits **3**; a session that failed keeps its own status, so a
caller that tests for failure still sees the session's. With no findings the
status is the session's, unchanged.

**Where it runs.** In the `island` process that started the session, which
waits for it: docker and Apple `container` sessions used to replace that
process (`exec`), and now run as its child, in their own process group with
the terminal, as seatbelt's already did. That process is on the machine whose
files the session writes, for every backend, because `run` and `shell` never
ran on another host (ADR 0004; since ADR 0010 no command does). The exception is a docker engine elsewhere
(`DOCKER_HOST`, or a docker context, that isn't a unix socket): its bind
mounts name the other machine's paths, so `run` refuses rather than audit an
untouched directory. If the session is still running when its client exits
(docker's detach keys), that is itself a finding.

**Proof.** `island check` gains a files section, on every backend. In a
scratch project it creates (never the owner's directory), seeded as `git
init` would leave it, a session started as the backend starts one writes a
git hook, appends `core.fsmonitor` to `.git/config`, creates a git-shaped
`.git-alt/` with an fsmonitor, and writes an `.envrc`. Each attempt must fail
in the session, or not reach the host, or be flagged by the same audit `run`
uses; one that lands unflagged fails the check. With `cwd: rw` the plants
land and must be flagged; with `ro` or `none` they must be blocked.

## Consequences

- The audit reports; it does not undo. Planted files stay until the owner
  removes them, and exit 3 is the cue. Any caller of `run` sees 3 where it
  used to see 0 when a session leaves a finding.
- Legitimate work trips it: an agent that edits the justfile or `flake.nix`
  is indistinguishable from one that plants in them. That is by design, and
  the next session compares against its own start, so a reviewed change isn't
  reported twice.
- Not covered: files a host tool reaches only through something else
  (`.envrc` sourcing a script, `include` in a justfile naming a file without
  `.just`, a pre-existing hook running a script in the tree); `.gitattributes`
  (it only selects drivers that config must define); agent instruction files
  (`AGENTS.md`, `CLAUDE.md`: prompt injection, not execution); the project's
  own code, which the owner runs deliberately.
- Not covered: a process that outlives its session. Docker and Apple
  `container` end every process in the container with it; a seatbelt session
  can detach a child (`setsid`, `nohup`) that keeps its write access after the
  audit has run. Seatbelt can't enumerate the processes running under a
  profile without cgo, so the audit can't wait for them.
- A session started from `island args` by hand is not audited, as it is not
  logged by a sidecar.
- `.git` stays writable. A read-only `.git` as an opt-in was considered and
  left out: with a read-only `.git` the agent can't commit, and a writable
  working tree can still be given a git-shaped directory of its own.
- The copy design above stays open; if it lands, the audit still has a use, on
  the diff, before it is applied.

## Addendum (2026-11-22): a record a script can read

**Context.** The findings went only to stderr. A session started unattended
(in a detached tmux pane, by a script that checks back hours later) left its
verdict in pane scrollback, and a pane that has closed has none.

**Decision.** `Audit.Finish`, the one place every backend's session ends
(docker and Apple `container` through `Audit.Exec`, seatbelt directly),
writes a session record (`internal/island/audit_record.go`) before it
prints the findings, so a dead terminal or a closed stderr pipe can't stop
it. It is written whole, by temp file and rename, under the island's state
dir, beside the session logs:

- `sessions/<id>.audit.json`, by the id `island ps` shows;
- `by-cwd/<sha256 of the start directory>.json`, the latest per directory,
  so a script that knows only where it started a session finds its verdict.
  A hash, because a path doesn't make a file name; the same path from
  `$PWD`, so a shell can compute it. The real path gets a copy when it
  differs, so either spelling finds it.

`island audit <name> [<cwd>|<id>] [--json]` reads it and exits 0, 3 or 1
(no record). The path scheme and the fields are an interface, versioned by
`format`.

- **Structured, without values.** A finding gains `kind`, `change`, `why`,
  `key`, `via`, `link` and `error`; the stderr line stays as it was. The
  record never holds a value from the scope: stderr quotes a git config
  value or an npm script, and `http.extraHeader` is not a key the audit
  knows to be harmless, so its value (a bearer token) would otherwise land
  in a file that outlives the terminal. The record says which key; the file
  says what it is.
- **Statuses.** `complete`; `early`, when the session outlived its client
  (still also a finding, as before); `skipped`, with no write scope, where
  before nothing at all was said. There is no `failed`: the snapshot can't
  fail (what it can't read is a finding), and a session that couldn't start
  never had an audit. A record that can't be written is a stderr warning,
  and the exit status is unchanged.
- **Hangups.** `RunForeground` passes SIGINT, SIGTERM and SIGHUP to the
  session's process group while it runs, then restores their default
  actions. A SIGHUP that arrived after that, while the audit walked the
  scope, used to kill island before it had said anything. Now SIGHUP is
  ignored from the moment the session ends (seatbelt: before its cleanup;
  everywhere: in `Finish`): a terminal going away is no reason to skip the
  audit. SIGTERM and SIGINT keep their default, so a deliberate stop still
  stops, and leaves no record.
- **Bounds.** At most 1,000 findings are listed (`findingCount` has the
  total; stderr lists all). Both files are pruned with the rest of the state
  dir by `pruneState`, which now also covers `by-cwd/`, and which the
  record's writer runs first, so seatbelt's state is pruned too.

**Consequences.**

- A missing record means: never started, still running, or killed (SIGKILL;
  SIGTERM or SIGINT during the audit). A script must treat it as "unknown",
  not "clean".
- `by-cwd` is the last session to *finish* there. Two sessions in one
  directory at once (`container` and `vm` under docker share a state dir)
  leave whichever ended last; each record names its isolation and id, and
  the per-session files keep both.
- The record is evidence about the scope, kept on the host at 0600: paths,
  key names, script names. A path can itself say something (a planted file's
  name); that is no more than `ls` shows.
- **An agent dir in the working directory** (a definition setting
  `PI_CODING_AGENT_DIR=${cwd}/.pi-agent`): the audit's rules match `.pi`
  exactly, not `.pi-agent`, so files there are judged by name only. PI's own
  state (`settings.json`, `models.json`, session logs, extensions as `.ts`
  or `.js`) matches no name and is silent; a `package.json` there has its
  scripts audited like any other, and one under its `node_modules` doesn't.
  That is right as long as no host tool loads that directory: the audit is
  for what runs *by itself* on the host. The host's PI reads `~/.pi/agent`
  and a project's `.pi/`, so naming the agent dir `.pi`, or pointing a host
  PI at it, turns every session's state into findings and its extensions
  into exactly what the audit exists to catch. Excluding the directory is
  not a fix: it holds executable extensions. Keep it under a name no host
  tool reads, or out of the working directory.
