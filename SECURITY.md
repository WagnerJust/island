# Security

island is a sandbox, so this file says exactly what it is meant to stop and
what it isn't. If a session can do something the threat model below says it
can't, that is a vulnerability: please report it privately.

## Reporting a vulnerability

Use GitHub's private vulnerability reporting: the **Report a vulnerability**
button on the repository's
[Security tab](https://github.com/WagnerJust/island/security). Don't open a
public issue, and don't post a working bypass anywhere public before a fix
is released.

A useful report has:

- `island version` (its `source` line names the exact build) and
  `island doctor`;
- the isolation and engine (`island resolve NAME`), with the engine's
  version (`docker version`, `container --version`, `crun --version`);
- the `island.json`, with anything private taken out;
- what the session did, what `island check` printed, and the commands to
  reproduce it.

island has one maintainer. Reports are read and answered as time allows;
there is no fixed response time.

## Supported versions

island is pre-1.0. Only the latest release is supported: a fix ships in a
new release, not as a patch to an older one.

## What counts as a vulnerability

- A session doing something the threat model says it can't: writing outside
  its write scope, connecting anywhere its routes don't name, reading an
  environment variable or an http route's secret it wasn't given, or getting
  out of the Seatbelt profile's denies.
- `island check` passing when the boundary doesn't hold: a control reported
  `blocked`, a planted file reported `flagged` or `blocked`, or the `vm`
  own-kernel line reported `ok`, when that isn't so.
- The session audit missing a change of a kind it lists as a finding
  (*After a session*, below).

Not a vulnerability: anything listed under *Out of scope* or *Known limits*,
and a session doing what its own routes and mounts allow. Those are ordinary
issues if they are bugs at all.

## Threat model

**The adversary is the program in the session**: an agent running commands,
a model following instructions injected into what it reads, or an untrusted
binary it executes (ADR 0002, ADR 0003). The person running `island`, the
definition they wrote, the image they built, the host and its engines are
trusted.

### What a session can't do

On every isolation:

- **Write outside its write scope.** The scope is the working directory
  (unless `cwd` is `ro` or `none`) and the mounts marked `"rw": true`. Every
  other mount is read-only, and a read-only mount inside a read-write one
  stays read-only. `run` refuses to start from `/` or your home directory.
  (README, *How the boundary works*; `skill/SKILL.md`, *Mount modes*;
  ADR 0004.)
- **Read what isn't given to it.** Under `container` and `vm` the session
  sees its image and its mounts, nothing else of the host's filesystem
  (README). Under `seatbelt` there is no image: see *Isolation levels*.
- **Connect anywhere its routes don't name.** Each island gets an
  `--internal` network with no route to the internet, the LAN or a VPN. A
  route is a forwarder on that network that dials the one upstream resolved
  on the host for it. Nothing else connects: not the internet by address or
  by name, and not a route's real address with the forwarder bypassed
  (ADR 0002; README, *How the boundary works*). Seatbelt's equivalent is a
  localhost proxy (ADR 0004).
- **Receive environment it wasn't given.** Nothing from the host
  environment reaches a session unless `env` sets it or `passEnv` names it.
  The one fixed exception is seatbelt's base: `PATH`, `HOME`, `USER`,
  `TERM`, `LANG`, `SHELL`, its own `TMPDIR` and its proxy variables
  (ADR 0007).
- **Read an http route's secret.** The forwarder reads the secret on the
  host and sets the header itself; `run` refuses a session that could read
  the secret's file or the http state dir through a mount, the working
  directory or the island directory. On docker, `check` looks for the secret
  in the session's env, its image's config and history, and the forwarder's
  configuration; under seatbelt, it checks that the session can't read the
  secret's file or the `island` process's memory. Each route host's CA key never leaves the host. The session
  can read the CA certificate, which only lets it verify the forwarder
  (ADR 0008). Not yet run on a real island: see *Known limits*.

`island check` proves the network part from inside the island's network:
each route must connect end to end, and each control must fail. Its files
section plants a git hook, a `core.fsmonitor` and a renamed git directory
from inside a session, and each must be blocked or flagged (README,
*How the boundary works*). A machine that can't run the isolation a
definition resolves to refuses, rather than falling back to a weaker one
nobody chose (README, *Isolation*; ADR 0010).

### Isolation levels

The boundary above is the same under each. What differs is what holds it,
and so what a kernel or sandbox bug would get through.

- **`container`**: docker, sharing a kernel. On Linux that is the host's
  kernel, and a container escape lands as root on the host, since the user
  is in the `docker` group. On a Mac every container shares Docker Desktop's
  one Linux VM, which has `/Users` shared into it. The network and mount
  boundary doesn't depend on the kernel, so a program that uses the system
  as intended is contained; a kernel exploit isn't (ADR 0003). `run` and
  `shell` warn on stderr for every `container` session.
- **`vm` on Linux**: docker with the `krun` runtime (crun built with
  libkrun), a KVM micro-VM per session with its own kernel. Its VMM runs
  inside the session container's namespaces and proxies the guest's sockets,
  so the same internal network and forwarders apply. Bind mounts go through
  libkrun's virtio-fs, which doesn't by itself stop the guest reaching
  beyond a shared directory; the VMM running in the container's mount
  namespace is the isolation libkrun's docs ask for. `check` fails if the
  guest's `uname -r` equals the host's, so a runtime that quietly fell back
  to runc can't pass (ADR 0003).
- **`vm` on macOS**: Apple's `container`, one VM per session. Its internal
  network has no route to the internet or other hosts, but it delivers to
  every address of the Mac except loopback. So island's init loads an
  nftables firewall inside each VM (only the forwarders' addresses and
  ports), then drops to the image's user with an empty capability bounding
  set and no-new-privs. A seccomp filter refuses `AF_VSOCK` sockets, which
  nftables can't see, and `io_uring_setup`, which could open sockets around
  that rule. `check` proves the drop, that three tamper attempts fail with
  `EPERM`, and that each Mac address is blocked (ADR 0003).
- **`seatbelt`** (macOS only): a native process under a `sandbox-exec`
  profile. No image, no VM, no mount namespace: it runs as your user on the
  Mac's own kernel, with the Mac's own programs. The profile is
  allow-default with denies (ADR 0004):
  - network: everything denied, binding included, except the session's
    localhost proxy, which connects only to routes. DNS goes only through
    the proxy (`internal/seatbelt/profile.go`);
  - writes: denied except the write scope, the session's own directory and
    a few devices;
  - reads: denied under your home directory, `/private/tmp`, `/Volumes`
    and the per-user temp and cache directories, except what the session
    was given (`internal/seatbelt/session.go`). The rest of the filesystem,
    such as `/usr` and `/Applications`, is readable;
  - Mach service lookups are denied except a short list (user lookups,
    notify, logging, dirhelper), which closes LaunchServices (`open`), the
    pasteboard and the keychain. AppleEvents, and signals and process
    inspection outside the session, are denied.

  Mounts can't be remapped (`dst` must equal `src`). Seatbelt is opt-in per
  definition, through `"isolations"` (`skill/SKILL.md`). `check` also probes
  reads of `~/.ssh` and writes outside the allowed paths, and runs each
  control outside the island too: a control that fails there as well counts
  as a failure (ADR 0004).

### After a session

The boundary ends with the session, but what the session wrote stays, in
the directory you then run git, direnv, just or an editor in: a host tool
can run something the session left there. `run` and `shell` snapshot the write scope before the session and
compare when it ends. New or changed git hooks and command-running git
config in any git-shaped directory, and files such as `.envrc`, justfiles,
makefiles, `package.json` scripts and editor and agent config directories,
are printed, and the exit status becomes 3 if the session exited 0. The
audit reports; it doesn't undo (ADR 0006; `skill/SKILL.md`, *The session
audit*, has the full list).

