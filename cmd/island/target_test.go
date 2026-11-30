package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/buildinfo"
	"github.com/WagnerJust/island/internal/island"
)

// benchFile writes a machine description for a machine unlike this one.
func benchFile(t *testing.T) (string, island.Target) {
	t.Helper()
	arch := "amd64"
	if runtime.GOARCH == "amd64" {
		arch = "arm64"
	}
	tg := island.Target{OS: "linux", Arch: arch, UID: 1000, GID: 1000, User: "you", Home: "/home/you", Root: "/home/you/.config/island"}
	b, _ := json.Marshal(tg)
	p := filepath.Join(t.TempDir(), "bench.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, tg
}

func TestMachinePrintsAValidTarget(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	out, err := capture(t, func() error { return run([]string{"machine"}) })
	if err != nil {
		t.Fatal(err)
	}
	tg, err := island.ParseTarget([]byte(out))
	if err != nil {
		t.Skipf("this machine can't be a target (%v); the output was %s", err, out)
	}
	if tg.Arch != runtime.GOARCH || tg.Root != os.Getenv("ISLAND_HOME") {
		t.Errorf("machine: %+v", tg)
	}
	if err := run([]string{"machine", "extra"}); err == nil {
		t.Error("machine with an argument: want an error")
	}
}

func TestNewForAndForeignRefusals(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_ISOLATION", "")
	file, tg := benchFile(t)
	out, err := capture(t, func() error { return run([]string{"new", "bx", "--from", "pi", "--for", file}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "island export bx") || strings.Contains(out, "island run bx") {
		t.Errorf("new --for should point at build and export, not run:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "bx", island.TargetFile)); err != nil {
		t.Errorf("no %s: %v", island.TargetFile, err)
	}

	for _, cmd := range []string{"up", "check", "run", "shell", "args"} {
		err := run([]string{cmd, "bx"})
		if err == nil || !strings.Contains(err.Error(), "rendered for another machine") || !strings.Contains(err.Error(), "architecture "+tg.Arch) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	out, err = capture(t, func() error { return run([]string{"resolve", "bx"}) })
	if err != nil || !strings.Contains(out, "engine=docker") || !strings.Contains(out, "for another machine: linux/"+tg.Arch) {
		t.Errorf("resolve: %q %v", out, err)
	}
	if err := run([]string{"new", "--for", filepath.Join(t.TempDir(), "missing.json"), "nope"}); err == nil {
		t.Error("--for a missing file: want an error")
	}
}

func TestForeignSeatbeltBuildRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_ISOLATION", "")
	_, tg := benchFile(t)
	dir := filepath.Join(home, "sb")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, island.ConfigFile), []byte(`{"command":["x"],"isolations":["seatbelt"]}`), 0o644)
	b, _ := json.Marshal(tg)
	os.WriteFile(filepath.Join(dir, island.TargetFile), b, 0o644)
	// On a Mac seatbelt is registered and refused as imageless; elsewhere
	// the backend lookup refuses. Either way nothing is built.
	if err := run([]string{"build", "sb"}); err == nil || !strings.Contains(err.Error(), "another machine") && !strings.Contains(err.Error(), "doesn't have") {
		t.Errorf("seatbelt build for another machine: %v", err)
	}
}

func TestSkewWarning(t *testing.T) {
	m := island.Manifest{Engine: "docker", Source: "sha256:aaaaaaaaaaaaaaaaaaaa", Images: []string{"island-box", island.ForwarderTag, "island-sidecar:old"}}
	if w := skewWarning(m, m.Source, "island-sidecar:new"); w != "" {
		t.Errorf("same build: %q", w)
	}
	w := skewWarning(m, "sha256:bbbbbbbbbbbbbbbbbbbb", "island-sidecar:new")
	for _, want := range []string{
		buildinfo.ShortSource("sha256:aaaaaaaaaaaaaaaaaaaa"), buildinfo.ShortSource("sha256:bbbbbbbbbbbbbbbbbbbb"),
		"island-sidecar:new", "same build on both",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
	m.Engine = "apple-container"
	if w := skewWarning(m, "sha256:bbbb", ""); !strings.Contains(w, "island-init") {
		t.Errorf("mac vm: %s", w)
	}
}
