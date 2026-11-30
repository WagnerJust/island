package island

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Memory under krun (ADR 0015). island.json's `memory` is what the workload
// gets on every backend: the container's limit under docker, the VM's RAM
// under Apple `container`, and the guest's RAM under krun. crun's krun
// handler would otherwise size the guest to the container's memory limit,
// leaving the VMM no room inside that limit, so a guest that fills its RAM
// with page cache gets the whole VM killed by the host's cgroup OOM killer.

const mib = 1 << 20

// krunMinRAMMiB is the largest krun.ram_mib crun ignores: at or below it,
// crun falls back to sizing the guest to the container's limit.
const krunMinRAMMiB = 128

// krunHeadroomMiB is how far the container's limit sits above the guest's
// RAM under krun. The guest's RAM is one anonymous mapping in libkrun's VMM,
// the only process in the container's memory cgroup, so everything else the
// VMM charges has to fit in the difference: its heap, thread stacks, slab
// for the virtio-fs server's host inodes, and page tables (the host's and
// KVM's), which grow with guest RAM because libkrun 1.19.x maps it in 4 KiB
// pages. About 177 MiB of that was observed when an 8 GiB guest was killed.
// No upstream figure exists; this is a judgement with room to spare,
// proportional above 8 GiB.
func krunHeadroomMiB(ramMiB int64) int64 {
	return max(KrunHeadroomFloorMiB, ramMiB/16)
}

// KrunHeadroomFloorMiB is the smallest headroom, a session's up to 8 GiB.
// doctor compares the host's dirty page cache thresholds with it: on cgroup
// v1 dirty host page cache from guest writes stays charged until the host
// flushes it (ADR 0015).
const KrunHeadroomFloorMiB = 512

// parseMemory reads a memory size as `docker run --memory` does (go-units'
// RAMInBytes): a number, optionally with a fraction, then an optional space
// and unit (b, k, m, g, t or p, binary multiples, any case, optionally
// followed by i and/or b: 8g, 8gb, 8GiB, 1.5g, 1073741824).
func parseMemory(spec string) (int64, error) {
	s := strings.ToLower(spec)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	num, unit := s[:i], strings.TrimPrefix(s[i:], " ")
	whole, frac, dotted := strings.Cut(num, ".")
	if whole == "" || !allDigits(whole) || dotted && (frac == "" || !allDigits(frac)) {
		return 0, fmt.Errorf("%q is not a size", spec)
	}
	unit = strings.TrimSuffix(strings.TrimSuffix(unit, "b"), "i")
	mult := map[string]float64{"": 1, "k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40, "p": 1 << 50}
	m, ok := mult[unit]
	if !ok {
		return 0, fmt.Errorf("%q has an unknown unit", spec)
	}
	v, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a size", spec)
	}
	if v*m >= math.MaxInt64 {
		return 0, fmt.Errorf("%q is too large", spec)
	}
	return int64(v * m), nil
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// krunMemory is the guest's RAM and the container's limit, in MiB, for
// island.json's memory under krun. A size that isn't a whole number of MiB
// rounds down, as crun rounds the limit.
func krunMemory(spec string) (ramMiB, limitMiB int64, err error) {
	b, err := parseMemory(spec)
	if err != nil {
		return 0, 0, fmt.Errorf("island.json's \"memory\": %v: under isolation \"vm\" it sets the guest's RAM, so it must be a size docker understands: bytes, or a number with a b, k, m, g or t suffix (\"8g\", \"1536m\", \"1.5g\")", err)
	}
	ramMiB = b / mib
	if ramMiB <= krunMinRAMMiB {
		return 0, 0, fmt.Errorf("island.json's \"memory\": %q is %d MiB; under isolation \"vm\" it must be over %d MiB, because crun ignores a smaller guest RAM and sizes the guest to the container's limit instead", spec, ramMiB, krunMinRAMMiB)
	}
	return ramMiB, ramMiB + krunHeadroomMiB(ramMiB), nil
}

// memoryArgs are the docker run flags for the session's memory. A session
// and check's memory probe both take them from here, so check measures the
// guest a session gets. Under krun the guest's RAM is set by the
// krun.ram_mib annotation, which docker passes to the runtime verbatim (API
// 1.43 and later) and crun honours from 1.27.1, and the limit is that RAM
// plus krunHeadroomMiB. Without a memory there is no limit, and crun gives
// the guest its default RAM, as before.
func (s *Island) memoryArgs() ([]string, error) {
	if s.Memory == "" {
		return nil, nil
	}
	if s.Isolation != "vm" {
		return []string{"--memory", s.Memory}, nil
	}
	ram, limit, err := krunMemory(s.Memory)
	if err != nil {
		return nil, err
	}
	return []string{"--memory", fmt.Sprintf("%dm", limit), "--annotation", fmt.Sprintf("krun.ram_mib=%d", ram)}, nil
}

// checkMemory proves a vm session's guest gets island.json's memory as its
// RAM, and the container a limit above it. The probe is created, not run,
// so docker's record of its limit and annotations can be read before it
// starts; --rm removes it once it has printed the guest's /proc/meminfo.
// One left "created" by a killed check counts as in use for
// abandonedAfter, as a session's does.
func (s *Island) checkMemory(rt []string) (bool, string) {
	mem, err := s.memoryArgs()
	if err != nil {
		return false, err.Error()
	}
	ram, limit, _ := krunMemory(s.Memory)
	name := checkName(s) + "-mem"
	// Labelled as check's other containers are, so a probe left behind by
	// a killed check is one the forwarder reap and doctor can see.
	args := append([]string{"create", "--rm", "--name", name,
		"--label", "island=" + s.Name, "--label", "island.role=check"}, rt...)
	args = append(args, mem...)
	args = append(args, "--entrypoint", "cat", forwarderRef(), "/proc/meminfo")
	if _, err := docker(args...); err != nil {
		if strings.Contains(err.Error(), "annotation") {
			return false, "docker can't pass krun.ram_mib to the runtime (`--annotation` needs docker API 1.43 or later): " + err.Error()
		}
		return false, err.Error()
	}
	defer docker("rm", "-f", name)
	rec, err := docker("inspect", "--format", "{{.HostConfig.Memory}} {{json .HostConfig.Annotations}}", name)
	if err != nil {
		return false, err.Error()
	}
	recLimit, recAnn, _ := strings.Cut(rec, " ")
	gotLimit, _ := strconv.ParseInt(recLimit, 10, 64)
	var ann map[string]string
	json.Unmarshal([]byte(recAnn), &ann)
	out, err := docker("start", "-a", name)
	if err != nil {
		return false, err.Error()
	}
	return judgeMemory(ram, limit, gotLimit, ann["krun.ram_mib"], memTotalKiB(out))
}

// memTotalKiB is MemTotal from a /proc/meminfo, or -1.
func memTotalKiB(meminfo string) int64 {
	for _, l := range strings.Split(meminfo, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				return n
			}
		}
	}
	return -1
}

