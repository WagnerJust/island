package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestDoctorVerdicts(t *testing.T) {
	find := func(m machine, iso string) verdict {
		for _, v := range m.verdicts() {
			if v.Isolation == iso {
				return v
			}
		}
		t.Fatalf("no verdict for %s", iso)
		return verdict{}
	}
	// Only the docker engine's verdicts are the same on every OS the tests
	// run on: vm's engine is docker on Linux alone.
	up := machine{OS: "linux", Arch: "amd64", DockerBin: true, DockerUp: true}
	if v := find(up, "container"); !v.OK {
		t.Errorf("docker up: container should run: %+v", v)
	}
	if v := find(machine{OS: "linux"}, "container"); v.OK || !strings.Contains(v.Why, "not on PATH") {
		t.Errorf("no docker: %+v", v)
	}
	if v := find(machine{DockerBin: true, DockerErr: "permission denied"}, "container"); v.OK || !strings.Contains(v.Why, "permission denied") {
		t.Errorf("daemon down: %+v", v)
	}

	for _, c := range []struct{ crun, want string }{
		{"", "No crun on PATH"},
		{"crun version 1.2\n+SYSTEMD +SELINUX +LIBKRUN +YAJL", "only the registration is missing"},
		{"crun version 1.2\n+SYSTEMD +SELINUX +YAJL", "built without libkrun"},
	} {
		m := up
		m.Crun = c.crun
		if got := m.krunMissing(); !strings.Contains(got, c.want) {
			t.Errorf("crun %q: %s", c.crun, got)
		}
	}
	m := up
	m.KVM = "/dev/kvm can't be opened"
	if got := m.krunMissing(); !strings.Contains(got, "/dev/kvm") {
		t.Errorf("kvm missing should be said with the runtime: %s", got)
	}

	var b bytes.Buffer
	runDoctor(&b, machine{OS: "linux", Arch: "arm64", Distro: "Void Linux", DockerBin: true, DockerUp: true})
	for _, want := range []string{"machine    linux/arm64, Void Linux", "images     linux/arm64", "container  ok"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("doctor output lacks %q:\n%s", want, b.String())
		}
	}
}

func TestCrunTooOld(t *testing.T) {
	for v, old := range map[string]bool{
		"crun version 1.26\ncommit: abc\n+LIBKRUN": true,
		"crun version 1.27\n+LIBKRUN":              true,
		"crun version 1.21.0":                      true,
		"crun version 1.27.1\n+LIBKRUN":            false,
		"crun version 1.31\n+LIBKRUN":              false,
		"crun version 1.31.40-5e2f\n+LIBKRUN":      false,
		"crun version 2.0":                         false,
		"crun":                                     false,
		"":                                         false,
	} {
		if got := crunTooOld(v); (got != "") != old {
			t.Errorf("%q: %q", v, got)
		}
	}
}

