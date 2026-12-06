---
name: island
description: >-
  Create, edit, build and run islands — containers that can write only to the
  project they're started in and reach only the hosts they name — with the
  `island` CLI. Use when the user wants to sandbox, isolate or contain an
  agent (PI, a local model, a script), make a new island or template, give an
  island access to another MCP server, extension, tool or host, or check that
  an island's network boundary holds. An island is this tool's sandbox:
  "sandbox this agent" means put it in one.
---

# island

`island` runs a command in a Docker container with two boundaries:

- **Writes.** The only read-write mounts are the current directory and what the
  definition marks `"rw": true`. Everything else on the host is invisible.
- **Network.** The container sits on an `--internal` docker network with no
  route anywhere. Each allowed host gets a forwarder container that passes TCP
  through to that one upstream, and carries the host's name as a DNS alias. So
  inside the island, `https://search.example.net/mcp` works unchanged,
  TLS still verifies, and nothing else connects.

Run `island help` for the full command list.

## An island is a directory

`~/.config/island/<name>/` (or `$ISLAND_HOME/<name>/`, or any path containing a
slash). It holds:

- `island.json`, which is the definition (see below).
- `Dockerfile`. The directory is the build context. An island without one
  runs another island's image (*One image, several islands*).
- `tools.json`, `tools/` and `skills/`, if `island add` put anything in it
  (see *Adding things*).
- Anything else the image or the mounts need.

## Making one

```sh
island doctor                       # on a new machine: which isolations can run, what is missing
island templates                    # built-in and your own
island new <name> --from pi         # or base, a template of yours, or a path
# edit ~/.config/island/<name>/island.json and Dockerfile
island build <name>
island check <name>                 # must pass before you hand it to the user
cd <project> && island run <name>
```

Templates, built-in or the user's own, are rendered once at `new` with
`text/template`. `{{.User}}`, `{{.Home}}`, `{{.UID}}` and `{{.GID}}` are filled
in so the image's user matches the host user (with `--for`, the target's),
`{{.Name}}` is the island's name, and `{{.Dir}}` is its own directory. Any other
field is an error (`missingkey=error`); a literal `{{` is written `{{"{{"}}`. A
template file named `X.symlink` becomes a symlink `X` whose target is the
file's rendered content. After that the directory is plain files: edit it,
don't re-run `new` over it. `new` refuses to overwrite, and on any error
removes what it created (the island directory and parents it made), nothing
else.

## Templates

Built in (the user's own are under *Your own templates*, below):

| template | what it is | edit after `new` |
|---|---|---|
| `base` | Debian, git, python, ripgrep, fd; a shell; no routes | nothing; add routes and mounts as needed |
| `pi` | PI (npm `@earendil-works/pi-coding-agent`, pinned), agent dir `agent/` in the island directory (`PI_CODING_AGENT_DIR`, mounted rw), nothing from the host's `~/.pi/agent`; `extensions/` mounted read-only and listed in `agent/settings.json`, empty: island ships no PI extensions, put your own there (see `extensions/README.md`); one route, to a placeholder model endpoint | the endpoint (below) |
| `iot` | firmware toolchain, no agent: moria, mithril (CVE mirror fetched at build), mitmrouter source, `file`, `xxd`; a shell; routes to `github.com` and `release-assets.githubusercontent.com` for `mithril --fetch-db` | nothing |
| `pi-iot` | `pi` + `iot`'s toolchain + Ghidra 12.2 headless (JDK 25) at `/opt/ghidra`, `ghid` on PATH, jadx 1.5.7 CLI at `/opt/jadx` (`jadx` on PATH), a `ghidra` skill in `skills/`; no GitHub route, `MITHRIL_NO_FETCH=1` | the endpoint (below) |

A template file `SETUP.md` is printed by `new` (and by `install` when it
renders a template) and stays in the directory. Show it to the user.

**The endpoint (`pi`, `pi-iot`).** PI always calls `http://model/v1`; the
route `{"host": "model", "port": 80, "upstream": "model.example:8080"}` carries
it. The placeholder is reserved so it never resolves: an unedited island
fails at `check`/`up`/`run` with `resolving model.example`.

- To set or move the endpoint, change only that route's `"upstream"` (name or
  address, with `:port`; loopback is refused), then `island up`.
- `agent/models.json`: the model's `id`, `contextWindow` and `maxTokens`, one
  entry per model served. `baseUrl` stays `http://model/v1`.
- `agent/settings.json`: `defaultModel` = one of those ids (`defaultProvider`
  is `endpoint`).
- An https endpoint can't sit behind another name (its certificate is for its
  own): use its name as the route `host`, port 443, no `upstream`, and
  `https://<name>/v1` as `baseUrl`.

A key belongs in an http route's secret, not in `models.json`, which the
session can read.

**Skills.** `agent/settings.json` has `"skills": ["/opt/skills", "/opt/src"]`,
PI's own setting: skills from `island add` (in `/opt/skills`) and packages'
`skills/` (in `/opt/src`) load with no extension. PI skips dot directories, so
add `/opt/src/PKG/.agents/skills` (or `.claude/skills`) by hand when a package
keeps them there. Both directories exist in the image even when empty.

