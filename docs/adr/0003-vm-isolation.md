# ADR 0003: VM isolation as an option, through a VM runtime

- **Status:** accepted (2026-11-14). Linux: `check` passes under krun on
  a Linux amd64 host, and PI ran a task to a commit in a VM. macOS: Apple
  `container`, with the in-guest firewall below; `check` passes on the Mac.
  Amended by ADR 0015 (`memory` under krun) and ADR 0010 (the default
  isolation).
- **Date:** 2026-11-14

## Context

A container shares a kernel. On Linux that is the host's kernel, and a
container escape lands as root on the host (the user is in the `docker`
group). On the Mac every container shares Docker Desktop's one Linux VM, which
has `/Users` shared into it. ADR 0002's network and mount boundary doesn't
depend on the kernel, so a model following injected instructions is contained
either way. A kernel exploit isn't. That matters once an island executes
untrusted binaries, as firmware work (the `iot` template) plausibly will.

What each host can run:

- **The Linux host**: KVM (AMD-V, `/dev/kvm`). nixpkgs has `crun` built with
  libkrun, Kata Containers 3.32 and gVisor.
- **The Mac**: an M2, so no nested virtualization (that needs M3 or later),
  and Docker Desktop exposes no `/dev/kvm`. No VM runtime can run inside Docker
  Desktop. A VM has to come from the host: Apple's `container`, which gives one
  Virtualization.framework VM per container, or Lima.

Alternatives considered for Linux:

- **gVisor (`runsc`).** A user-space kernel. Strong, cheap, works with docker
  networks, but it isn't a VM.
- **Kata Containers.** Real VMs through QEMU or Cloud Hypervisor. The guest has
  its own network stack, mirrored from the container's namespace. That makes
  Docker's embedded DNS on `127.0.0.11` the guest's own loopback, and the
  island depends on that DNS for route aliases.
- **crun + libkrun (`krun`).** A KVM micro-VM whose VMM runs inside the
  container's namespaces. Guest sockets are proxied through it (TSI), so the
  internal network, forwarders and DNS aliases apply unchanged. Limits: TSI
  handles IPv4 TCP and UDP only, which is all an island routes.

## Decision

- `island.json` takes `"isolation": "container"` (the default) or `"vm"`.
  `$ISLAND_ISOLATION` overrides it for one invocation.
  **Update (2026-11-29):** the default is now the strongest isolation the
  definition supports, `vm` unless it says otherwise (ADR 0010).
- On Linux, `vm` adds `--runtime krun` to every container that stands in for a
  session, the `check` probes included, so `check` tests the boundary the
  session gets. `krun` is crun-with-libkrun registered with the docker daemon
  (the host's system configuration does this).
- `check` adds an "own kernel" probe for `vm`: the guest's `uname -r` must
  differ from the host's. Otherwise a runtime that quietly fell back to runc
  would pass every other probe.
- On macOS, `vm` errors until the Apple `container` backend exists. That
  backend will need its own Up, Check and Run, because `container` has its own
  networks and image store. It has to prove what ADR 0002 proves with docker:
  an `--internal` network with no route out, no reach into the Mac's own
  services, and a forwarder on two networks as the only way out. Apple's docs
  call these networks "host-only", note they have no DNS, and don't say they
  block the internet. If that can't be proven, the fallback is a Lima VM per
  island with docker inside, which keeps this ADR's Linux design unchanged
  inside it.

## Consequences

- What krun needed beyond `--runtime`, found by running real sessions:
  - `--ulimit nofile=65536:65536`. libkrun's virtio-fs server holds a host
    file descriptor per file the guest touches, and Docker's default of 1024
    ran out during `go build`.
  - `--dns-option use-vc`. glibc's UDP DNS queries to Docker's resolver get no
    answer through libkrun's socket proxy; TCP does. musl's do work, so the
    Alpine-based probes passed while PI couldn't resolve its model host.
    `check` now also resolves every route in the session's own image.
  - No `--init`. libkrun's `init.krun` is process 1, and tini only warns
    that it can't reap.
  - `--cpus` still caps CPU time, but the guest sees every host vCPU in
    `nproc`. `--memory` does set the guest's RAM. (Corrected below:
    see the 2026-11-24 addendum and ADR 0015.)