func TestVMNotes(t *testing.T) {
	const gib = 1 << 30
	// A stock Linux host's defaults: 10% and 20% of about 15 GiB available.
	stock := dirtySysctls{Ratio: 20, BgRatio: 10, Avail: 15 * gib, OK: true}
	m := machine{Crun: "crun version 1.30.1\n+LIBKRUN", Cgroup: "1", Dirty: stock}
	got := m.vmNotes()
	for _, want := range []string{"cgroup v1", "vm.dirty_background_ratio = 10%", "approximate", "lower vm.dirty_background_bytes", "lower vm.dirty_bytes", "at most 256 MiB", "cgroup v2 avoids"} {
		if !strings.Contains(got, want) {
			t.Errorf("v1, stock thresholds: lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "1.27.1") {
		t.Errorf("a new crun is not old: %s", got)
	}
	// _bytes wins over _ratio, and only the threshold over the floor is named.
	m.Dirty = dirtySysctls{Bytes: 1 * gib, Ratio: 20, BgBytes: 256 << 20, BgRatio: 10, Avail: 15 * gib, OK: true}
	if got := m.vmNotes(); !strings.Contains(got, "vm.dirty_bytes = 1024 MiB") || strings.Contains(got, "lower vm.dirty_background_bytes") {
		t.Errorf("v1, background lowered: %s", got)
	}
	m.Dirty = dirtySysctls{Bytes: 384 << 20, BgBytes: 128 << 20, Avail: 15 * gib, OK: true}
	if got := m.vmNotes(); !strings.Contains(got, "both thresholds are under") {
		t.Errorf("v1, both lowered: %s", got)
	}
	m.Dirty = dirtySysctls{}
	if got := m.vmNotes(); !strings.Contains(got, "couldn't be read") {
		t.Errorf("v1, unreadable: %s", got)
	}
	m = machine{Crun: "crun version 1.26", Cgroup: "1", Dirty: stock}
	if got := m.vmNotes(); !strings.Contains(got, "cgroup v1") || !strings.Contains(got, "1.27.1") {
		t.Errorf("v1, old crun: %q", got)
	}
	if got := (machine{Crun: "crun version 1.30.1", Cgroup: "2", Dirty: stock}).vmNotes(); got != "" {
		t.Errorf("v2, new crun: %q", got)
	}
}

func TestOSReleaseName(t *testing.T) {
	if got := osReleaseName("NAME=\"Void\"\nID=void\nPRETTY_NAME=\"Void Linux\"\n"); got != "Void Linux" {
		t.Error(got)
	}
	if got := osReleaseName("ID=nixos\n"); got != "nixos" {
		t.Error(got)
	}
}

func TestIdleForwarders(t *testing.T) {
	cs := []labelled{
		{Name: "island-a-fwd-h-80", Island: "a", Role: "forwarder", State: "running"},
		{Name: "island-a-1", Island: "a", Role: "session", State: "running"},
		{Name: "island-b-fwd-h-80", Island: "b", Role: "forwarder", State: "running"},
		{Name: "island-b-check-9", Island: "b", Role: "sidecar", State: "running"},
		{Name: "island-c-fwd-h-80", Island: "c", Role: "forwarder", State: "running"},
		{Name: "island-c-fscheck-9", Island: "c", Role: "check", State: "running"},
		// A session that isn't running doesn't use anything.
		{Name: "island-d-fwd-h-443", Island: "d", Role: "forwarder", State: "running"},
		{Name: "island-d-fwd-h-80", Island: "d", Role: "forwarder", State: "exited"},
		{Name: "island-d-1", Island: "d", Role: "session", State: "exited"},
		// Another island's session doesn't keep this one's forwarders in use.
		{Name: "island-e-fwd-h-80", Island: "e", Role: "forwarder", State: "running"},
		{Name: "island-f-1", Island: "f", Role: "session", State: "running"},
	}
	var got []string
	for _, c := range idleForwarders(cs) {
		got = append(got, c.Name)
	}
	want := "island-d-fwd-h-443 island-d-fwd-h-80 island-e-fwd-h-80"
	if strings.Join(got, " ") != want {
		t.Errorf("idle = %v, want %s", got, want)
	}
	if n := runningIdleNotes(idleForwarders(cs)); len(n) != 1 || !strings.Contains(n[0], "docker: 2 forwarders running with no session (d, e)") {
		t.Errorf("ps note: %q", n)
	}
	if n := runningIdleNotes(idleForwarders(cs[:2])); len(n) != 0 {
		t.Errorf("ps note with every forwarder in use: %q", n)
	}
}

// Apple container's forwarders are in use by its own rule (Uses, from the
// backend), and only by containers of the same engine: a docker session of
// an island doesn't keep its Apple forwarders, nor the reverse.
func TestIdleAppleForwarders(t *testing.T) {
	cs := []labelled{
		{Engine: engineApple, Name: "island-a-fwd-h", Island: "a", Role: "forwarder", State: "running"},
		{Engine: engineApple, Name: "island-a-1", Island: "a", Role: "session", State: "stopped", Uses: true}, // starting
		{Engine: engineApple, Name: "island-b-fwd-h", Island: "b", Role: "forwarder", State: "running"},
		{Engine: engineApple, Name: "island-b-1", Island: "b", Role: "session", State: "stopped"}, // never started
		{Engine: engineApple, Name: "island-c-fwd-h", Island: "c", Role: "forwarder", State: "stopped"},
		{Name: "island-c-1", Island: "c", Role: "session", State: "running"}, // docker's
		{Name: "island-c-fwd-h-80", Island: "c", Role: "forwarder", State: "running"},
	}
	var got []string
	for _, c := range idleForwarders(cs) {
		got = append(got, c.engine()+":"+c.Name)
	}
	want := "apple-container:island-b-fwd-h apple-container:island-c-fwd-h"
	if strings.Join(got, " ") != want {
		t.Errorf("idle = %v, want %s", got, want)
	}
	n := runningIdleNotes(idleForwarders(cs))
	if len(n) != 1 || n[0] != "apple-container: 1 forwarder running with no session (b); island doctor says what removes it" {
		t.Errorf("ps notes: %q", n)
	}
}

func TestRestartNote(t *testing.T) {
	for _, c := range []struct{ policy, state, want string }{
		{"unless-stopped", "running", "starts again at every boot"},
		{"always", "exited", "starts again at every boot"},
		{"unless-stopped", "exited", "stays stopped"},
		{"no", "running", "doesn't come back after a reboot"},
		{"no", "exited", "stays stopped"},
		{"on-failure", "running", ""},
		{"", "running", ""},
	} {
		if got := restartNote(labelled{Restart: c.policy, State: c.state}); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.policy, c.state, got, c.want)
		}
	}
}