**Building.** `island build <name>` builds for the host's architecture:
linux/amd64 on x86_64 Linux, linux/arm64 on arm64 Linux and on Apple silicon
(Docker Desktop and Apple `container`). Every template supports both:

- base images pinned by multi-arch index digest;
- the user is rendered from the host at `new` (501:20 and `/Users/...` on
  macOS, typically 1000:1000 and `/home/...` on Linux; an image user already
  holding the uid, like the node image's `node`, is removed). Render on the
  machine that runs it (`island install <template>` there);
- moria and mithril compile with `-j2`, Ghidra's natives with two gradle
  workers, sized for an 8 GiB build VM. A killed compile means the builder
  needs more memory, not that the island's `memory` is too low;
- Ghidra's release has native decompiler binaries for linux x86_64 only, so on
  arm64 the build runs Ghidra's `buildNatives` (gradle pinned by sha256) and
  fails if no decompiler results.

`iot` and `pi-iot` cache the CVE mirror in a layer; refresh with
`island build <name> --build-arg CVE_MIRROR_DATE=$(date +%F)`.

The Dockerfiles share blocks between `# [shared:NAME]` and
`# [/shared:NAME]` (packages, user, PI install, firmware toolchain and its
pinned commits); `pi-iot` is the union of `pi` and `iot`. When changing a
built-in template, change a shared block in every template that has it:
`internal/island/templates_test.go` fails otherwise, and also fails on
anything personal in `templates/`.

### Your own templates

A template is a directory laid out like `templates/<name>/`: `island.json`
(required; its `"description"` is what `island templates` shows), usually a
`Dockerfile` (a borrower's template has none), an optional `SETUP.md`, and
anything else the image or mounts need. A user's template renders by the same
code as a built-in, with the same fields. Use one when the user wants another
agent or harness than PI, or tools they always want baked in, rather than
editing a built-in after every `new`.

- **Where.** `$ISLAND_TEMPLATES/<name>/` if set, else
  `~/.config/island-templates/<name>/` (a sibling of the island root, never
  inside it). Each subdirectory with an `island.json` is a template named after
  the directory, which may itself be a symlink (to a repo). The name must be
  a valid island name (lowercase letters, digits, `-`, `_`): others are left
  out of the listing and refused by name. A directory there without
  `island.json` is an error, never a fall-through to the built-in of that
  name. A missing templates directory is not an error. `$ISLAND_TEMPLATES`
  that is the island root, is inside it or contains it is refused.
- **`--from X`** (also with `--for`): X is a **path** when it is `.` or
  contains `/` (`./mine`, `/abs/dir`, `~/t/agent` after the shell expands it),
  the same rule as island refs; that directory is the template. Otherwise X is
  a **name**: the user's templates first, then the built-ins. A path with no
  `island.json` is refused before anything is written; an unknown name's error
  lists both sets.
- **Shadowing.** A user template with a built-in's name (`pi`) is used instead
  of it. Allowed; `island templates` marks it and `new` says so.
- **What rendering a user template holds to.** The island directory is the
  build context and is read by `check` and sessions:
  - writes stay inside the island directory; `X.symlink` links are made
    last, after every other file, so nothing is written through one;
  - a symlink inside the template (file or directory) is refused, naming it,
    not copied or followed: a link to `~/.ssh` would copy keys in. Use
    `X.symlink`;
  - a file with more than one hard link is refused (copy it in), as is
    anything not a regular file or directory;
  - permission bits are kept, masked to `0755` (`0600` stays `0600`);
    directories keep theirs plus owner `rwx`. Built-ins get 0666 files and
    0755 directories, before the umask;
  - `.git` (directory or file, any depth) is skipped; nothing else is;
  - on a case-insensitive file system, a name differing only in case from
    another entry is refused.
- **`island templates`** prints one line per template, sorted by name: two
  spaces, the name padded, the description, two spaces, then the source last
  (`built-in`, or the template's directory with `~` for `$HOME`). A user
  template's description is rendered with this machine's fields. A shadowing
  pair is listed yours first, the order `new` looks them up in; the
  descriptions start `(shadows the built-in)` and `(shadowed by yours)`.
- **`new`** prints `created DIR from template X`, X the built-in's name or the
  user template's directory, plus `(yours; shadows the built-in NAME)` when it
  does. It refuses an island directory inside the template.
- **`install NAME`** resolves NAME the same way (user first). `install DIR`
  still copies a ready island directory with rsync, unrendered: for a template
  at a path, `new NAME --from DIR` and then `install NAME`.

A template is trusted input, like a Dockerfile the user wrote. Read one from
someone else before building it.

## island.json

```json
{
  "description": "one line",
  "image": "island-<name>",
  "command": ["pi"],
  "shell": ["bash"],
  "cwd": "rw",
  "routes": [{"host": "homeserver", "port": 80}],
  "mounts": [{"src": "agent", "dst": "~/.config/island/<name>/agent", "rw": true}, {"src": "~/datasets", "ro": true}],
  "env": {"PI_OFFLINE": "1", "PI_CODING_AGENT_DIR": "~/.config/island/<name>/agent"},
  "passEnv": ["TERM", "COLORTERM"],
  "memory": "8g",
  "cpus": "6",
  "isolation": "container"
}
```

- `command` is required: what `island run` starts. Arguments after the name
  are appended to it, never in place of it: with `"command": ["pi"]`,
  `island run NAME -- --model m 'go'` runs `pi --model m 'go'`, and
  `island run NAME -- pi …` would run `pi pi …`. Put them after `--`: before
  it, a word starting with `--` is read as island's own flag and refused.
  `island args NAME -- …` prints the full command line without running it.
  `island shell` runs `shell` instead.
- `image` defaults to `island-<name>`, or for an island with a
  `target.json` (`new --for`) `island-<name>-<arch>-<uid>-<gid>-<hash>`.
  `shell` defaults to `["bash"]`. An island with no `Dockerfile` whose
  `image` is another island's runs that image (*One image, several
  islands*).
- `${cwd}` at the start of an `env` value or a mount's `dst` is the session's
  working directory, absolute (*The working directory: `${cwd}`*). Nowhere else.
- `cwd`: how the directory you run from is mounted. `rw` (the default), `ro`,
  or `none`. `run` refuses to mount `/` or your home directory.
- `routes`: one per host:port the island may reach. Use the **same hostname
  the client uses** (the URL in the client's config), not an IP, because the
  alias is what clients inside resolve. The upstream is resolved on the host at
  `up` time, so names only the host can resolve (a VPN's DNS, `/etc/hosts`)
  work.
  - Add `"upstream"` when the host doesn't resolve to an address a container can
    reach. For example, on the machine named `homeserver`, `homeserver` often
    resolves to loopback (`127.0.0.2`); use
    `{"host": "homeserver", "port": 80, "upstream": "homeserver.example.net"}`.
    `up` refuses loopback upstreams with a message that says so.
    `"upstream": "name:port"` dials another port than the route's too, which
    gives a session a fixed name for a server that may move (plain http only:
    TLS verifies the name the client used).
  - Add `"fetches": true` when the upstream can itself fetch arbitrary URLs
    (a search or fetch service, a proxy): a fetching route, a way out of the
    boundary. `check` warns about each, every time. Only the owner knows which
    upstreams do; never mark one on a guess.
  - A container reaching a port on the machine it runs on goes through the
    host firewall's docker bridge interface, not the one the port was opened
    on (a VPN's, such as `tailscale0`). A port opened only on that interface
    shows up in `check` as "forwarder up, but it cannot reach …".
- `mounts`: `src` may start with `~`, or be relative to the island directory
  (then `dst` is required). `dst` defaults to `src`. A mount is
  **read-only unless it has `"rw": true`** (see *Mount modes* below). **Keep same-path mounts.**
  Configs that store absolute paths, like PI's extension symlinks and skill list,
  only resolve if the path is identical inside the container. A missing `src` is
  an error, never silently created.
- `isolation`: which boundary a session gets (ADR 0003, 0004, 0010).
  - `container`: docker, sharing a kernel. The fallback when nothing names an
    isolation; on a machine that can run VMs, set `"isolation": "vm"`.
  - `vm`: a micro-VM per session with its own kernel. On Linux, docker's
    `krun` runtime. On macOS, Apple's `container`, with an nftables firewall
    loaded inside each VM before it drops to the image's user, because
    `container`'s internal network otherwise reaches every Mac address. The
    session also runs under a seccomp filter: no `AF_VSOCK` sockets (nftables
    can't see vsock) and no io_uring (which could open sockets around it).
    The image must be Debian-based, util-linux 2.40 or later (trixie), with a
    non-root `USER`. After upgrading island, rebuild vm images.
  - `seatbelt` (macOS only): the command runs natively under a `sandbox-exec`
    profile, with a localhost proxy as the only way out, no image, and no
    system services (`open`, clipboard, keychain, AppleEvents). Every mount's
    `dst` must equal its `src`, and a read-only mount inside a read-write one
    stays read-only, renames included. Host tools see `~` as denied: git needs
    `GIT_CONFIG_GLOBAL=/dev/null`, and macOS `mktemp` ignores `TMPDIR` and
    fails. `ISLAND_DEBUG=1` logs each proxy decision.
  - Resolution order: `$ISLAND_ISOLATION`, `--isolation`, `isolation`,
    then the strongest of `isolations` (so `vm` by default). A machine that
    can't run it refuses, never falls back; `island doctor` says what a
    machine can run and what is missing. The result must be in `isolations`. The engine follows from
    it: `docker` for `container`; for `vm`, `apple-container` on macOS and
    docker with krun on Linux; `seatbelt` for `seatbelt`. Ask
    `island resolve <name>` rather than parsing `args`.
- `isolations`: which isolations the definition supports. Default
  `["container", "vm"]`; seatbelt is opt-in, since it runs host binaries.
- `memory`: what the workload gets, in docker's sizes (`8g`, `1536m`,
  `1.5g`). Under `container` it is the container's limit; under `vm` on
  macOS, the VM's RAM. Under `vm` on Linux (krun) it is the guest's RAM
  (`--annotation krun.ram_mib`), and the container's host limit is `memory`
  plus headroom, max(512 MiB, memory/16), for libkrun's VMM (ADR 0015):
  `"8g"` runs with `--memory 8704m`, so the host can lose 8.5 GiB. There it
  must parse and be over 128 MiB, needs crun 1.27.1 or later, and `check`
  proves the guest's RAM. Without `memory`, a krun guest gets crun's default
  (1 GiB) and no limit. On a cgroup v1 host, heavy guest writes to a mount
  still get the VM OOM-killed while the host's dirty thresholds are above
  the headroom; the remedy is on the host (`vm.dirty_bytes` at most 256
  MiB and `vm.dirty_background_bytes` 64 MiB were verified, or cgroup v2;
  ADR 0015, and `doctor` compares them).
- `cpus`: docker's `--cpus`, a cap on CPU time. Under krun the guest still
  sees min(host CPUs, 16) in `nproc`.
- Unknown keys are an error. That catches typos that would otherwise silently
  widen or narrow the boundary.

### Mount modes, and what `run` and `check` say

- A mount is read-only unless it says `"rw": true`. `"ro": true` is still
  accepted and changes nothing.
- Load errors: `"ro"` and `"rw"` both true; `"ro": false` without
  `"rw": true` (it used to mean writable, so it must now say so); any other
  key in a mount.
- `check` (and `install`, which ends in one) starts with the write scope:
  `write  working directory: …`, a `write  <path>` line per writable mount,
  and a count of the read-only ones.
- `run` and `shell` print one warning line on stderr when the session's
  isolation is `container` or `seatbelt`, naming what chose it (a flag,
  `island.json`, the built-in default); nothing for `vm`.
- A session's stdout is its command's output and nothing else: island's own
  lines (that warning, the `route` lines `up` prints as it makes forwarders,
  the audit) go to stderr, so `island run NAME -- … > out` holds only what the
  command wrote. The same goes for `up`, `down` and `build`; reports (`check`'s
  table, `list`, `ps`, `logs`, `audit`, `args`) stay on stdout.

## http routes

A route with `"type": "http"` keeps a secret out of the session. Its forwarder
terminates TLS, sets one header from a host secret, and dials the upstream
over its own verified TLS (ADR 0008). Other routes are pass-through, as before.

```json
{"host": "api.anthropic.com", "port": 443, "type": "http",
 "inject": {"header": "x-api-key", "file": "~/.config/island-secrets/anthropic"}}
```

- `inject.file` (a host path) or `inject.env` (a host variable): exactly one.
  `inject.prefix`, such as `"Bearer "`, goes before the value. No literal value
  exists. `env` can't also be in `passEnv`.
- The header replaces any of that name the session sends. A dummy key in `env`
  is fine.
- Sessions get the CA bundle at `$ISLAND_HTTP_CA` and `NODE_EXTRA_CA_CERTS`.
  Don't set either yourself. Non-Node clients must be pointed at that bundle.
- Never mount the secret file, the state dir (`~/.local/state/island`) or a
  directory holding them: `run` refuses. Keep secrets out of the island
  directory too.
- Backends: docker (`container`, krun `vm`) and seatbelt (`file` only).
  Apple `container` (`vm` on macOS, the default there) refuses: use
  `--isolation container`.
- `check` marks http routes and adds a `secret for host:port  hidden` control
  per route. Build with `just build`/`just install` (it runs `go generate
  ./internal/httpfwd`); a plain `go build` refuses http routes.

## One image, several islands

The island whose `Dockerfile` builds an image is its **owner**; an island
with no `Dockerfile` whose `"image"` names that image is a **borrower**
(ADR 0012). Use one when the user wants the same built tools with another
command, env, mounts, routes or PI config: an interactive `pi-iot` and an
unattended `research` run, say. Make the borrower by hand: a directory under
`$ISLAND_HOME` holding `island.json` (`"image": "island-pi-iot"`) and its
own files, never a `Dockerfile`.

- The owner is found under `$ISLAND_HOME` by image name (`:latest` and
  `docker.io/library/` normalised). None is fine: an image built or pulled
  by hand. Two owners of one image overwrite each other at every build; give
  each its own.
- `build <borrower>`: on docker it builds nothing and names the owner. It
  succeeds if the image exists and fails with `island build <owner>` if not,
  and it refuses build arguments. Under `vm` on a Mac it skips the base build
  and derives `island-vm/<borrower>` from the owner's image, which must be in
  `container`'s store (`island build <owner> --isolation vm`). Base tags and
  their prune are per island name, so neither touches the other's.
- **Rebuilding the owner changes every borrower** on docker at their next
  session. On a Mac's `vm`, a borrower keeps its derived image until `island
  build <borrower>` derives again.
- `check` starts with `image  <ref> (built by island <owner>)`, or `built by
  this island`, or `not built by any island here`. A missing image fails
  there, with the build to run.
- `add` and `tools` refuse a borrower and point at the owner. A borrower with
  `tools.json` or `skills/` fails to build.
- `target.json`: a borrower's must match its owner's in os, arch, uid, gid,
  user and home (the image bakes them in). Loading refuses a mismatch and says
  to copy the owner's.
- The image's user and home are the owner's. The `pi` templates pre-create
  only the owner's `<dir>/agent` mount point. A borrower's own agent-dir mount
  at its island directory gets its parent made by docker as root inside the
  image: the mount is writable, the directory around it isn't. `${cwd}`
  avoids that.
- `island list` prints `name  (image X from <owner>)` for a borrower and
  `name  (image X, also run by a, b)` for an owner; the name is always the
  first field. `down` on an owner names its borrowers. Removing an owner's
  image breaks them.
- `export` of a borrower carries the shared image and the borrower's
  directory. Importing two exports that share an image loads it twice; the
  last load names it.

## The working directory: `${cwd}`

`"env": {"PI_CODING_AGENT_DIR": "${cwd}/.pi-agent"}` keeps PI's agent state
in the session's own working directory: writable there, it travels with the
results, and the definition says so where `check` shows it. Prefer it to
`passEnv` for the agent dir. **Whoever starts the session seeds that
directory** (copy in `models.json` and `settings.json`), and the next session
started there reads what the last one left.

- Only `${cwd}` or `${cwd}/<path>`, at the start of an `env` value or a
  mount's `dst`. The path must stay inside once cleaned (`${cwd}/../x` is a load
  error). Anywhere else (src, routes, command) is a load error. It is not a
  template field: there is no `{{.Cwd}}`, since `new` renders once.
- `"cwd": "none"` with `${cwd}` is a load error. `"cwd": "ro"` is allowed, and
  `check` says the path is read-only.
- A mount with `dst` under `${cwd}` is mounted after the working directory,
  on top of it. Its mount point must exist in the working directory first, a
  directory or file like the source, with no symlink on the way; otherwise
  `run` refuses and names the `mkdir`. Seatbelt: `env` only.
- `check` lists each use with `<working directory>` in its place
  (`cwd   env PI_CODING_AGENT_DIR = <working directory>/.pi-agent (…)`); `args`
  prints it expanded for the current directory.
- Don't name the agent dir `.pi`: a host `pi` loads that, and the audit flags
  every file in it.

## One machine

island runs on the machine it is installed on, and nowhere else (ADR 0010).
To use it on another machine, install it there and run it there with
whatever runs commands on that machine. A definition is per machine: a route
whose host resolves to loopback on that machine gets its own `"upstream"`
there. An `island.json` with a `"hosts"` block (per-machine overrides, from
before) is refused: move what it set into the definition itself.

```sh
island install <template|dir> [--as name] [--isolation X] [-- build args]
island resolve demo --isolation vm    # isolation=vm engine=apple-container (from --isolation)
island machine                        # this machine as JSON, for new --for
```

**Prebuilt, for a machine with no network.** `island export <name> [-o
FILE] [--isolation X]` writes the island's directory and every image it
runs from (its own, the forwarder's, docker's sidecar) to one
`.island.tar.gz`. `island import <file>` writes the directory and loads the
images, with no build and no pull; then `island check <name>`. Import
refuses unless the machine has the same architecture, uid, gid, home path
(so the same island directory) and engine as the one that exported: the
image is built for that user and path. `--images-only` loads the images and
leaves an existing directory alone. The export includes whatever is in the
directory, an agent's saved credentials included; it warns about files that
look like secrets. Forwarders and probes run from the local tag
`island-forwarder:<digest>`, made from the pinned image on first use,
because a digest reference doesn't survive save and load.

**For another machine: `--for`** (ADR 0011). On the target, `island machine
> bench.json` prints its `os`, `arch`, `uid`, `gid`, `user`, `home` and `root`
(the island root there). On a builder, `island new <name> --from <t> --for
bench.json` renders the template with that user and home and with the
directory `<root>/<name>` there, and writes `target.json` into the island
directory (made under the builder's own root). Then `island build <name>`
builds for the target's architecture (adds `--platform linux/<arch>`; an
explicit `--platform` must agree) and `island export <name>` stamps the
manifest from `target.json`. An island is *foreign* when its target differs
from this machine in os, arch, uid, gid, home or directory: `build`,
`export`, `resolve`, `tools`, `add` and `list` work; `up`, `check`, `run`,
`shell` and `args` refuse, naming the differences. A foreign island's
engine is its target's: docker for a Linux target's `vm` or `container`,
also on a Mac; Apple `container` only for a Mac target, built on a Mac of
the same architecture. For another architecture the export carries the
forwarder and sidecar under `-<arch>` names (the builder's own tags are
untouched) and `import` renames them. A cross-architecture build runs under
emulation: slow the first time, so prefer a builder of the target's
architecture. No `target.json` means this machine, as before.
The image of an island with a `target.json` is named for its target
(`island-<name>-<arch>-<uid>-<gid>-<hash>`, the hash over os, arch, uid, gid,
user, home and the directory there; Apple `container`'s `island-vm/` and
`island-vm-base/` names and the export file name get the same suffix), so
two machines' islands of one name don't share a tag. `build` labels every
image `island.target=<digest of those facts>` plus readable
`island.target.arch`/`.uid`/`.gid`/`.user`/`.home`/`.dir`. `export` refuses
an image labelled for anything but what its manifest says (and an unlabelled
one, for an island with a `target.json`): rebuild. `check` prints `image
built for this machine`: `FAIL` on a mismatch, `warn` with no label. A
hand-edited Dockerfile can still disagree with its label. `import`
warns when the exporter ran another build (both `source` digests named):
build both machines from the same tree.

`island doctor` says what the machine it runs on has: OS and architecture,
docker and its daemon, the `krun` runtime and `/dev/kvm` on Linux, Apple's
`container` on macOS, and so which isolations can run, with what is missing
for each that can't. It exits non-zero when the default, `vm`, can't run. Run
it first on a new machine. It also lists forwarders whose island has no
session, sidecar or check container using them (`forwarders warn`), on docker
and, on a Mac, Apple `container` (where a session listed `stopped` for under
two minutes counts as starting), each with its engine, state, restart policy
(`unless-stopped`: starts again at every boot; Apple `container` has none),
the state dir that made it when that is another one, and what removes them:
`island down NAME` (with `--isolation container` or `--isolation vm` when the
definition resolves to another engine), or `docker rm -f` / `container rm -f`
when no definition by that name loads. That is a warning and leaves the exit
status alone. `island ps` adds a note per engine when such forwarders are
running.

`install` renders a template (by name: the user's own first, then the
built-ins; only if the island doesn't exist yet) or copies a ready island
directory with `rsync -a` (no `--delete`), then builds and checks it.

**Which build is this.** `island version` shows `source`, a digest of the
code the binary was built from, the same for every OS and arch, so two
builds of one commit with different uncommitted changes differ there;
`version --json` prints it for scripts, and `just source` computes it from a
tree.

## Seeing what sessions do

```sh
island ps [--json]                    # running sessions: island, isolation, engine, id, start, cwd
island logs <name> [30m]              # connection log, oldest first
island stop <name> all|<cwd>|<id>     # end sessions (every backend; the last one's end removes the forwarders)
island audit <name> [<cwd>|<id>] [--json]  # the last finished session's audit record
```

`ps --json`: one array, `[]` when nothing runs, of `{island, isolation,
engine, id, started, cwd}`, `started` RFC 3339 UTC (absent when unknown);
notes about a backend that can't list go to stderr; exit status as without
it.

Log lines: `<time>  <session>  allow|block  <host:port>  <detail>`.

| | allowed connections | blocked attempts |
|---|---|---|
| container (docker) | forwarder log, per session | the session's sidecar: rejected and logged, lookups of non-route names too |
| vm, Linux (krun) | forwarder log, per session | the sidecar, as for containers (it sees the VMM's connections) |
| vm, macOS | forwarder log, matched by source port | the VM's firewall log, via a root logger the session can't see or kill |
| seatbelt | the proxy's decisions | proxy refusals, plus direct connects (`*:<port>`; macOS hides the address) and DNS lookups from the unified log |

Under docker each session runs in the network namespace of its own sidecar
(`<session>-net`, the only container with `NET_ADMIN`), which logs and rejects
every attempt off the island network. Its image, `island-sidecar:<hash>`, is
built on each host on first use from Alpine by digest with pinned packages
(the first build needs the internet). A session ends when its client dies,
within about a second. `island args` prints a line without a sidecar, for
running by hand: the boundary holds, but blocked attempts aren't logged.

State lives under `~/.local/state/island/`, pruned at `up`, `logs`,
session start and each session record's write: 30 days, 64 MiB per island, forwarder archives cut to their
last 4 MiB. A forwarder's log is archived when it is removed, which
happens whenever its island goes idle (below). An Apple `container`
forwarder found running at `up` with nothing using it (left by `island up`)
is recreated once its log passes 10 MiB, and one made before logging existed
is replaced then too: never while anything uses the forwarders.
After upgrading, rebuild Apple `container` VM images
(`island build <name> --isolation vm`): sessions refuse an old init.

**Disk.** Each successful `build --isolation vm` on the Mac removes that
island's older `island-vm-base/<name>:<digest>` tags (failing to only
warns). `check` prints a `disk for …` line per filesystem it writes to:
`warn` under 10 GiB free for an image store, 1 GiB for the state dir alone;
`--` when it can't measure one (Docker Desktop's images are in its VM). A
warning, never a failure.

## Route addresses that change

While a `run` or `shell` session is up, its route upstreams are re-resolved on
the host every 30 s (ADR 0009). An address missing from two lookups in a row
is reported on the session's terminal (stderr, when that is a terminal or a
file; not when it is a pipe) and in
`~/.local/state/island/<name>/<engine>/sessions/<session>.routes`, with the
route and the old and new address. A failed lookup, or a multi-address name
that still includes the current address, changes nothing. Then: docker
recreates the forwarder (open connections through it are cut); seatbelt's
proxy re-points (nothing is cut); Apple `container` only reports it, because
each session pins the forwarder's own address, so start a new session. Before
blaming a route, look for that line. `island args` sessions have no
refresher.

## Adding things

- **An MCP server reached over the network**: add a route for its host and port,
  and configure the client as usual.
- **A binary, a package or a skill: `island add <name> <source>`**, then
  `island build <name>`. It works for `container` and `vm` on every host;
  seatbelt has no image and uses the Mac's own programs. SOURCE is any of:

  | source | becomes |
  |---|---|
  | `https://github.com/O/R/releases/tag/T`, `…/releases/latest`, or `O/R[@T]` | the release's Linux amd64 and arm64 assets, pinned by URL and sha256; their executables go to `/usr/local/bin` |
  | one asset's link (`…/releases/download/T/tool-linux-arm64`) | that asset, plus the same name for the other architecture |
  | `https://github.com/O/R` or `…/tree/REF/DIR` | the source at that commit in `/opt/src/<name>`, its `bin/` on PATH; if the folder holds `SKILL.md`, a skill copied into `skills/` |
  | any other `https://` link | that file, pinned by sha256 |
  | a local file (a binary, a `#!` script, or an archive) | copied into `tools/`, its executables to `/usr/local/bin` |
  | a local directory | a package in `/opt/src/<name>`, or a skill (in `skills/`) when it holds `SKILL.md` |

  `--name N` renames it, `--bin B` (repeatable) takes only those executables
  from an archive, and `--package` keeps a download's whole tree in
  `/opt/src/<name>` instead. `add` opens what it pins for both architectures
  and fails on a wrong one, so a build on the other host doesn't. A local
  binary is one architecture: add the other build under the same `--name`, and
  the tool then has both. `island tools <name>` lists what was added, and
  `island tools <name> rm <tool>` removes one.
  Skills in `/opt/skills` and packages' skill directories in `/opt/src` load
  in PI through its own `"skills"` setting, which the `pi` and `pi-iot`
  templates set in `agent/settings.json`.
- **Anything `add` doesn't cover** (a source build, a distro package): it has
  to run *inside* the container, so it needs a **Linux** build in the image. A
  macOS binary from `/opt/homebrew` will not run. Copy what it needs into the
  island directory, `COPY` or `RUN` it in the Dockerfile, then
  `island build`.
  - For the `pi` template, register stdio servers in `agent/mcp.json` in the
    island directory. PI's agent dir there is the island's own
    (`PI_CODING_AGENT_DIR`), not the host's `~/.pi/agent`.
- **A PI extension**: mount its directory read-only and list it under
  `"extensions"` in `agent/settings.json`. **Never mount the host's
  `~/.pi/agent`**: the host's own `pi` loads every extension in it, so a
  writable mount lets a session plant code that runs outside any island. The
  same goes for any directory a host program loads code or config from.
- **More of the filesystem**: add a mount. It is read-only unless it says
  `"rw": true`; give that only where the agent must write.

## Environment and secrets

- Nothing from the host environment reaches a session unless named: `env`
  sets values, `passEnv` passes host variables by name. Seatbelt adds a fixed
  base (`PATH`, `HOME`, `USER`, `TERM`, `LANG`, `SHELL`), its `TMPDIR` and its
  proxy variables. `island args` shows `passEnv` by name, never the value.
- `island check` ends with `warn` lines, which never fail it: mounted files
  that look like secrets (`.env`, `.env.*`, `id_*` keys, `*credentials*`,
  `auth.json`; directory mounts walked 4 levels deep, at most 10,000 entries,
  skipping `.git` and `node_modules`), `env`/`passEnv` names that look like
  secrets (`*TOKEN`, `KEY`, `*SECRET`, `*PASSWORD`), and every fetching route.
  `run` and `shell` warn about such files in the working directory on stderr.
- A warning is a disclosure to decide on, not noise: unmount the file, or
  accept that the session (and anything it can reach) can read it.

## The session audit

`run` and `shell` audit the write scope (the cwd when `rw`, and every
read-write mount) when the session ends, on every isolation. Findings go to
stderr. Exit status: the session's own if it failed; **3** if it exited 0 and
the audit found something; the session's (0) otherwise.

What counts, only when new or changed during the session:

- In any **git-shaped directory** (`HEAD` plus `config`, `commondir`,
  `objects` or `refs`, under any name, at any depth): hooks under `hooks/`
  and in-scope `core.hooksPath` dirs (not `*.sample`); every config key in
  `config`/`config.worktree` and their includes except a harmless list
  (`user.*`, `branch.*.remote`, `remote.*.url`, …), so `core.fsmonitor`,
  `core.sshCommand`, `alias.*`, `filter.*` and unknown keys are findings;
  `commondir`; a `.git` file anywhere.
- **Auto-run files**, case-insensitive, any depth: `.envrc`, `.env`,
  justfiles and `*.just`, makefiles and `*.mk`, `package.json` scripts, npm,
  yarn, pnpm and bun config, nix, devenv and mise files, pre-commit and
  lefthook config, exrc files, `.dir-locals.el`, `.mcp.json`, rust-toolchain,
  dev container config; every file under `.vscode/`, `.zed/`, `.idea/`,
  `.devcontainer/`, `.claude/`, `.pi/`, `.cursor/`, `.codex/`, `.gemini/`,
  `.opencode/`, `.husky/`, `.cargo/`, `.mise/`. Names don't count under
  `node_modules` or `site-packages`.
- **A read-write mounted file**: any change to it.

It parses git config itself and never runs git in the scope. A docker engine
that isn't on this machine (`DOCKER_HOST` or a context that isn't a unix
socket) makes `run` refuse: the session's files would be over there. Not
covered: things reached indirectly (an `.envrc` sourcing a script), agent
instruction files, a seatbelt process that detaches and outlives its session,
and sessions started by hand from `island args`. When a user's session exits 3,
show them the findings; don't delete or "fix" them unasked.

**The session record.** Each finished `run`/`shell` also writes its verdict,
before stderr, to `<state>/sessions/<id>.audit.json` and a copy at
`<state>/by-cwd/<sha256 hex of the start directory>.json` (the latest per
directory; `printf %s "$PWD" | sha256sum`), where `<state>` is
`~/.local/state/island/<name>/<engine>`. Written by temp file and rename,
0600, pruned with the state (30 days, 64 MiB). Fields, stable within
`format` 1: `island`, `isolation`, `engine`, `session` (ps's id), `cwd`,
`scope`, `started`, `ended`, `sessionExit`, `audit.status`
(`complete`/`early`/`skipped`, `audit.reason`), `audit.findings` (at most
1,000; `path`, `kind` file/git-config/script/unreadable/still-running,
`change`, `why`, `key`, `via`, `link`, `error`), `audit.findingCount`,
`exit`. It never holds a file's values: a git config value or a script's
command is on stderr only. `island audit <name> [<cwd>|<id>] [--json]`
prints it, by default for the current directory, and exits 0 (no findings),
3 (findings) or 1 (no record). A missing record means the session never
started, is still running, or island was killed (SIGKILL, or SIGTERM/SIGINT
during the audit) before writing it; SIGHUP is passed to the session, and
ignored once it has ended, so a closed tmux pane still leaves one. For an unattended session, read
the record rather than its pane.

`island check` has a files section: in a scratch project, from inside a
session, it plants `.git/hooks/pre-commit`, `core.fsmonitor`, a git-shaped
`.git-alt/` and an `.envrc`. With `cwd: rw` each must be `flagged`; with
`ro` or `none`, `blocked`. `unflagged` or `?` fails the check.

## Rules

- **Never mount `~/.ssh`, credential stores, or your whole home.** Without SSH
  keys the agent can commit but not push, which is the point.
- **Run `island check <name>` after any change to routes.** It proves each route
  connects end to end, island to forwarder and forwarder to upstream, *and*
  that controls fail: the internet by IP and by name, and each
  route's real address with the forwarder bypassed. Don't report an island as
  working on the strength of a route probe alone, because an unrestricted
  network passes those too.
- `island args <name>` prints the exact `docker run` without running it. Read it
  when a mount or env var isn't doing what you expect.
- Forwarders run only while a session or `check` of the island does: each
  holds a use from `up` until it ends (its engine client holds it too), and
  the last to end removes them (archiving their logs), its own process or,
  if that was killed, its detached refresher (ADR 0013, ADR 0014). On
  docker they are made with `--restart no`, so they never come back at
  boot; `up` switches an older binary's `unless-stopped` forwarder to `no`
  in place, without recreating it. Apple `container` has no restart policy.
  A session or check whose state dir can't hold its use refuses to start,
  naming the path. `island up` alone leaves forwarders until the next
  session or check ends. A session run by hand from `island args` needs
  `up` first and is unprotected until its container exists: another
  session or check ending in that gap removes its routes (run `up` again
  and restart it); once it exists, it counts. Run every session of an
  island with the same `$XDG_STATE_HOME` and `$HOME`, not under `sudo`:
  each state dir only sees its own users, a reap leaves forwarders another
  state dir made, and `up` warns when it reuses one. `island down <name>`
  removes them and the network, and refuses while a session runs or one is
  starting (on docker a session container stuck in `created` blocks it
  until `docker rm`; on Apple `container` one left `stopped` by a dead
  client, for two minutes after its creation).
- Under Apple `container` (`vm` on macOS) each session pins its forwarders'
  addresses in its firewall and `/etc/hosts`, so nothing that uses them is
  ever recreated under it: a VM that outlived its client keeps them until
  it stops (`island stop`), and one listed `stopped` while it boots counts
  as starting.
