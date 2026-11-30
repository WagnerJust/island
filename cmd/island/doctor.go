package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// machine is what doctor found on the machine it runs on. It is separate from
// the printing so the verdicts can be tested without docker.
type machine struct {
	OS, Arch string
	// Distro is /etc/os-release's PRETTY_NAME on Linux; "" elsewhere.
	Distro string
	// Docker: on PATH, and whether its daemon answered. DockerErr is why not.
	DockerBin, DockerUp bool
	DockerErr           string
	// Krun: the daemon has the runtime island uses for vm on Linux.
	Krun bool
	// KVM is "" when /dev/kvm exists, else what its absence means.
	KVM string
	// Crun is `crun --version`'s output, "" when there is no crun on PATH.
	Crun string
	// Cgroup is the daemon's CgroupVersion ("1", "2"), "" when unknown.
	Cgroup string
	// Dirty is the host's dirty page cache sysctls, read on Linux.
	Dirty dirtySysctls
	// AppleContainer: Apple's `container` CLI is on PATH (macOS).
	AppleContainer bool
	// Containers are the containers that carry an island label, in any
	// state: docker's when the daemon answered, and Apple container's when
	// its CLI is here. ContainersErr is why docker's couldn't be listed,
	// AppleErr why Apple container's couldn't.
	Containers    []labelled
	ContainersErr string
	AppleErr      string
	// Down is, per engine and island with an idle forwarder (labelled.key),
	// the `island down` line that removes its forwarders here. One missing
	// from it has no definition this machine can load under that engine.
	Down map[string]string
}

// verdict is whether one isolation can run here, and what is missing if not.
type verdict struct {
	Isolation, Engine string
	OK                bool
	Why               string
	// Note is a caveat for an isolation that can run.
	Note string
}

