# ADR 0015: Under krun, `memory` is the guest's RAM, and the limit sits above it

- **Status:** accepted. The flags, and the host's dirty limits, verified
  by hand on a Linux krun host; there on 2026-11-24, `island check`'s "guest
  RAM is memory" line passed and `doctor`'s dirty note warned on the default
  ratios and was quiet under the cap. Not yet run live: a session, and
  `island args` from a project directory.
- **Date:** 2026-11-24

## Context

On Linux, `isolation: "vm"` runs a session with `docker run --runtime krun
--memory <memory>`. crun's krun handler sets the guest's RAM to the OCI
memory limit in MiB, with nothing subtracted (crun
`src/libcrun/handlers/krun.c:340-356`). The guest's RAM is one anonymous
mapping in libkrun's VMM (vm-memory's `MAP_ANONYMOUS|MAP_NORESERVE`), and
the VMM is the only process in the container's memory cgroup. Everything
else it charges there has no room: its heap, thread stacks, slab for the
virtio-fs server's host inodes, and page tables, host and KVM's, which grow
with guest RAM because libkrun 1.19.x maps it in 4 KiB pages.

The guest fills its RAM sooner or later. Page cache from file I/O does it
with no memory pressure in the guest, and libkrun's free-page-reporting
balloon, always on, returns only pages the guest has free, never its page
cache. Once it is full, the VMM's overhead takes the cgroup over its limit,
and the host's cgroup OOM killer kills the whole VM, so the session exits 137
when the guest's own OOM killer should have killed one process. Seen on a
Linux host with `pi-iot`'s `"memory": "8g"`: 8014.5 MiB anon at the OOM, so
about 177 MiB of other charge within the 8 GiB limit.

Reproduced on a Linux x86_64 test host (Linux 6.12.11, cgroup v1 hybrid,
16 GiB, no swap, docker 29.8.0, crun 1.30.1, libkrun 1.19.7): with
`--memory 1g`, `tail /dev/zero` in the guest got the VMM killed by the
host's memcg at 1041976 kB anon of 1048576 kB.

Two ways to separate the guest's RAM from the limit:

- **`memory` is the host's cap, and the guest gets `memory` less headroom.**
  It reads `memory` as "what the host loses", which is the host owner's
  view. Rejected: the same `island.json` would give a guest 8 GiB on a Mac
  (Apple `container` sizes the VM from `memory`, with no host cap) and 7.5
  GiB on Linux, and the templates' build settings are sized as "an 8 GiB
  build VM".
- **`memory` is the guest's RAM, and the limit is `memory` plus headroom.**
  Chosen.

## Decision

- `memory` means what the workload gets, on every backend: the container's
  limit under docker (runc), the VM's RAM under Apple `container`, and the
  guest's RAM under krun.
- Under krun, a session with a `memory` gets `--annotation
  krun.ram_mib=<memory in MiB>` and `--memory <that + headroom>m`.
  Headroom is `max(512 MiB, RAM/16)` (`krunHeadroomMiB`): three times the
  overhead observed at 8 GiB, and proportional above it. No upstream figure
  exists; it is a judgement.
- `memory` is parsed as docker parses `--memory` (bytes, or a number,
  fraction allowed, with b, k, m, g, t or p, binary, any case). Under vm a
  value that doesn't parse, or is 128 MiB or less (crun ignores such a
  `krun.ram_mib` and sizes the guest to the limit), is an error naming the
  key, never passed on for crun to read some other way. Elsewhere `memory`
  still goes to the engine as written.
- No `memory` under vm is as before: no limit, and crun's default RAM
  (1 GiB from crun 1.27, 2 GiB before).
- One function, `memoryArgs`, builds the flags for both the session and
  `check`'s probe. `check` adds a "guest RAM is memory" line for vm with a
  `memory`: docker must record the limit and the annotation, and the
  guest's `MemTotal` must be within its RAM less RAM/16 + 64 MiB, and no
  more than its RAM. Measured on that host (crun 1.30.1, libkrun 1.19.7): a
  1 GiB guest's MemTotal is 1043264 kB (5.2 MiB short), an 8 GiB guest's
  8154348 kB (229 MiB short). The loss grows by about RAM/32 between them,
  so the window is twice that. A guest sized to the limit lands
  above that, crun 1.27's 1 GiB default below it, and each says so with the
  crun version that's needed.