func TestDoctorForwarders(t *testing.T) {
	out := func(m machine) string {
		var b bytes.Buffer
		runDoctor(&b, m)
		return b.String()
	}
	m := machine{OS: "darwin", Arch: "arm64", DockerBin: true, DockerUp: true}
	m.Containers = []labelled{
		{Name: "island-a-fwd-h-80", Island: "a", Role: "forwarder", State: "running", Restart: "unless-stopped"},
		{Name: "island-a-1", Island: "a", Role: "session", State: "running"},
	}
	if got := out(m); !strings.Contains(got, "forwarders ok  none") {
		t.Errorf("in use should be ok:\n%s", got)
	}

	m.Containers = []labelled{
		{Name: "island-gone-fwd-h-80", Island: "gone", Role: "forwarder", State: "running", Restart: "unless-stopped"},
		{Name: "island-new-fwd-h-80", Island: "new", Role: "forwarder", State: "running", Restart: "no"},
	}
	m.Down = map[string]string{"docker/new": "island down new --isolation container"}
	got := out(m)
	for _, want := range []string{
		"forwarders warn 2 forwarders with no session or check",
		"gone             island-gone-fwd-h-80  docker, running, restart unless-stopped: starts again at every boot",
		"remove: docker rm -f island-gone-fwd-h-80 (no island named \"gone\"",
		"`island down PATH --isolation container`",
		"new              island-new-fwd-h-80  docker, running, restart no: doesn't come back after a reboot",
		"remove: island down new --isolation container",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, got)
		}
	}

	// On Linux every isolation with forwarders is docker's. Idle forwarders
	// leave the exit status to the default isolation, which can run here on
	// either OS the tests run on (vm's engine follows the test host's).
	m.OS, m.Krun, m.AppleContainer = "linux", true, true
	if got := out(m); !strings.Contains(got, "`island down PATH` does") {
		t.Errorf("linux by-path hint:\n%s", got)
	}
	if err := runDoctor(&bytes.Buffer{}, m); err != nil {
		t.Errorf("idle forwarders failed doctor: %v", err)
	}

	m.ContainersErr = "permission denied"
	if got := out(m); !strings.Contains(got, "couldn't list docker's containers: permission denied") {
		t.Errorf("list error:\n%s", got)
	}
	if got := out(machine{OS: "linux", DockerBin: true}); strings.Contains(got, "forwarders") {
		t.Errorf("no daemon, no forwarders line:\n%s", got)
	}
}