## Out of scope

These are what island deliberately leaves to you. A report that a session
can do one of them is not a vulnerability.

- **Whatever the routes allow.** A session can make a routed service do
  whatever that service's API allows. A route whose upstream can fetch
  arbitrary URLs is a way out of the boundary; mark it `"fetches": true` and
  `check` warns about it every time (README, *What it does not stop*;
  ADR 0007). An http route's credential can't be read, but it can be spent:
  anything the session sends that route goes out with the key (ADR 0008).
- **Whatever you mount.** A session can read anything mounted and write
  anything mounted read-write, including config a host program loads later
  (never mount a directory a host program loads code from read-write). It
  can wreck the project it runs in: commit before a session (README).
- **What you build.** Your `Dockerfile`, a template you write or edit,
  tools you add with `island add`, and `island.json` itself are trusted
  input. A template, your own or one you were given, is code you choose to
  build, the same as a Dockerfile you write. Building fetches what the Dockerfile downloads, from the internet;
  the boundary applies to sessions and `check`, not to builds (README,
  *Moving a built island*).
- **The engines and kernels.** Bugs in docker, runc, crun and libkrun,
  Docker Desktop, Apple's `container` and its VMs, macOS's Seatbelt, or a
  host or guest kernel belong to those projects. What each isolation is
  exposed to is under *Isolation levels*.
- **Resources.** `memory` and `cpus` are limits you set; island doesn't
  otherwise bound what a session uses. Under `vm` on Linux, a definition
  without `memory` gives the guest crun's default RAM and the container no
  limit (`skill/SKILL.md`, ADR 0015).
- **Sessions started by hand** from `island args` output. They get the same
  flags, but no audit and no protection of their forwarders while they start
  (README, *When a route's address changes*).

## Known limits

Weak spots the design accepts, or claims not yet proven on a real island.

- **macOS `vm`:** the firewall lives in the guest kernel, so a guest kernel
  exploit could flush it and reach the Mac's services; there is still no
  route to the internet. vsock exposure was assessed from Apple's source,
  not by probing. The guest kernel archive is checked against a SHA-256
  compiled into island, a pinned hash rather than a signature, and the
  `vminit` image is pulled by tag (ADR 0003).
- **The secret warnings are name matches.** `check` warns about mounted
  files and env names that look like secrets; a key named `prod.pem` passes
  silently (ADR 0007).
- **The audit has gaps.** It can't see what a host tool reaches only
  indirectly (an `.envrc` that sources a script), agent instruction files,
  a seatbelt process that detaches and outlives its session, or the time
  between the session ending and you reading its findings (ADR 0006;
  `skill/SKILL.md`).
- **http routes have never run on a real island.** They are unit-tested
  only: no forwarder has run in a container and no `check` has passed with
  one (ADR 0008). On macOS `vm` they are refused.
- **Not every isolation and platform has been run live** since the latest
  changes. The README's *Status* section says which have.
