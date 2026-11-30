//go:build darwin

package seatbelt

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

// TestProbesDiscriminate runs every control twice: under the session's real
// profile, where it must be blocked, and under an allow-everything profile,
// where it must get through. The second half is what makes Check worth
// trusting: a probe that reports "blocked" whatever the profile says would
// pass the first half alone.
func TestProbesDiscriminate(t *testing.T) {
	if _, err := os.Stat(SandboxExec); err != nil {
		t.Skip(err)
	}
	home, _ := os.UserHomeDir()
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	s := testIsland(t, nil, "rw")
	ss, err := start(s, []string{"/bin/sh"}, cwd, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	run := func(p probe) bool {
		got := p.in(ss)
		if p.cleanup != nil {
			p.cleanup()
		}
		return got
	}
	for _, p := range probes(s, ss, home, cwd) {
		if got := run(p); got != p.want {
			t.Errorf("real profile: %s %s: got %v, want %v", p.target, p.why, got, p.want)
		}
	}

	if err := os.WriteFile(ss.profile, []byte("(version 1)\n(allow default)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range probes(s, ss, home, cwd) {
		if p.want {
			continue
		}
		if p.ref != nil && !p.ref() {
			t.Logf("open profile: %s: skipped, it fails outside the island too", p.target)
			continue
		}
		if p.target == "example.com:443 via the proxy" || p.target == "http://example.com/ via the proxy" {
			continue // the proxy, not the profile, refuses these
		}
		if !run(p) {
			t.Errorf("open profile: %s (%s) still reports blocked; the probe can't see the boundary", p.target, p.why)
		}
	}
}

// TestNestedReadOnlyProbes is the case a calling tool found: a read-only mount inside
// a read-write one was writable. Under the real profile every nested-mount
// control must be blocked; under an open profile every one must get through,
// and its cleanup must leave the tree as it was.
func TestNestedReadOnlyProbes(t *testing.T) {
	if _, err := os.Stat(SandboxExec); err != nil {
		t.Skip(err)
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	rw := filepath.Join(root, "agent")
	ro := filepath.Join(rw, "mid", "extensions")
	os.MkdirAll(ro, 0o755)
	os.WriteFile(filepath.Join(ro, "keep"), []byte("x"), 0o644)
	s := testIsland(t, []island.Mount{{Src: rw, RW: true}, {Src: ro, RO: true}}, "rw")
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	ss, err := start(s, []string{"/bin/sh"}, cwd, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	ps := nestedROProbes(ss)
	if len(ps) != 4 { // create, delete, rename the mount, rename mid
		t.Fatalf("%d nested probes, want 4", len(ps))
	}
	for _, p := range ps {
		got := p.in(ss)
		if p.cleanup != nil {
			p.cleanup()
		}
		if got {
			t.Errorf("real profile: %s got through", p.target)
		}
	}
	if err := os.WriteFile(ss.profile, []byte("(version 1)\n(allow default)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		got := p.in(ss)
		if p.cleanup != nil {
			p.cleanup()
		}
		if !got {
			t.Errorf("open profile: %s still blocked; the probe can't see the boundary", p.target)
		}
	}
	entries, _ := os.ReadDir(ro)
	if len(entries) != 1 || entries[0].Name() != "keep" {
		t.Errorf("cleanup left %v in %s", entries, ro)
	}
	if _, err := os.Stat(filepath.Join(rw, "mid", "extensions", "keep")); err != nil {
		t.Errorf("a rename wasn't undone: %v", err)
	}
	// Plain writes in the read-write parent must still work.
	if err := ss.execCmd("/usr/bin/touch", filepath.Join(rw, "ok")).Run(); err != nil {
		t.Errorf("open profile: writing the rw mount: %v", err)
	}
}