// On a Mac, Apple container's idle forwarders are listed with their engine,
// what a reboot does to them, another state dir when one made them, and
// the down for that engine, or the container commands when no definition
// loads. A warning, never doctor's exit status.
func TestDoctorAppleForwarders(t *testing.T) {
	out := func(m machine) (string, error) {
		var b bytes.Buffer
		err := runDoctor(&b, m)
		return b.String(), err
	}
	m := machine{OS: "darwin", Arch: "arm64", AppleContainer: true}
	m.Containers = []labelled{
		{Engine: engineApple, Name: "island-pi-fwd-model", Island: "pi", Role: "forwarder", State: "running"},
		{Engine: engineApple, Name: "island-pi-fwd-search", Island: "pi", Role: "forwarder", State: "running", Made: "/Users/x/.other/island/pi/apple-container"},
		{Engine: engineApple, Name: "island-old-fwd-h", Island: "old", Role: "forwarder", State: "stopped"},
	}
	m.Down = map[string]string{"apple-container/pi": "island down pi"}
	got, err := out(m)
	for _, want := range []string{
		"forwarders warn 3 forwarders with no session or check",
		"old              island-old-fwd-h  apple-container, stopped, no restart policy (Apple container has none)\n",
		"remove: container rm -f island-old-fwd-h; container network rm island-old (no island named \"old\" loads here under Apple container; if it ran from a path, `island down PATH --isolation vm` does the same)",
		"pi               island-pi-fwd-search  apple-container, running, no restart policy (Apple container has none), made under another state dir (/Users/x/.other/island/pi/apple-container)\n",
		"pi               island-pi-fwd-model  apple-container, running, no restart policy (Apple container has none)\n",
		"remove: island down pi\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "island-old-fwd-h") > strings.Index(got, "island-pi-fwd-search") {
		t.Errorf("not grouped by island:\n%s", got)
	}
	if err != nil && strings.Contains(err.Error(), "forwarder") {
		t.Errorf("idle forwarders failed doctor: %v", err)
	}
	m.Containers = append(m.Containers, labelled{Engine: engineApple, Name: "island-pi-1", Island: "pi", Role: "session", State: "running", Uses: true},
		labelled{Engine: engineApple, Name: "island-old-1", Island: "old", Role: "check", State: "running", Uses: true})
	if got, _ := out(m); !strings.Contains(got, "forwarders ok  none without a session or check of their island (apple-container)") {
		t.Errorf("every forwarder in use:\n%s", got)
	}
	// One engine unreadable: say so, and still list the other.
	m.DockerUp, m.ContainersErr = true, "permission denied"
	m.Containers = m.Containers[:1]
	got, _ = out(m)
	if !strings.Contains(got, "couldn't list docker's containers: permission denied") || !strings.Contains(got, "island-pi-fwd-model  apple-container") {
		t.Errorf("one engine unreadable:\n%s", got)
	}
	m.AppleErr = "apiserver is not running"
	if got, _ := out(m); strings.Contains(got, "forwarders warn") || !strings.Contains(got, "couldn't list apple-container's containers: apiserver is not running") {
		t.Errorf("both unreadable:\n%s", got)
	}
}

// foreignOnly keeps a forwarder's state dir only when it is another one.
func TestForeignOnly(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	own := (&island.Island{Name: "pi", Engine: engineApple}).StateLabel()
	cs := foreignOnly([]labelled{
		{Engine: engineApple, Island: "pi", Made: own},
		{Engine: engineApple, Island: "pi", Made: "/elsewhere"},
		{Island: "pi", Made: own}, // docker's own dir differs from Apple's
	})
	if cs[0].Made != "" || cs[1].Made != "/elsewhere" || cs[2].Made == "" {
		t.Errorf("foreignOnly: %+v", cs)
	}
}
