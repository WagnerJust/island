# island

Run a coding agent, or anything else, in a box that can **write only to the
project you started it in** and **reach only the hosts you name**.

It's for local-model agents like PI, which are capable enough to run commands
and wrong often enough that you don't want them running those commands on the
whole machine.

```sh
island doctor               # what this machine can run
island new pi --from pi     # scaffold ~/.config/island/pi from a template
$EDITOR ~/.config/island/pi/island.json   # name your model server (new prints how)
island build pi             # build its image
island check pi             # prove the boundary
cd ~/src/some-project
island run pi               # PI, inside the box, in this directory
```

New here? [From nothing to a running island](#from-nothing-to-a-running-island)
is the whole path on a fresh machine.

This README is for a person starting out. The full reference (every
`island.json` key, isolation details, logs, adding tools) is
[`skill/SKILL.md`](skill/SKILL.md). It is also the skill an agent loads, so
it stays complete. `island help` lists every command.

## Status

Pre-1.0, with one maintainer. Commands and `island.json` keys have been
removed before and may be again; a key island no longer reads is a
load error, never silently ignored.

What has been run against a real island. Everything else is unit-tested
only.

| Isolation | Host | Run live | Not yet run live |
|---|---|---|---|
| `vm` | macOS, Apple silicon (Apple `container`) | `check` with every control blocked, shells, a PI session, the session audit, read-only mounts, forwarder cleanup | forwarders left behind across a reboot, or `container system stop` and `start` |
| `vm` | Linux x86_64 (docker + krun) | `check`, including the guest's RAM, leaving no forwarders; a PI task to a commit on an earlier release | a session on the current release |
| `container` | Linux x86_64 (docker) | `check` on an earlier release | a session on the current release |
| `container` | macOS (Docker Desktop) | `check`; forwarder cleanup | a session on the current release |
| `seatbelt` | macOS | `check` on an earlier release | a session on the current release |
| any | Linux arm64 | nothing yet | everything |

Read-only mounts by default, the environment allowlist and the session audit
are the newest parts of the boundary: only `vm` on macOS has run a session
with them.

`export` and `import` have run once, between two Linux x86_64 docker hosts,
with `check` passing after the import. Not yet run live anywhere: http
routes, a route's address changing under a running session, `new --for`,
borrowers and `${cwd}`, session records, `island audit` and `ps --json`, and
`island add` outside a Mac.

## How the boundary works

**Filesystem.** The current directory is mounted read-write at the same path.
Anything else is mounted only if `island.json` lists it, and **read-only
unless it says `"rw": true`**. `run` refuses to start from `/` or your home directory. The
image's user has your uid and your home path, so files written in the project
are owned by you, and absolute paths in mounted configs resolve unchanged.

**Network.** Each island gets an `--internal` docker network, which has no route
to the internet, the LAN or any VPN. For each route in `island.json`, a
forwarder container (`socat`) joins that network under the route's host name and
also joins the default bridge. It passes TCP through to the one upstream it was
created for, so inside the island `https://search.example.net/mcp` works
as-is and TLS still verifies. Nothing else connects. A forwarder runs only
while a session or `check` of its island does: the last one to end removes
it. On docker it is made with
`--restart no`, so it never comes back by itself after a reboot; Apple
`container` has no restart policy. Under docker, each
session also runs behind a sidecar that logs every blocked attempt; every
isolation has a connection log (`island logs`).

**Proof.** `island check` probes from inside the network. Each route must
connect. Each control must fail: the internet by IP and by name, and each
route's real address with the forwarder bypassed.

```
  ok    homeserver:80                            connects  (route)
  ok    search.example.net:443                   connects  (route)
  ok    1.1.1.1:443                              blocked   (internet by address)
  ok    example.com:443                          blocked   (internet by name)
  ok    203.0.113.10:80                          blocked   (homeserver directly, bypassing the forwarder)
```

**Isolation.** Three, chosen per definition (`"isolation"` in
`island.json`) or per run (`--isolation`, or `$ISLAND_ISOLATION`, which wins
over both). When nothing names one, it is the strongest the definition
supports: `vm`, unless its `"isolations"` leaves that out. A machine that
can't run it refuses and says what is missing, rather than falling back to a
weaker boundary nobody chose; `island doctor` shows what a machine can run.

| | Boundary | Linux | macOS |
|---|---|---|---|
| `container` | docker, shared kernel | docker | Docker Desktop |
| `vm` | its own kernel per session | docker + krun | Apple `container` + a firewall inside each VM |
| `seatbelt` | a native process under a Seatbelt profile, a localhost proxy as the only way out, no image | no | yes |

**Seeing it.** `island check` starts with the write scope: the working
directory's mode and every writable mount. `run` and `shell` warn on stderr
when the session's isolation is `container` or `seatbelt`, and say where that
came from; a `vm` session prints nothing. Whatever island itself says around
a session, that warning and the `route` lines included, is on stderr: a
session's stdout is its command's alone, so `island run NAME -- … > out`
captures only what the command wrote.

**After the session.** `run` and `shell` snapshot what the session can write
before it starts and compare when it ends. Anything new or changed in a place
the host runs by itself is printed, and the exit status becomes 3 if the
session exited 0 (a failed session keeps its own): git hooks and
command-running git config keys in any directory shaped like a git repository,
whatever its name; `.envrc`, justfiles, makefiles, `package.json` scripts,
`.vscode/`, `.claude/`, `.pi/` and the like. Review those before running git,
direnv, just or an editor there. `check` proves it with a files section: from
inside a session, in a scratch project, it plants a hook, a `core.fsmonitor`
and a renamed git directory, and each must be blocked or flagged. The audit
reports and doesn't undo, and it can't see what a host tool reaches only
indirectly. The verdict is also kept in
a file for scripts, which `island audit` prints: see *Watching sessions*.

**What it does not stop.** The agent can still wreck the project it's mounted
into, so commit before a session. It can read anything you mount, and write
anything you mount read-write. **That includes config a host program loads
later:** never mount the host's `~/.pi/agent`, or any directory a host program
loads code from, read-write. It can talk to the routed services: an island
that can reach a model server can make it do whatever that server's API
allows. The full threat model, isolation by isolation, is
[`SECURITY.md`](SECURITY.md).

### Environment and secrets

**Environment.** Nothing from your environment reaches a session unless
`island.json` names it: `env` sets values, `passEnv` names variables to pass
from the shell you run `island` in (an unset one is skipped). Docker and
Apple `container` get only those, on top of the image's own. A seatbelt
session runs a host binary, so it also gets a fixed base from your shell
(`PATH`, `HOME`, `USER`, `TERM`, `LANG`, `SHELL`) and its own `TMPDIR` and
proxy variables, and nothing else. `island args` prints a
`passEnv` variable by name (docker's `-e K`, seatbelt's `K="$K"`), never its
value.

**Warnings.** `island check` ends with a `warn` line for each thing a session
could read that looks like a secret, and for each fetching route. They never
fail the check.

```
  warn  /Users/alice/.config/island/pi/agent/auth.json mounted   (looks like an auth file; read-write in the session)
  warn  passEnv GITHUB_TOKEN                     passed    (name looks like a secret; the session can read it)
  warn  search.example:443                       fetches   (its upstream can fetch arbitrary URLs: a way out of the boundary)
```

- Files, by name: `.env` and `.env.*` (not `.example`, `.sample`,
  `.template`, `.dist`), ssh private keys (`id_*` with no extension; `.pub` is
  public), anything named `*credentials*`, and `auth.json`. A file mount is
  matched by both its names; a directory mount is walked up to 4 levels deep
  and 10,000 entries, without entering `.git` or `node_modules` or following
  symlinked directories. At most 20 file lines, then a count.
- `env` and `passEnv` names with a segment `KEY` or `APIKEY`, or one ending in
  `TOKEN`, `SECRET`, `PASSWORD` or `PASSWD` (`GITHUB_TOKEN`, `OPENAI_API_KEY`,
  `PGPASSWORD`; not `KEYBOARD` or `TOKENIZERS_PARALLELISM`).
- Routes marked `"fetches": true`: the upstream can fetch arbitrary URLs (a
  search or fetch service, a proxy), so anything the session sends it can go
  anywhere. Only you know which of your upstreams do; nothing is marked by
  default.
- `run` and `shell` warn the same way about files in the working directory,
  on stderr before the session starts, since that directory is only known
  then.

## From nothing to a running island

The same steps on a Linux server (any distribution, x86_64 or arm64) and on a
Mac with Apple silicon. Each ends with something you can see.

**1. Install what island drives.** It builds and runs Linux images, so it
needs an engine:

- Linux: Docker, with the daemon running and your user allowed to use it
  (`docker run --rm hello-world` works without `sudo`).
- macOS: Apple's `container` (`brew install container`, then `container
  system start`) for VMs, or Docker Desktop for containers. Either is enough.

To build island from source rather than use a release: git, Go 1.26 or
later, and [`just`](https://github.com/casey/just) if you have it.

**2. Install it.** island is one binary. Take a release, or build it.

A release has one archive per platform on
[GitHub Releases](https://github.com/WagnerJust/island/releases),
`island_<version>_<os>_<arch>.tar.gz` for `darwin_arm64`, `linux_amd64` and
`linux_arm64`, and a `checksums.txt` beside them. On a Linux x86_64 host:

```sh
v=0.1.0     # the release you want, without the leading v
curl -fsSLO "https://github.com/WagnerJust/island/releases/download/v$v/island_${v}_linux_amd64.tar.gz"
curl -fsSLO "https://github.com/WagnerJust/island/releases/download/v$v/checksums.txt"
sha256sum --ignore-missing -c checksums.txt    # macOS: shasum -a 256 --ignore-missing -c checksums.txt
tar -xzf "island_${v}_linux_amd64.tar.gz" island    # it also holds LICENSE and README.md
mkdir -p ~/.local/bin && mv island ~/.local/bin/    # or anywhere on PATH
island version
```

From source, in a clone:

```sh
git clone https://github.com/WagnerJust/island && cd island
just install        # or: go generate ./internal/httpfwd && go install ./cmd/island
island version     # if "command not found": add $(go env GOPATH)/bin to PATH
```

A plain `go install github.com/WagnerJust/island/cmd/island@latest` is not
enough. The forwarder for http routes is a separate Linux program, which
`go generate ./internal/httpfwd` cross-compiles and the binary embeds, and
`go install` never runs `go generate`. A binary built without it refuses http
routes (*HTTP routes*, below). Release binaries are built with it.

There is nothing else to install: no daemon, no config file. To put a source
build on a machine with no Go, cross-compile here and copy the one file over:

```sh
GOOS=linux GOARCH=amd64 go generate ./internal/httpfwd
GOOS=linux GOARCH=amd64 go build -o /tmp/island-linux ./cmd/island
```

**3. Ask what this machine can run.**

```sh
island doctor
```

```
machine    linux/amd64, Ubuntu 24.04 LTS
images     linux/amd64 (built here, from each island's Dockerfile)
vm         no  engine docker (the default): the docker daemon has no "krun" runtime. ...
container  ok  engine docker
seatbelt   no  engine seatbelt: macOS only
forwarders ok  none without a session or check of their island (docker)
```

An island runs as a `vm` unless told otherwise, and never falls back to a
weaker boundary by itself. So if `vm` says `no`, pick one:

- **Make `vm` work.** On Linux a VM is docker's `krun` runtime: `crun` built
  with libkrun, on a machine with `/dev/kvm`. `doctor` says which part is
  missing. crun must be 1.27.1 or later for an island's `memory` to size
  the guest, and docker API 1.43 or later (`docker run
  --annotation`). If `crun --version` shows `+LIBKRUN`, only the registration is: make
  a link named `krun` to it (`sudo ln -s "$(command -v crun)"
  /usr/local/bin/krun`; crun acts as krun when called by that name), add
  `{"runtimes": {"krun": {"path": "/usr/local/bin/krun"}}}` to
  `/etc/docker/daemon.json`, and restart docker. If your distribution's crun
  lacks it, you need libkrun and a crun built against it first; whether that
  is a package or a source build depends on the distribution. On NixOS the
  same thing is `virtualisation.docker.daemon.settings.runtimes.krun.path`.
- **Use containers on this machine.** Put `"isolation": "container"` in each
  island's `island.json` (or pass `--isolation container`). The write and
  network boundaries are the same; what you give up is the separate kernel,
  and `run` says so each time.

**4. Make an island and prove it.** Start with `base`, which needs nothing
from your network:

```sh
island install base --as mybox    # scaffold ~/.config/island/mybox, build it, check it
```

The check has to end with every line `ok`: routes connect, and the controls
(the internet, the LAN, the engine's own gateway) are `blocked`.

**5. Run it.** From the directory it may write to:

```sh
cd ~/src/some-project
island shell mybox      # look around: only this directory is writable, nothing is reachable
island run mybox        # or its command
```

From here: [Your first island](#your-first-island) for routes and mounts,
[Templates](#templates) for an agent (`pi` needs your model server's address
before it will start), and `island help` for every command.

## Install

Step 2 of *From nothing to a running island* installs the binary: a
release, or a source build, which needs Go 1.26 or later. To run, a machine
needs one of: Docker
(Docker Desktop on macOS) for `container`, docker with the `krun` runtime for
`vm` on Linux, Apple's `container` for `vm` on macOS. `seatbelt` needs nothing.
A route works only if the machine running `island` can reach its upstream.
`island doctor` reports which of these the machine it runs on has, and what
is missing for the rest; it exits non-zero when the default, `vm`, can't run.
It also lists forwarders whose island has no session or check running, on
docker and on a Mac on Apple `container`, each with its engine, its restart
policy (an `unless-stopped` one, from an older `island`, starts again at
every boot; Apple `container` has none), the state dir that made it when that
is another one, and the line that removes them: `island down NAME` (with
`--isolation` when the definition resolves to another engine), or `docker rm
-f` / `container rm -f` when no definition by that name is left. They are a
warning, not a failure: left-behind state, not something the machine can't
do.

The skill, `skill/SKILL.md`, is embedded in the binary. To give it to an
agent:

```sh
island install-skill --target claude --apply   # ~/.claude/skills, or $CLAUDE_CONFIG_DIR/skills
island install-skill --target agents --apply   # ~/.agents/skills, which PI reads
```

From a clone, `just install` installs the binary and refreshes every copy of
the skill already installed.

**One machine at a time.** island runs on the machine it is installed on.
To use it on another machine, install it there and run it there, with
whatever you use to run commands on that machine. A definition is per
machine: a route whose host resolves to loopback on that machine gets its own
`"upstream"` there.

**Source digest.** `island version` shows `source`, a sha256 over the Go
source, templates and skill embedded in the binary (tests left out). The
same tree gives the same digest on every OS and arch, from `go install`,
`go build` or `just` alike, so it tells two builds of one commit with
different uncommitted changes apart, where the version string can't.
`island version --json` prints it for a tool to compare; `just source`
computes it from a tree with `shasum` alone, to check a binary against.

## Your first island

```sh
island templates                 # base, iot, pi, pi-iot, and any of your own
island new mybox --from base     # writes ~/.config/island/mybox/
$EDITOR ~/.config/island/mybox/island.json ~/.config/island/mybox/Dockerfile
island build mybox
island check mybox               # every line must say ok
cd ~/src/some-project
island run mybox                 # its command, here
island shell mybox               # or a shell, to look around
```

`island install base --as mybox` does `new` (only if `mybox` doesn't exist
yet), `build` and `check` in one step.

An island is just its directory: `island.json`, a `Dockerfile`, and anything
the Dockerfile copies in. Edit it freely after `new`. The keys you'll touch
first:

```json
{
  "command": ["bash"],
  "routes": [{"host": "homeserver", "port": 80}],
  "mounts": [{"src": "~/datasets", "ro": true}]
}
```

`command` is what `island run` starts. Arguments after `--` are appended to
it, not used instead of it: with `"command": ["pi"]`,
`island run mybox -- --model m` runs `pi --model m`.
A route uses the same host name the client inside will use. A mount is
read-only unless it says `"rw": true`, so give that only to what the agent
must write. Unknown keys are an error. After changing routes, run
`island check` again. Every key is in `skill/SKILL.md`.

`"memory": "8g"` means the workload gets 8 GiB, whatever runs it: the
container's limit under docker, the VM's RAM on a Mac. On Linux under `vm`
(krun) it is the guest's RAM, and the container's limit on the host is that
plus headroom for libkrun's VMM, max(512 MiB, memory/16): 8.5 GiB for
`"8g"`. Without the headroom, a guest that filled its RAM with page cache
had the whole VM killed by the host's OOM killer. `check` proves
the guest got its RAM.

### Templates

Four templates are built in. For another agent, or tools you always want
in the image, write your own: [Writing your own
template](#writing-your-own-template), below.

| Template | What you get | What to edit after `new` |
|---|---|---|
| `base` | Debian with git, python, ripgrep and fd. Runs a shell. No routes. | Nothing to start; add routes and mounts as you need them. |
| `pi` | The PI coding agent (`@earendil-works/pi-coding-agent`, pinned), with its own agent dir in the island directory and nothing from the host's `~/.pi/agent`. Routes to one model endpoint: a placeholder until you name yours. | The endpoint: the route's `upstream`, and the model ids. `SETUP.md` in the new directory has the steps. |
| `iot` | The firmware toolchain and no agent: moria (identify, extract), mithril (secrets, SBOM, CVE scan, with its CVE mirror fetched at build), mitmrouter (source), `file`, `xxd`. Runs a shell. Routes to GitHub, for `mithril --fetch-db`. | Nothing. Drop the GitHub routes if you'd rather refresh the mirror by rebuilding. |
| `pi-iot` | `pi` plus `iot`'s toolchain, plus Ghidra 12.2 headless (JDK 25) and `ghid`, a small CLI that asks Ghidra one bounded question at a time, with a `ghidra` skill PI loads, and the jadx 1.5.7 CLI (Android dex, apk and jar to Java). No GitHub route: the CVE mirror is refreshed by rebuilding. | The endpoint, as for `pi`. |

**The model endpoint (`pi`, `pi-iot`).** Inside the island PI always calls
`http://model/v1`. Where that goes is one field, the route's `upstream` in
`island.json`:

```json
{"host": "model", "port": 80, "upstream": "model.example:8080"}
```

The templates ship that placeholder, a name reserved so that it never
resolves: until you replace it with your server's name or address and port,
`check`, `up` and `run` stop with `resolving model.example`. Moving to
another server later is the same edit, then `island up`. Any
OpenAI-compatible server works (llama.cpp's `llama-server`, vLLM, Ollama, LM
Studio). What the server serves is PI's own config: the model `id`s in
`agent/models.json` and `defaultModel` in `agent/settings.json`. `new` prints
the steps, including the https case, and they stay in the island's
`SETUP.md`.

Skills load through PI's own `skills` setting: `agent/settings.json` lists
`/opt/skills`, where `island build` puts a skill added with `island add`,
and `/opt/src`, where it puts packages, so a package's `skills/` loads too.
PI skips dot directories when it scans, so a package whose skills are in
`.agents/skills/` needs that path added to the list.

**Building on each kind of host.** `island build NAME` builds for the
machine's own architecture: linux/amd64 on x86_64 Linux, linux/arm64 on arm64
Linux and on a Mac with Apple silicon, under Docker Desktop and Apple's
`container` alike (both run arm64 Linux guests there). Every template builds
for both architectures from the same Dockerfile:

- The base images are pinned by multi-arch index digest; the same pin serves
  amd64 and arm64.
- The image's user is yours, rendered at `new`: macOS's 501:20 and
  `/Users/you`, or Linux's usual 1000:1000 and `/home/you` (the node image's
  own uid-1000 user is removed first). So render on the machine that will run
  the island: run `island install TEMPLATE` there.
- PI is JavaScript and WebAssembly: nothing native to build. moria and
  mithril compile from source with `-j2` and Ghidra's natives with two gradle
  workers, sized for an 8 GiB build VM. If a compile is killed for memory,
  give the builder more (Docker Desktop: Settings, Resources; Apple
  `container`: its builder VM) or lower those numbers.
- Ghidra (`pi-iot`): the release ships its native decompiler for x86_64 only.
  On arm64 the build compiles it from the sources the release includes, with
  Ghidra's own `buildNatives` task; the build fails if no decompiler exists
  afterwards. Ghidra and the JDK make `pi-iot` by far the largest image
  (Ghidra's release alone is a 570 MB zip).
- Cross-building (`island build NAME --platform linux/amd64` on arm64, or the
  reverse) runs every compile under emulation: possible, slow, and for `iot`
  and `pi-iot` rarely worth it.

To refresh mithril's CVE mirror in `iot` or `pi-iot` without the routes,
rebuild with a new value: `island build NAME --build-arg
CVE_MIRROR_DATE=$(date +%F)`.

The four Dockerfiles share blocks marked `# [shared:NAME]`: the package list,
the user, the PI install, the firmware toolchain with its pinned commits.
`pi-iot`'s is the union of `pi`'s and `iot`'s. A test fails when a shared
block differs between templates. In an island made from one, the markers are
plain comments.

A template is copied once, at `new`. Later changes to the template don't reach
islands made from it; to pick one up, copy the change in by hand, or move
the old directory aside and `new` again.

### Writing your own template

A template of yours works like a built-in one: `new` renders it the same
way, and `island templates` lists it beside them.

**What one is.** A directory laid out like an island:

- `island.json`, required. Its `"description"` is the line `island
  templates` shows, rendered with this machine's fields.
- `Dockerfile`, usually. A template for a borrower, whose `image` names
  another island's, has none.
- `SETUP.md`, optional. `new` prints it, and it stays in the island
  directory: the place for what to edit before the first run.
- Anything else the image or the mounts need: agent config, scripts, files
  the Dockerfile copies in.

**How it is rendered.** `new` copies every file once, through Go's
`text/template`, with these fields:

| Field | Is |
|---|---|
| `{{.User}}`, `{{.Home}}`, `{{.UID}}`, `{{.GID}}` | your user on this machine (with `--for`, the target's), so the image's user can be you |
| `{{.Name}}` | the new island's name |
| `{{.Dir}}` | the island's directory (with `--for`, its directory on the target) |

Any other field is an error, so a typo stops `new` rather than rendering as
nothing. A literal `{{` must be written `{{"{{"}}`; a `}}` on its own is
plain text. A file named `X.symlink` becomes a symlink `X` whose target is
the file's rendered content.

**What `new` refuses and keeps.** The template is copied into the island
directory, which is the image's build context and is read by `check` and
by sessions. So:

- `new` writes only inside the island directory. `X.symlink` links are made
  last, after every other file, so nothing is ever written through one.
- A real symlink inside the template, to a file or a directory, is refused,
  and `new` names it. It is not copied or followed: a link to `~/.ssh` would
  copy your keys in. Write `X.symlink` instead. The template directory itself
  may be a symlink, to a repo say.
- A file with more than one hard link is refused for the same reason: copy
  it in instead. Any other file that isn't a regular file is refused too.
- A file keeps its permission bits, less group and other write: `0600`
  stays `0600`, a `0777` script becomes `0755`. A directory keeps its bits,
  with owner `rwx` added.
- `.git`, a directory or a file, at any depth, is skipped, so a template can
  live in git. Nothing else is skipped.
- On a file system that ignores case, as a Mac's does by default, two names
  that differ only in case are one name, and `new` refuses the second.
- When anything fails, `new` removes what it created: the island directory
  and any parent directories it made. Nothing that was there before is
  touched.

**Where to keep them.** In `~/.config/island-templates/`, or in
`$ISLAND_TEMPLATES` when that is set. Each subdirectory holding an
`island.json` is a template, named after the directory. Names follow the
rule for island names: lowercase letters, digits, `-` and `_`. A directory
named otherwise is left out of `island templates`, and `new` says why it
won't use it. A directory there with no `island.json` is an error, even
when a built-in has its name. Templates and islands are kept apart:
`$ISLAND_TEMPLATES` can't be the island root (`~/.config/island`, or
`$ISLAND_HOME`), be inside it, or contain it.

`--from` takes a name or a path:

- A name, such as `--from agent`, is looked up in your templates first,
  then among the built-in ones. So a template of yours named `pi` is used
  instead of the built-in `pi`; `island templates` and `new` both say so.
- `.`, or anything with a `/` in it, is a path: `--from ./agent`, `--from
  ~/src/templates/agent`. That directory is the template, wherever it is.

`island install NAME` looks a name up the same way. `island install DIR`
keeps its meaning: DIR is a ready island directory, copied as it is, not a
template. For a template kept outside your templates directory, run `island
new NAME --from DIR`, then `island install NAME` builds and checks it.

**An example: an agent CLI from npm.** A coding agent published as an npm
package, which calls its vendor's API over https. Replace
`@vendor/agent-cli`, `agent` and `api.vendor.example` with your agent's
package, command and API host.

`~/.config/island-templates/agent/island.json`:

```json
{
  "description": "An agent CLI from npm. Reaches its vendor's API and nothing else.",
  "command": ["agent"],
  "passEnv": ["TERM", "COLORTERM", "AGENT_API_KEY"],
  "routes": [{"host": "api.vendor.example", "port": 443}],
  "memory": "4g",
  "cpus": "2"
}
```

`~/.config/island-templates/agent/Dockerfile`:

```dockerfile
# Island "{{.Name}}": an agent CLI from npm.
FROM node:22-trixie-slim@sha256:68c76cfad89921b927eae28ba21407475e29d0ce450afcdbe70c1532db042b64

RUN apt-get update && apt-get install -y --no-install-recommends \
      bash ca-certificates git \
    && rm -rf /var/lib/apt/lists/*

ARG AGENT_VERSION=1.2.3
RUN npm install -g @vendor/agent-cli@${AGENT_VERSION} && npm cache clean --force

# A user matching yours, so what the agent writes in the project is owned
# by you. The node image's own uid-1000 user is removed first.
RUN old="$(getent passwd {{.UID}} | cut -d: -f1)"; \
    if [ -n "$old" ]; then userdel -r "$old" 2>/dev/null || true; fi; \
    mkdir -p "$(dirname "{{.Home}}")" \
    && (getent group {{.GID}} >/dev/null || groupadd -g {{.GID}} {{.User}}) \
    && useradd -u {{.UID}} -g {{.GID}} -d "{{.Home}}" -m -s /bin/bash {{.User}}
USER {{.UID}}:{{.GID}}
ENV HOME={{.Home}}
WORKDIR {{.Home}}
```

The user lines are the built-in templates' own. Pin the base image by
digest, as they do (`docker buildx imagetools inspect node:22-trixie-slim`
prints it), and the agent by version.

The route is a plain one: the agent's TLS goes through to the API
unchanged, and still verifies. The key comes from your shell through
`passEnv`, so the session can read it, and `check` warns about it every
time. To keep the key out of the session, make the route an http route
([HTTP routes](#http-routes-a-secret-the-session-never-holds), below):
the forwarder adds the key, and Node trusts the forwarder's certificate
through `NODE_EXTRA_CA_CERTS`. Give the agent a dummy key in `env` if it
insists on one.

Anything else the agent tries to reach, such as an update check or
telemetry, fails. If it won't start without one, turn that off with the
agent's own setting, or add a route for it. What it writes under its home
in the image is gone when the session ends; to keep its settings, mount a
directory from the island directory, as `pi` does with `agent/`.

Then:

```sh
island templates                  # agent is listed, its directory last
island new myagent --from agent   # writes ~/.config/island/myagent/
island build myagent
island check myagent              # the route ok, every control blocked
cd ~/src/some-project
island run myagent
```

### Watching sessions

```sh
island ps                        # running sessions, every isolation
island ps --json                 # the same, for a script
island logs mybox 30m            # allowed and blocked connections
island stop mybox all            # end its sessions
island audit mybox               # how the last session here ended, and what its audit found
```

`ps --json` prints one JSON array, `[]` when nothing runs, of objects with
`island`, `isolation`, `engine`, `id`, `started` (RFC 3339, UTC; left out
when the backend can't tell) and `cwd`. A backend that can't list its
sessions is a note on stderr, as it is a note under the table without
`--json`; the exit status is the same either way. The names are stable, like
`version --json`'s.

**The session record.** When a `run` or `shell` session ends, island
writes what it found to a file before it prints the findings to stderr, so a
script that started the session somewhere nobody watches (a detached tmux
pane, say) can read the verdict instead of scraping a terminal:

```sh
island audit mybox                    # the last session that finished in this directory
island audit mybox ~/src/proj         # ... in that one
island audit mybox island-mybox-4242 # one session, by the id ps showed
island audit mybox --json             # the record itself
```

Its exit status is **0** when the record has no findings, **3** when it has
some, **1** when there is no record. It only reads files: it starts and
stops nothing. `--isolation` picks the engine whose state to read, as for
every other command.

Where the files are, as an interface (`<state>` is
`$XDG_STATE_HOME/island/<name>/<engine>`, by default
`~/.local/state/island/<name>/<engine>`):

- `<state>/sessions/<id>.audit.json`: one per finished session, named by the
  id `island ps` showed for it (`island-<name>-<pid>` under docker and
  Apple `container`, the pid under seatbelt). A later session given the same
  id replaces it.
- `<state>/by-cwd/<sha256>.json`: a copy of the latest one to finish in a
  directory. The name is the lowercase hex sha256 of the directory island
  was started in, as `pwd` printed it there, with no newline:
  `printf %s "$PWD" | sha256sum`. When that path has a link in it, the real
  path gets a copy too. The record's own `cwd` says which directory it is.

Both are written whole (a temp file, then a rename), mode 0600 in 0700
directories, so a reader sees the previous record or the new one, never
part of one. They are pruned with the rest of the state, at `up`, `logs`,
every session's start and every record's write: anything older than 30
days, then the oldest until the engine's state for the island fits in
64 MiB. A record is a few KB; 1,000 findings of long paths come to a few MB.

The fields are stable within `format`: none is removed or changes meaning
while `format` is 1; new ones may appear.

| field | |
|---|---|
| `format` | 1 |
| `island`, `isolation`, `engine` | the definition and how it ran |
| `session` | the id |
| `cwd` | the directory island was started in, mounted or not |
| `scope` | the write scope the audit compared, as real paths |
| `started`, `ended` | RFC 3339, UTC: just before the session started, and when the audit finished |
| `sessionExit` | the session command's own status, 128+n for a signal |
| `audit.status` | `complete`; `early` when the session was still running after its client exited (a detached session: also a finding); `skipped` when there was no write scope, with `audit.reason` |
| `audit.findings` | at most 1,000 of them; stderr lists all |
| `audit.findingCount` | all of them |
| `exit` | the status island exited with: 3 for findings after a session that exited 0 |

Each finding has `path` and `kind`: `file` (with `change`, `new` or
`changed`, `why` and, for a link, `link`), `git-config` (`key`, `why`, and
`via`, the include it came from), `script` (a `package.json` script: `key`
is its name), `unreadable` (`error`, and in `why` what couldn't be audited)
or `still-running`. A record never holds a value from a file: stderr shows a
git config value or a script's command, which can be a secret (an
`http.extraHeader`); the record names the key, and the file is there to
read.

**A missing record** means the session never started (island printed why
and exited 1), is still running, or island was killed before its audit
finished: SIGKILL, or SIGTERM or SIGINT sent to island after the session
ended and while it audited. A hangup is not one of those: SIGHUP during the
session is passed on to the session's processes, and once the session has
ended it is ignored, so a tmux pane that closes leaves a record as soon as
the session it was running has exited. (Untested live: whether each
engine's client ends its session on that hangup, rather than leaving it
running, which the record would show as `early`.) If island can't write the
record it says so on stderr and exits as it would have. Sessions started by
hand from `island args` are not audited and leave none.

## Adding binaries, packages and skills

```sh
island add pi https://github.com/casey/just/releases/tag/1.59.0   # a release: amd64 and arm64, pinned
island add pi BurntSushi/ripgrep                                  # the latest release
island add pi ./my-linux-tool                                      # a local binary, script or archive
island add pi ~/Downloads/some-sdk/                                # a local directory: a package in /opt/src
island add pi https://github.com/nmatt0/mitmrouter                 # a repo at its current commit, as a package
island add pi https://github.com/anthropics/skills/tree/main/skills/pdf   # a skill
island add pi ./my-skill/                                          # a local skill
island tools pi                                                    # what's been added
island build pi                                                    # put it all in the image
```

`add` writes `tools.json` (what to fetch, with sha256s for both
architectures), `tools/` (local files) and `skills/` in the island
directory, after opening each file to check it holds a binary for the
architecture it's pinned for. `build` adds them to the image, the same way for
docker, krun and Apple's `container`, so the same island gets them on every
host. A skill lands in `/opt/skills`, where PI finds it. The full list of
sources is in `skill/SKILL.md`.

Anything `add` doesn't cover goes in the Dockerfile, and must be a Linux
build: a macOS binary won't run inside.

## One image, several islands

Several definitions can run one built image, differing only in what their
`island.json` and their own files say: the command, `env`, mounts, routes,
and the PI config they mount. The island whose `Dockerfile` builds the image
is its **owner**. An island with no `Dockerfile` whose `"image"` names that
image is a **borrower**. `island` finds the owner by looking
under `$ISLAND_HOME` for an island with a `Dockerfile` and the same image
name. An image nothing here builds (one you built or pulled yourself) has no
owner, and is used as it is.

```sh
island new pi-iot --from pi-iot         # the owner: its Dockerfile builds island-pi-iot
island build pi-iot
mkdir -p ~/.config/island/research/seed # the borrower: an island.json and its own files, no Dockerfile
cp ~/.config/island/pi-iot/agent/models.json ~/.config/island/pi-iot/agent/settings.json ~/.config/island/research/seed/
$EDITOR ~/.config/island/research/island.json
island build research                   # builds nothing: says it runs pi-iot's image
island check research                   # image  island-pi-iot (built by island pi-iot)
island list                             # pi-iot  (image island-pi-iot, also run by research)
```

`research/island.json`, for unattended sessions, each with its own PI
settings in its own working directory (`${cwd}`, below):

```json
{
  "description": "Unattended research runs on pi-iot's image",
  "image": "island-pi-iot",
  "command": ["pi"],
  "env": {
    "PI_OFFLINE": "1",
    "MITHRIL_NO_FETCH": "1",
    "PI_CODING_AGENT_DIR": "${cwd}/.pi-agent"
  },
  "routes": [{"host": "model", "port": 80, "upstream": "model.example:8080"}],
  "mounts": [],
  "memory": "8g",
  "cpus": "4"
}
```

Each session gets its own directory, seeded from `seed/` before it starts. That
is the job of whatever starts the session, not of `island`:

```sh
run=~/runs/$(date +%Y%m%d-%H%M%S)
mkdir -p "$run/.pi-agent" && cp -R ~/.config/island/research/seed/. "$run/.pi-agent/"
cd "$run" && tmux new-session -d -s "${run##*/}" island run research
```

The interactive `pi-iot` keeps its agent dir in its own directory, as the
template made it. The two share the image and nothing else: each has its own
network, forwarders, state and sessions.

- **Rebuilding the owner changes every borrower.** Under docker (`container`,
  and `vm` on Linux) a borrower's next session runs the new image. Under `vm`
  on a Mac (Apple `container`), each island runs an image derived from the
  one it names (`island-vm/<name>`), so a borrower keeps the image it last
  derived until `island build <borrower>` derives again. There, `build` on
  a borrower skips the base build and only derives. It needs the owner's
  image in `container`'s store (`island build <owner> --isolation vm`).
  Each derive tags and prunes its own bases only, so the owner's build and
  the borrower's leave each other's bases alone.
- **`build` on a borrower** builds nothing on docker. It succeeds, naming
  the owner to build, when the image exists, and fails with `island build
  <owner>` when it doesn't. It refuses extra build arguments.
- **`check`** starts with the image and who builds it (`built by island
  pi-iot`, `built by this island`, `not built by any island here`), and fails
  there, with the build to run, when the image a session needs is missing.
- **Tools are the owner's.** `island add` and `island tools` refuse a
  borrower and point at the owner: tools and skills are built into the
  image, so everything that runs it gets them.
- **What the image prepared is the owner's.** The image's user, uid, gid and
  home are the owner's, and so are the borrower's: a borrower's
  `target.json`, if any, must match its owner's in os, architecture, uid, gid,
  user and home, and loading it says so when it doesn't (copy the owner's
  `target.json`). The `pi` templates also pre-create the owner's agent-dir
  path (`<owner dir>/agent`, with its parents under your home owned by you).
  A borrower that mounts an agent dir at its own island directory gets that
  mount point made by docker, as root, inside the image. Writing inside the
  mount works. Writing beside it, in the borrower's directory as the image
  sees it, does not. An agent dir under `${cwd}` needs none of it.
- **`export`** of a borrower carries the shared image and the borrower's
  directory, not the owner's. Two exports that share an image import side by
  side. The image is loaded twice, and the second load wins the name: import
  the newer export last.
- Two islands with a `Dockerfile` and the same image overwrite each other
  at every build; `check` and `build` say so. Give each its own image.

### A session's state in its working directory: `${cwd}`

An `env` value or a mount's `dst` may begin with `${cwd}`. It is replaced, when
the session's command line is assembled, by the absolute working directory
the session gets: the directory `run` or `shell` is started in, and the one
`args` is run in. So `"PI_CODING_AGENT_DIR": "${cwd}/.pi-agent"` puts PI's
settings and sessions in the session's own directory. There the session can
write them, they travel with its results, and the definition (which
`check` proves) says so, instead of a `passEnv` that leaves it to whoever
starts the session. The flip side: **whoever starts the session seeds that
directory**, and what the session leaves there (its settings included) is
what the next session started there reads.

- Only in `env` values and mount `dst`s. A source, a route, the command or
  anything else with `${cwd}` in it is a load error. It is `${cwd}` or
  `${cwd}/<path>`, and the path must stay inside the working directory once
  cleaned (`${cwd}/../x` is refused).
- It is not a template field. `new` renders `{{.Dir}}` and the rest once,
  long before any session, so there is no `{{.Cwd}}`.
- `"cwd": "none"` with `${cwd}` anywhere is a load error. With `"cwd": "ro"` it
  is allowed, and `check` says the path is read-only.
- A mount under `${cwd}` is mounted on top of the working directory's own
  mount, after it. Its mount point must already exist there, as a directory
  or a file like its source, with no symlink on the way. `island` refuses a
  missing one (docker would create it on the host as root) and says what to
  `mkdir`. `check` makes them in its scratch project. Seatbelt can't remap a
  path, so it takes `${cwd}` in `env` only.
- `check` has no single working directory. It lists each use with the
  placeholder shown:

  ```
    cwd   env PI_CODING_AGENT_DIR = <working directory>/.pi-agent (inside the working directory, read-write: …)
  ```

  `args` prints the expanded form for the directory it is run in.
- The session audit reads the working directory like any other part of the
  write scope. A directory named `.pi-agent` holds nothing a host tool runs
  by itself, so PI's ordinary writes there aren't findings; a file a host tool
does run (a `package.json` with scripts, say) still is. Don't call it
  `.pi`: that is PI's project directory, which a host `pi` started there
  loads, and the audit reports every file in it.

## Moving a built island to a machine without a network

Building needs the internet: base images, packages, whatever the Dockerfile
downloads. Running doesn't. So an island can be built on one machine and
carried to another as a single file:

```sh
island export pi                       # here: writes pi-docker-linux-amd64.island.tar.gz
island import pi-docker-linux-amd64.island.tar.gz    # there
island check pi                        # there: prove it, as after a build
```

The file holds the island's directory and every image it needs to check and
run: its own, the forwarder's, and on docker the sidecar's. `import` writes
the directory under `~/.config/island/` and loads the images; it builds and
pulls nothing. Building stays the normal way to get an island; this is for
the machine that can't.

**An export fits only the machine it was rendered for.** An image is built
for one architecture, and `island new` renders a uid, gid and home path into
it: yours, unless `--for` named another machine (below). The export records
which, and `import` compares all of these with the machine it runs on and
refuses on any difference, naming each one:

- architecture (`uname -m`): amd64 and arm64 images are different files;
- uid and gid (`id -u`, `id -g`): gid is the one that most often differs
  between Linux distributions;
- home path (`echo $HOME`), and so the island's directory;
- the engine: an export from docker loads into docker, one from Apple's
  `container` into Apple's `container`. A Mac's `vm` export can't be used on
  Linux or the reverse; export with `--isolation container` on a Mac to get
  docker images, or render it `--for` a Linux machine, whose `vm` is docker.

The distribution doesn't matter: the images are Linux either way.

**Building for a machine that differs: `--for`.** The machine that can't
build is usually the one nobody else matches. So describe it, and render the
island for it on a machine that can build:

```sh
island machine > bench.json            # on the target: os, arch, uid, gid, user, home, root
# copy bench.json to the builder, then on the builder:
island new pi --from pi --for bench.json
island build pi                        # for bench's architecture (--platform linux/<arch>)
island export pi                       # the manifest describes bench, not the builder
# copy the file to bench, then on bench:
island import pi-amd64-1000-1000-<hash>-docker-linux-amd64.island.tar.gz
island check pi
```

- `new --for` renders the template with the target's user, uid, gid and
  home, and with the island's directory as it will be there (its root plus
  the name). It records the target as `target.json` in the island
  directory, and every later step reads that file; nothing contacts the
  target.
- Its image is named for the target: `island-<name>-<arch>-<uid>-<gid>-<hash>`,
  the hash covering every fact rendered into it (os, arch, uid, gid, user,
  home, the island's directory there). Two islands of one name for two
  machines, or the builder's own `pi` and a `pi` for bench, keep separate
  images, and the target, reading the same `target.json`, looks for the
  same name. On a Mac, `island-vm/` and `island-vm-base/` names carry the
  same suffix, and so does the export's file name. An island with no
  `target.json` keeps `island-<name>`; an explicit `"image"` is used as
  written.
- `build` labels every image with what it was built for: `island.target`
  (a digest of those facts, from `target.json`, else this machine) and
  readable `island.target.arch`, `.uid`, `.gid`, `.user`, `.home`, `.dir`
  (`docker image inspect` shows them). `export` refuses an image whose label
  differs from what the manifest is about to say, and, for an island with a
  `target.json`, one with no label at all; without a `target.json` an
  unlabelled image (built before labels) exports as before. `check` shows
  the same comparison as a line: `FAIL` on a mismatch, `warn` when the
  image has no label. The label records what the build was asked for: a
  Dockerfile edited by hand to name another user isn't caught.
- An island rendered for another machine can be built, exported, resolved
  and given tools here. It can't be run here: `up`, `check`, `run`, `shell`
  and `args` refuse and name each difference.
- Its images are for the target's engine. A Linux target's `vm` and
  `container` both run from one docker image, so a Mac builds them with
  docker. A Mac target's `vm` (Apple `container`) builds only on a Mac of
  the same architecture.
- The export also carries the forwarder and sidecar images for the target's
  architecture. The builder pulls or builds them under names ending in
  `-<arch>`, so its own stay its own, and `import` gives them their usual
  names.
- **Prefer a builder of the target's architecture.** Then only the user and
  paths differ, and nothing is emulated. A linux/amd64 build on arm64 (or
  the reverse) runs every `RUN` step under emulation: the first build is
  slow, sometimes many times slower, and later builds reuse the layer cache.
  The builder's docker must be able to emulate the other architecture
  (Docker Desktop can; Linux needs binfmt/qemu registered).

- The receiving machine needs the same build of `island` (`island
  version`'s `source`). `import` warns when it differs, naming both: the
  sidecar image's name comes from the build, so another build looks for one
  the export doesn't carry and tries to build it, and on a Mac a `vm` image
  from another build is refused at `check` and wants a rebuild. Both need
  the network. Install the same build on both machines.
- The export contains everything in the island directory, including
  anything an agent saved there (credentials, session history). `export`
  warns about files that look like secrets; remove what shouldn't travel
  first.
- If the directory already exists there, `import` refuses.
  `--images-only` keeps the directory and loads just the images, which is
  how to carry a rebuilt image to a machine that already has the island.
- Upstreams still have to be reachable from the receiving machine, and a
  route whose host means something else there needs its own `"upstream"`.

## HTTP routes: a secret the session never holds

A plain route passes bytes through, so a session that calls an authenticated
API has to hold the key. An **http route** instead has its forwarder terminate
TLS, set one header to a secret read on the host, and make its own verified TLS
connection to the upstream:

```json
{"host": "api.anthropic.com", "port": 443, "type": "http",
 "inject": {"header": "x-api-key", "file": "~/.config/island-secrets/anthropic"}}
```

- The secret comes from `"file"` (a host path) or `"env"` (a host variable),
  never from `island.json`. `"prefix": "Bearer "` goes before it. It replaces
  any header of that name the session sends, so a client that insists on a key
  can be given a dummy in `env`.
- Each route host gets its own CA in the state dir, name-constrained to that
  host. Its key never leaves the host. Sessions trust it through
  `NODE_EXTRA_CA_CERTS` (and `$ISLAND_HTTP_CA`, the bundle's path). Clients
  other than Node need that bundle passed to them.
- `run` refuses a session that could read the secret: its file, or the state
  dir, under a mount, the working directory or the island directory. `check`
  lists http routes as such, and adds a control per route showing the secret
  is not in the session's env, its image or the forwarder's config.
- **docker** (`container`, and `vm` on Linux) and **seatbelt** (`inject.file`
  only) implement it. **`vm` on macOS (Apple `container`) refuses it**: run
  such an island with `--isolation container`, or set `"isolation":
  "container"` in its `island.json`.
- The binary must be built with `just build` or `just install`, or with `go
  generate ./internal/httpfwd` run first. Otherwise it refuses http routes.

## Removing an island

If `island list` shows `also run by` next to it, it owns an image other
islands run (*One image, several islands*). Removing its image breaks
those borrowers: their `check` and `run` then fail with the image not built,
and once its directory is gone too, with no island here that builds it.
`down` names them. A borrower has no image of its own to remove on docker.
On a Mac's VMs it has `island-vm/<name>` and its own
`island-vm-base/<name>` tags.

```sh
island stop mybox all                # end any sessions
island down mybox                    # forwarders and the network (refuses while a session runs or starts)
docker image rm island-mybox         # its image; on a Mac's VMs:
container image rm island-mybox island-vm/mybox   # and any other tag `container image ls` lists for it
rm -rf ~/.config/island/mybox ~/.local/state/island/mybox
```

An island made with `new --for` has `-<arch>-<uid>-<gid>-<hash>` after
`mybox` in each image name: `docker image ls 'island-mybox*'` lists them.

`~/.local/state/island/<name>/` holds logs and connection captures, pruned on
their own after 30 days. Downloads for `add` are cached by sha256 in the user
cache directory (`~/Library/Caches/island/downloads` on macOS,
`~/.cache/island/downloads` on Linux) and are safe to delete.

## When a route's address changes

A route's upstream is resolved on the host, at `up` and again every 30
seconds while a session runs. When a route's address has been
missing from two lookups in a row, the session's terminal says so, naming
the route and the old and new address (when stderr is a terminal or a file;
a piped stderr doesn't get it), and the same line goes to
`~/.local/state/island/<name>/<engine>/sessions/<session>.routes`. A failed
lookup, or a name with several addresses in any order, never changes
anything.

| | What happens |
|---|---|
| docker (container, krun vm) | the forwarder is recreated: connections open through it are cut, new ones reach the new address |
| vm, macOS (Apple `container`) | nothing is recreated: the session's firewall and `/etc/hosts` pin the forwarder's own address. Start a new session |
| seatbelt | the session's proxy dials the new address from then on; open tunnels are unaffected |

Sessions started from `island args` output have no refresher, and hold no
use of the forwarders. They need the forwarders up, which `island up`
does, but nothing protects them from then until the container exists: if
another session or `check` of the island ends in between, it removes the
forwarders, and the hand-run session starts without its routes (run `up`
again and restart it). Once its container exists it counts (under Apple
`container` from the moment it is listed, even before it runs), and no other
session's end removes the forwarders under it; after it ends they stay until
the next session or `check` of the island ends.

## Troubleshooting

- **`"hosts" (per-machine overrides) is no longer read`.** The definition
  was written when `island.json` could carry per-machine blocks. Move what
  the block set for this machine (mounts, routes, env, isolation, memory,
  cpus) into the definition itself and delete the block.
- **`check` says `warn  disk for …`.** Under 10 GiB free where images live
  (1 GiB if only the state dir is there). A VM build on the Mac removes the
  island's older `island-vm-base/` tags itself; `container image ls` and
  `docker system df` show what else is taking the room.
- **`check` says "forwarder up, but it cannot reach …".** The forwarder runs,
  but the upstream refused it. A port opened only on one interface (a VPN's,
  such as `tailscale0`) isn't reachable from a container on the same machine:
  the host firewall sees the docker bridge interface instead.
- **`up` refuses a loopback upstream.** On the machine a route points at,
  its own name resolves to loopback. Give the route an `upstream` (a fully
  qualified name or an address that isn't loopback).
- **docker errors on the Mac.** Docker Desktop is stopped or paused. Start
  it, or use `--isolation vm` (Apple `container`).
- **`export` says "not exporting … built for another machine", or `check`
  says `FAIL  image built for this machine`.** The image's tag was last
  built for something other than this island: another `$ISLAND_HOME`'s
  island of the same name, or another island naming the same `"image"`.
  The message names each fact that differs. Run `island build NAME`. When
  the image has no label at all (built before images were labelled),
  `check` says `warn … can't be verified`, and `export` refuses it only for an
  island with a `target.json`; the remedy is the same.
- **`image … was built with a different island-init`.** You upgraded
  `island` since the Mac VM image was built. Run
  `island build NAME --isolation vm`.
- **A mount or env var isn't what you expect.** `island args NAME` prints
  the exact `docker run` without running it, and `island resolve NAME`
  prints which isolation and engine were chosen, and what chose them.
- **The agent can't reach something.** `island logs NAME 10m` shows each
  blocked attempt. Add a route for it if it should be allowed, then
  `island check`.
- **A seatbelt session behaves oddly.** `ISLAND_DEBUG=1` logs each proxy
  decision. Host tools there see `~` as denied: git needs
  `GIT_CONFIG_GLOBAL=/dev/null`.

## Contributing

Bug reports and pull requests are welcome. [`CONTRIBUTING.md`](CONTRIBUTING.md)
has the process and [`docs/agents.md`](docs/agents.md) the conventions:
`just check` is the gate, and a change to the network boundary isn't done
until `island check` passes against a real island.

## Security

A way out of an island is a vulnerability. Report it privately, through the
repository's Security tab, not in an issue: [`SECURITY.md`](SECURITY.md) says
how, and has the threat model.

## License

MIT. See [`LICENSE`](LICENSE).