- `doctor` notes a crun on PATH older than 1.27.1 under vm, and a docker
  on cgroup v1 (below). The crun
  registered as `krun` may be another build, so `check` is the proof.

The annotation needs **crun 1.27.1** or later: 1.26 and older ignore it and
use the limit, and 1.27 defaults to 1 GiB and 1 vCPU unless both
`krun.ram_mib` and `krun.cpus` are set (crun commits 23f7d9f0 and
7c2500df). Docker passes `HostConfig.Annotations` to the runtime unchanged
from **API 1.43** (moby `daemon/oci_linux.go`, `coci.WithAnnotations`). A
per-image `/.krun_vm.json` works from crun 1.22, but fixes RAM at build
time, so it wasn't used.

## Consequences

- A krun session costs the host up to `memory` + headroom, 8.5 GiB for
  `"8g"`, not `memory`. A host's budget for its islands has to count that.
- A guest that fills its RAM meets its own OOM killer, which kills one
  process. The session survives, and the guest still never returns its page
  cache, so a long session's host footprint approaches its limit.
- **Verified on the test host** with these flags by hand (`--memory 1536m
  --annotation krun.ram_mib=1024`): docker 29.8 passed the annotation to
  crun 1.30.1 (MemTotal 1043264 kB, limit 1610612736). `tail /dev/zero`:
  the guest's OOM killer killed `tail` and the session survived. A clean
  2 GiB read survived, the host's clean page cache being reclaimed;
  without the fix the same read got the VM killed, the guest's page cache
  having filled its RAM. Headroom fixes a full guest RAM, from anon memory
  or read cache.
- **Not fixed: heavy guest writes on a cgroup v1 host.** The guest's
  writes through virtio-fs become dirty host page cache charged to the
  container. cgroup v1 can't reclaim dirty pages and has no per-memcg dirty
  throttling, so they stay until the host's flusher writes them back, and it
  starts only at the global `dirty_background` threshold. On the test host (16
  GiB) that is about 1.5 GiB, far above the headroom: a 1.5 GiB guest write
  was killed even with the fix (memcg dirty 751828992, writeback 0, the
  guest having touched about 540 MiB; the OOM came from the VMM's own
  thread, not a vCPU), and the same 1.5 GiB in 64 MiB `fsync`'d chunks
  survived.
- **Fixed on the host: dirty limits below the headroom.** With
  `vm.dirty_bytes` = 256 MiB and `vm.dirty_background_bytes` = 64 MiB on
  the test host, and nothing else changed, the same 1.5 GiB write survived
  (peak memcg dirty + writeback 177537024). An 8 GiB guest (`--memory
  8704m`) under those limits wrote 10 GiB and read it back, and survived.
  Its cgroup reached the limit (failcnt 1.48M), clean host cache was
  reclaimed, and dirty + writeback peaked at 268537856. At the end: guest
  MemTotal 8154348 kB, MemFree 115404 kB, cgroup usage 8515452928. So
  cgroup v1 hosts need those sysctls, a host setting and not island's.
  cgroup v2 throttles writers per memcg and avoids it. Under vm on cgroup
  v1, `doctor` compares the host's dirty thresholds with the smallest
  headroom and names the tested values.
- **The VMM's overhead at 8 GiB** is at least about 177 MiB (the first
  incident) and at most about 271 MiB (cgroup usage less the guest's used
  memory, at the end of the 10 GiB run). A tail of `/dev/zero` in an 8 GiB
  guest measured nothing: busybox `tail` failed its own allocation at about
  2.3 GiB (`tail: out of memory`, exit 1), so it is not used.
- **The margin is thin on paper.** At 8 GiB, overhead of up to 271 MiB
  plus a dirty cap of 256 MiB is about 527 MiB, against 512 MiB of
  headroom. The tested worst case survived anyway, because clean host cache
  is reclaimable and filled the rest. The formula is unchanged; if a host's
  OOM report names the VMM with dirty pages near the cap, this is where to
  look.
- `island args` prints the limit and the annotation, so a session started
  by hand gets them too.
- The headroom is a guess at the VMM's overhead. If a host's OOM report
  still names the VMM, raise `krunHeadroomMiB`: the report's memcg stats say
  which part grew.
- vCPUs are untouched: the guest sees `min(host CPUs, 16)` (`krun.cpus`
  exists and isn't set), and `--cpus` caps only CPU time. Still open.