func (m machine) verdicts() []verdict {
	var out []verdict
	for i := len(island.Isolations) - 1; i >= 0; i-- {
		iso := island.Isolations[i]
		v := verdict{Isolation: iso, Engine: island.DefaultEngine(iso)}
		switch v.Engine {
		case "apple-container":
			v.OK = m.AppleContainer
			if !v.OK {
				v.Why = "Apple's `container` CLI is not on PATH"
			}
		case "seatbelt":
			v.OK = m.OS == "darwin"
			if !v.OK {
				v.Why = "macOS only"
			}
		case "docker":
			switch {
			case !m.DockerBin:
				v.Why = "docker is not on PATH"
			case !m.DockerUp:
				v.Why = "the docker daemon didn't answer: " + m.DockerErr
			case iso == "vm" && !m.Krun:
				v.Why = m.krunMissing()
			case iso == "vm" && m.KVM != "":
				v.Why = "the krun runtime is registered, but " + m.KVM
			default:
				v.OK = true
				if iso == "vm" {
					v.Note = m.vmNotes()
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// krunMissing says what stands between this machine and the krun runtime,
// from what is already installed.
func (m machine) krunMissing() string {
	reg := fmt.Sprintf("register it with the daemon as %q: a link named krun to crun, as runtimes.krun.path in the daemon's config (daemon.json), then restart docker", island.VMRuntime)
	why := fmt.Sprintf("the docker daemon has no %q runtime. ", island.VMRuntime)
	switch {
	case m.Crun == "":
		why += "No crun on PATH either: install crun built with libkrun, then " + reg
	case strings.Contains(m.Crun, "+LIBKRUN"):
		why += "This machine's crun is built with libkrun, so only the registration is missing: " + reg
	default:
		why += "This machine's crun is built without libkrun (`crun --version` lacks +LIBKRUN): install libkrun and a crun built against it, then " + reg
	}
	if m.KVM != "" {
		why += ". Also: " + m.KVM
	}
	return why
}

// vmNotes are the caveats for krun sessions on this machine.
func (m machine) vmNotes() string {
	var n []string
	if c := crunTooOld(m.Crun); c != "" {
		n = append(n, c)
	}
	if m.Cgroup == "1" {
		n = append(n, m.Dirty.note())
	}
	return strings.Join(n, "; ")
}

// dirtySysctls are /proc/sys/vm's dirty page cache thresholds and
// MemAvailable, in bytes and percent; OK when they could be read.
type dirtySysctls struct {
	Bytes, Ratio, BgBytes, BgRatio, Avail int64
	OK                                    bool
}

func readDirty() dirtySysctls {
	read := func(name string) (int64, bool) {
		b, err := os.ReadFile("/proc/sys/vm/" + name)
		if err != nil {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		return n, err == nil
	}
	var d dirtySysctls
	ok := [4]bool{}
	d.Bytes, ok[0] = read("dirty_bytes")
	d.Ratio, ok[1] = read("dirty_ratio")
	d.BgBytes, ok[2] = read("dirty_background_bytes")
	d.BgRatio, ok[3] = read("dirty_background_ratio")
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemAvailable:" {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				d.Avail = kb * 1024
			}
		}
	}
	d.OK = ok[0] && ok[1] && ok[2] && ok[3] && d.Avail > 0
	return d
}

// ceiling is one threshold in bytes: its _bytes sysctl when set, else its
// ratio of MemAvailable. The kernel takes the ratio of its dirtyable
// memory, which MemAvailable only approximates.
func ceiling(bytes, ratio, avail int64, name string) (int64, string) {
	if bytes > 0 {
		return bytes, fmt.Sprintf("vm.dirty_%sbytes = %d MiB", name, bytes>>20)
	}
	return ratio * avail / 100, fmt.Sprintf("vm.dirty_%sratio = %d%%, about %d MiB of MemAvailable (approximate)", name, ratio, ratio*avail/100>>20)
}

// note says how the host's dirty thresholds compare with the smallest krun
// headroom under cgroup v1, where a guest's writes stay charged to its
// container as dirty host page cache until the host flushes them.
func (d dirtySysctls) note() string {
	const what = "docker runs on cgroup v1, where a guest's writes stay charged to its container as dirty host page cache until the host flushes them (ADR 0015)"
	if !d.OK {
		return what + "; the host's dirty thresholds couldn't be read"
	}
	floor := int64(island.KrunHeadroomFloorMiB) << 20
	bg, bgWhy := ceiling(d.BgBytes, d.BgRatio, d.Avail, "background_")
	hard, hardWhy := ceiling(d.Bytes, d.Ratio, d.Avail, "")
	var over []string
	if bg > floor {
		over = append(over, "flushing starts at "+bgWhy+": lower vm.dirty_background_bytes")
	}
	if hard > floor {
		over = append(over, "writers are throttled at "+hardWhy+": lower vm.dirty_bytes")
	}
	if len(over) == 0 {
		return fmt.Sprintf("%s; both thresholds are under the %d MiB smallest headroom (%s; %s)", what, island.KrunHeadroomFloorMiB, bgWhy, hardWhy)
	}
	return fmt.Sprintf("%s; above the %d MiB smallest headroom, so a heavy guest write can get the VM OOM-killed: %s. Verified on a cgroup v1 host: vm.dirty_bytes at most 256 MiB with vm.dirty_background_bytes 64 MiB. cgroup v2 avoids this", what, island.KrunHeadroomFloorMiB, strings.Join(over, "; "))
}

// crunTooOld is a caveat when the crun on PATH can't size a guest's RAM
// from island.json's memory (ADR 0015), "" when it can or its version
// can't be read. The crun registered as krun may be another build, so
// `island check` is what proves it.
func crunTooOld(version string) string {
	first, _, _ := strings.Cut(version, "\n")
	f := strings.Fields(first)
	if len(f) < 3 || f[0] != "crun" || f[1] != "version" {
		return ""
	}
	var v [3]int
	for i, p := range strings.SplitN(f[2], ".", 4) {
		if i == 3 {
			break
		}
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		v[i] = n
	}
	if v[0] > 1 || v[0] == 1 && (v[1] > 27 || v[1] == 27 && v[2] >= 1) {
		return ""
	}
	return fmt.Sprintf("crun on PATH is %s; a vm session with a memory needs 1.27.1 or later to get that as its RAM (older crun sizes the guest to the container's limit, and 1.27 to 1 GiB); `island check` shows what the runtime does", f[2])
}

func probeMachine() machine {
	m := machine{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		m.Distro = osReleaseName(string(b))
	}
	if _, err := exec.LookPath("docker"); err == nil {
		m.DockerBin = true
		out, err := quick("docker", "info", "--format", "{{json .Runtimes}}")
		if err != nil {
			m.DockerErr = err.Error()
		} else {
			m.DockerUp = true
			m.Krun = strings.Contains(out, `"`+island.VMRuntime+`"`)
			if m.Containers, err = probeContainers(); err != nil {
				m.ContainersErr = err.Error()
			}
		}
	}
	if m.OS == "linux" {
		// Existence only: the daemon starts the VM, so whether this user
		// can open the device says nothing about whether a session can.
		if _, err := os.Stat("/dev/kvm"); err != nil {
			m.KVM = "there is no /dev/kvm (no hardware virtualisation, or it isn't passed through to this machine); a VM needs it"
		}
		if m.DockerUp {
			m.Cgroup, _ = quick("docker", "info", "--format", "{{.CgroupVersion}}")
		}
		if m.Cgroup == "1" {
			m.Dirty = readDirty()
		}
		if _, err := exec.LookPath("crun"); err == nil {
			m.Crun, _ = quick("crun", "--version")
			if m.Crun == "" {
				m.Crun = "crun"
			}
		}
	}
	if _, err := exec.LookPath("container"); err == nil && m.OS == "darwin" {
		m.AppleContainer = true
		a, err := probeApple()
		if err != nil {
			m.AppleErr = err.Error()
		}
		m.Containers = append(m.Containers, a...)
	}
	m.Containers = foreignOnly(m.Containers)
	m.Down = downCommands(idleForwarders(m.Containers))
	return m
}

// osReleaseName is PRETTY_NAME from an os-release file, else NAME, else ID.
func osReleaseName(text string) string {
	kv := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			kv[k] = strings.Trim(v, `"'`)
		}
	}
	for _, k := range []string{"PRETTY_NAME", "NAME", "ID"} {
		if kv[k] != "" {
			return kv[k]
		}
	}
	return ""
}

// quick runs a read-only command with a short deadline: a stopped daemon
// must not hang doctor.
func quick(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	c := exec.CommandContext(ctx, name, args...)
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return "", fmt.Errorf("%s", strings.Split(msg, "\n")[0])
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// runDoctor prints what this machine can run. It fails when the default
// isolation can't run here, so an install script can stop on it.
func runDoctor(w io.Writer, m machine) error {
	on := m.OS + "/" + m.Arch
	if m.Distro != "" {
		on += ", " + m.Distro
	}
	fmt.Fprintf(w, "machine    %s\n", on)
	fmt.Fprintf(w, "images     linux/%s (built here, from each island's Dockerfile)\n", m.Arch)
	def := island.Isolations[len(island.Isolations)-1]
	var defErr error
	for _, v := range m.verdicts() {
		state, note := "ok", ""
		if !v.OK {
			state, note = "no", ": "+v.Why
		} else if v.Note != "" {
			note = ": note: " + v.Note
		}
		tag := ""
		if v.Isolation == def {
			tag = " (the default)"
			if !v.OK {
				defErr = fmt.Errorf("the default isolation, %s, can't run on this machine; an island here needs --isolation or \"isolation\" in its island.json to name one that can", def)
			}
		}
		fmt.Fprintf(w, "%-10s %-3s engine %s%s%s\n", v.Isolation, state, v.Engine, tag, note)
	}
	m.printForwarders(w)
	return defErr
}