- **macOS, as built.** Apple `container` 1.7.1's `--internal` ("hostOnly")
  network has no route to the internet or other hosts, LAN and VPNs
  included, but it delivers to every Mac address except loopback, and to Mac
  services bound to a wildcard address (ControlCenter `:5000`/`:7000` among
  them). The owner chose a firewall inside each VM over pf on the Mac, a Lima
  VM, or no Mac VM. `island-init` loads nftables (output: loopback, replies,
  and each forwarder's address and ports; IPv6 beyond loopback dropped; input:
  replies only), writes route names into `/etc/hosts` (the network has no DNS,
  and aliases need a sudo-configured domain), then drops to the image's user
  with an empty bounding set and no-new-privs. `check` proves the drop, three
  tamper attempts failing with EPERM, and each Mac address blocked, each also
  tried from a forwarder VM with no firewall, where it connects.
  - Accepted weak spot: the rules live in the guest kernel, so a guest kernel
    exploit could flush them and reach the Mac's services. It still has no
    route to the internet.
  - vsock: nftables doesn't filter it, so the session also runs under a
    seccomp filter, classic BPF generated by island and loaded by
    `setpriv --seccomp-filter` after no-new-privs: `socket(AF_VSOCK, …)` gets
    EACCES, and `io_uring_setup` gets ENOSYS, because io_uring's socket op
    would get around the first rule. Only the session is filtered; container's
    agent needs vsock. Exposure was assessed from Apple's source (the Mac
    accepts guest vsock connections only for each process's stdio, on ports
    from 0x10000000, and for socket relays this backend doesn't use), not by
    probing, which was dropped since blocking vsock outright doesn't depend
    on it.
  - The kernel archive (Kata 4.3.1) is checked against a SHA-256 compiled into
    Apple's `container` CLI, which is a pinned hash, not a signature. The
    vminit image is pulled by tag.
- **Logging blocked attempts.** On macOS, each VM's nftables logs refused
  attempts and new allowed connections. A root logger with no capabilities,
  started by island-init, copies them from `/dev/kmsg` to a single-file share
  that the init opens and then unmounts before the drop (so it needs
  `CAP_SYS_ADMIN`). The session runs as a child of a root waiter (setuid,
  setgid, setpcap, kill only) that lets the logger drain before the VM stops;
  without it the last attempts were lost. On krun this can't work: TSI makes
  the guest's connections above its netfilter (a reject rule's counter stayed
  at 0 while the connection went through). On docker (runc and krun alike) a
  per-session sidecar owns the session's network namespace
  (`--network container:`): nftables there logs each new attempt off the
  internal network through NFLOG and rejects it, and an on-link default route
  makes such attempts reach the rules at all. krun's VMM connects from that
  namespace, so the sidecar sees what a guest firewall can't. `queue-threshold
  1` is needed: the kernel otherwise batches NFLOG for up to a second.
- **Session lifetime.** crun's krun handler can't join a shared PID namespace
  (`unshare: Invalid argument`), so a host-side watcher ties session and
  sidecar together: a dead client stops its session, and so does a dead
  sidecar. Without it, a killed client left krun sessions, and Docker
  Desktop's runc sessions too, running.
- The image is the same in both modes, so an island doesn't change when its
  isolation does. Only the kernel and init do: libkrunfw's 6.12 kernel and
  libkrun's init on Linux.
- An `island` binary older than this change ignores `$ISLAND_ISOLATION`.
  Callers that need a VM must check the `docker run` line for `--runtime`
  (`island args`) rather than trust the exit code. One calling tool's
  VM-only flag does this. **Update (2026-11-29):** every binary named
  `island` reads `$ISLAND_ISOLATION`, since the older ones were named
  `sandbox` (ADR 0016), and callers check `island resolve` (ADR 0004, kept
  by ADR 0010) rather than `args`.
- Bind mounts go through virtio-fs. libkrun's virtio-fs doesn't stop the guest
  reaching beyond a shared directory by itself. Here the VMM runs inside the
  container's mount namespace, which is the isolation libkrun's docs ask for.

## Addendum (2026-11-24): `--memory` and vCPUs under krun

- `--memory` set the guest's RAM to the container's limit exactly, leaving
  libkrun's VMM no room inside it, so a guest that filled its RAM had the
  whole VM killed by the host's cgroup OOM killer. Under krun, `memory` is
  now the guest's RAM (the `krun.ram_mib` annotation) and the limit is that
  plus headroom: ADR 0015.
- "The guest sees every host vCPU" holds only up to 16. crun's default is
  `min(CPUs in the affinity mask, 16)`, so `--cpuset-cpus` changes it and
  `--cpus` doesn't, and `krun.cpus` would set it. Not acted on yet.
