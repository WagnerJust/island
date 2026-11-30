package seatbelt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestProfileRules(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "gitconfig")
	os.WriteFile(file, nil, 0o644)
	got := Profile(Policy{
		ProxyPort: 4321,
		Write:     []string{dir},
		Read:      []string{file},
		DenyRead:  []string{"/Users/someone"},
		Devices:   []string{"/dev/ttys009"},
	})
	for _, want := range []string{
		"(allow default)",
		"(deny network*)",
		`(allow network-outbound (remote ip "localhost:4321"))`,
		"(deny mach-lookup)",
		`(global-name "com.apple.system.opendirectoryd.libinfo")`,
		"(deny file-write*)",
		`(subpath ` + quote(dir) + `)`,
		`(literal ` + quote(file) + `)`, // a file mount doesn't open its directory
		`(literal "/dev/ttys009")`,
		`(deny file-read*` + "\n" + `  (subpath "/Users/someone"))`,
		"(allow file-read-metadata)",
		"(allow signal (target same-sandbox))",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "com.apple.dnssd") || strings.Contains(got, "mDNSResponder") {
		t.Error("DNS must stay closed")
	}
	if strings.Contains(got, "ttys*") || strings.Contains(got, `"^/dev/ttys`) {
		t.Error("only the session's own terminal may be writable")
	}
	// Every allow comes after the deny it narrows: last match wins.
	if strings.Index(got, "(deny file-write*)") > strings.Index(got, "(allow file-write*") {
		t.Error("write allow precedes the deny")
	}
	if strings.Index(got, "(deny file-read*") > strings.Index(got, "(allow file-read*") {
		t.Error("read allow precedes the deny")
	}
}

func TestExpandPathsResolvesLinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got := expandPaths([]string{link + "/", link})
	realResolved, _ := filepath.EvalSymlinks(real)
	if len(got) != 2 || !contains(got, link) || !contains(got, realResolved) {
		t.Fatalf("expandPaths = %v, want %s and %s", got, link, realResolved)
	}
}

func TestQuote(t *testing.T) {
	if got := quote(`a"b\c`); got != `"a\"b\\c"` {
		t.Fatalf("quote = %s", got)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func testIsland(t *testing.T, mounts []island.Mount, cwd string) *island.Island {
	t.Helper()
	return &island.Island{Name: "t", Dir: t.TempDir(), Config: island.Config{
		Command: []string{"sh"}, Cwd: cwd, Mounts: mounts, Isolation: "seatbelt",
	}}
}

func TestPlanRefusesRemappedMounts(t *testing.T) {
	src := t.TempDir()
	s := testIsland(t, []island.Mount{{Src: src, Dst: "/elsewhere"}}, "rw")
	_, err := plan(s, []string{"sh"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "can't remap") {
		t.Fatalf("plan err = %v", err)
	}
}

func TestPlanMountsAndCwd(t *testing.T) {
	rw, ro, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	s := testIsland(t, []island.Mount{{Src: rw, RW: true}, {Src: ro, RO: true}}, "ro")
	l, err := plan(s, []string{"sh", "-c", "true"}, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(l.write, rw) || contains(l.write, ro) || contains(l.write, cwd) {
		t.Errorf("write = %v: want the rw mount only", l.write)
	}
	if !contains(l.read, ro) || !contains(l.read, cwd) {
		t.Errorf("read = %v: want the ro mount and the ro cwd", l.read)
	}
	if !filepath.IsAbs(l.command[0]) || l.command[2] != "true" {
		t.Errorf("command = %v: want an absolute program and the args", l.command)
	}

	home, _ := os.UserHomeDir()
	if _, err := plan(testIsland(t, nil, "rw"), []string{"sh"}, home); err == nil {
		t.Error("cwd = home must be refused, as for docker")
	}
	if _, err := plan(testIsland(t, nil, "rw"), []string{"no-such-command-here"}, cwd); err == nil {
		t.Error("a command missing from PATH must be an error")
	}
}

func TestPlanRefusesUnreadableCommand(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir, err := os.MkdirTemp(home, ".island-test-")
	if err != nil {
		t.Skip("home not writable:", err)
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "tool")
	os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)
	_, err = plan(testIsland(t, nil, "none"), []string{bin}, "")
	if err == nil || !strings.Contains(err.Error(), "mount it") {
		t.Fatalf("plan err = %v, want a hint to mount it", err)
	}
	if _, err := plan(testIsland(t, []island.Mount{{Src: dir, RO: true}}, "none"), []string{bin}, ""); err != nil {
		t.Fatalf("mounted command: %v", err)
	}
}

func TestEnvIsMinimal(t *testing.T) {
	t.Setenv("ISLAND_TEST_SECRET", "hunter2")
	t.Setenv("ISLAND_TEST_PASSED", "yes")
	s := testIsland(t, nil, "rw")
	s.Env = map[string]string{"PI_OFFLINE": "1"}
	s.PassEnv = []string{"ISLAND_TEST_PASSED", "ISLAND_TEST_UNSET"}
	got := strings.Join(env(s, "", "/tmp/session", "http://127.0.0.1:9"), "\n")
	for _, want := range []string{"TMPDIR=/tmp/session", "HTTPS_PROXY=http://127.0.0.1:9", "http_proxy=http://127.0.0.1:9",
		"NODE_USE_ENV_PROXY=1", "PI_OFFLINE=1", "ISLAND_TEST_PASSED=yes"} {
		if !strings.Contains(got, want) {
			t.Errorf("env lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hunter2") || strings.Contains(got, "ISLAND_TEST_UNSET") {
		t.Errorf("env leaks the host environment:\n%s", got)
	}
}

func TestProfileNestedReadOnly(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	rw := filepath.Join(root, "agent")
	ro := filepath.Join(rw, "mid", "extensions")
	inner := filepath.Join(ro, "scratch") // rw inside ro: the deeper mount wins
	os.MkdirAll(inner, 0o755)
	got := Profile(Policy{ProxyPort: 1, Write: []string{rw, inner}, ReadOnly: []string{ro}})

	allowRW := strings.Index(got, "(allow file-write*\n  (subpath "+quote(rw)+"))")
	denyRO := strings.Index(got, "(deny file-write* (subpath "+quote(ro)+"))")
	allowInner := strings.Index(got, "(allow file-write*\n  (subpath "+quote(inner)+"))")
	if allowRW < 0 || denyRO < 0 || allowInner < 0 || !(allowRW < denyRO && denyRO < allowInner) {
		t.Errorf("want rw allow, then ro deny, then the inner rw allow (%d, %d, %d):\n%s", allowRW, denyRO, allowInner, got)
	}
	// Renaming mid or agent would move the read-only tree out from under its
	// deny; nothing above the writable root needs it.
	for _, a := range []string{rw, filepath.Join(rw, "mid")} {
		if !strings.Contains(got, "(literal "+quote(a)+")") || !strings.Contains(got, "(deny file-write-unlink") {
			t.Errorf("ancestor %s isn't protected from unlink:\n%s", a, got)
		}
	}
	if strings.Contains(got, "(literal "+quote(root)+")") {
		t.Errorf("%s is outside every writable path and needs no rule", root)
	}
}