// judgeMemory says whether a probe's guest and container are what
// memoryArgs asked for: docker recorded the limit and the annotation, and
// the guest's MemTotal is its RAM's.
//
// MemTotal is RAM less what the guest kernel keeps for itself at boot.
// Measured under krun (crun 1.30.1, libkrun 1.19.7, libkrunfw 6.12): a
// 1 GiB guest has 1043264 kB (5.2 MiB short), an 8 GiB one 8154348 kB
// (229 MiB short). The loss isn't proportional; between those two it grows
// by about RAM/32. The window below RAM is RAM/16 + 64 MiB, twice that
// slope (an 8 GiB guest may be 576 MiB short). MemTotal can't exceed RAM,
// so there is no slack above. A guest sized to the limit instead (a crun
// that ignored the annotation) has at least 512 MiB more and lands above;
// crun 1.27's 1 GiB default lands below for any memory over about 1.13 GiB.
func judgeMemory(ramMiB, limitMiB, gotLimit int64, gotAnn string, memKiB int64) (bool, string) {
	if gotLimit != limitMiB*mib {
		return false, fmt.Sprintf("docker recorded a container limit of %d MiB, not the %d MiB asked for", gotLimit/mib, limitMiB)
	}
	if gotAnn != strconv.FormatInt(ramMiB, 10) {
		return false, fmt.Sprintf("docker recorded krun.ram_mib=%q, not %d: it doesn't pass annotations to the runtime (needs docker API 1.43 or later)", gotAnn, ramMiB)
	}
	if memKiB < 0 {
		return false, "the guest's /proc/meminfo has no MemTotal"
	}
	guest := memKiB / 1024
	lo, hi := ramMiB-ramMiB/16-64, ramMiB
	const crun = "sizing the guest from krun.ram_mib needs crun 1.27.1 or later"
	switch {
	case guest > hi:
		return false, fmt.Sprintf("guest MemTotal %d MiB is over the %d MiB of RAM asked for: the runtime ignored krun.ram_mib and sized the guest to the container's %d MiB limit, so a full guest can still be killed by the host; %s", guest, ramMiB, limitMiB, crun)
	case guest < lo && guest <= 1024:
		return false, fmt.Sprintf("guest MemTotal %d MiB, not about %d: the runtime gave the guest crun's 1 GiB default (crun 1.27 does); %s", guest, ramMiB, crun)
	case guest < lo:
		return false, fmt.Sprintf("guest MemTotal %d MiB is well under the %d MiB of RAM asked for; %s", guest, ramMiB, crun)
	}
	return true, fmt.Sprintf("guest MemTotal %d MiB of %d MiB RAM; container limit %d MiB, %d MiB for the VMM", guest, ramMiB, limitMiB, limitMiB-ramMiB)
}
