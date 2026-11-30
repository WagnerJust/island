//go:build darwin

package seatbelt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSessionEnvAllowlist runs /usr/bin/env as a real session would run, under
// sandbox-exec with the session's profile and environment. seatbelt runs a
// native process, so this is what proves an unnamed host variable doesn't
// arrive: only the base (PATH, HOME, USER, TERM, LANG, SHELL), the session's
// TMPDIR and proxy, env and passEnv.
func TestSessionEnvAllowlist(t *testing.T) {
	if _, err := os.Stat(SandboxExec); err != nil {
		t.Skip(err)
	}
	t.Setenv("ISLAND_TEST_SECRET", "hunter2")
	t.Setenv("ISLAND_TEST_PASSED", "yes")
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	s := testIsland(t, nil, "rw")
	s.Env = map[string]string{"PI_OFFLINE": "1"}
	s.PassEnv = []string{"ISLAND_TEST_PASSED", "ISLAND_TEST_UNSET"}
	ss, err := start(s, []string{"/usr/bin/env"}, cwd, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	out, err := ss.execCmd(ss.command...).Output()
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "TERM": true, "LANG": true, "SHELL": true,
		"TMPDIR": true, "NODE_USE_ENV_PROXY": true, "PI_OFFLINE": true, "ISLAND_TEST_PASSED": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "http_proxy": true, "https_proxy": true, "ALL_PROXY": true, "all_proxy": true,
		// Set by the OS for every process, not taken from the host's environment.
		"__CF_USER_TEXT_ENCODING": true,
	}
	got := map[string]bool{}
	for _, kv := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		k, _, _ := strings.Cut(kv, "=")
		got[k] = true
		if !allowed[k] {
			t.Errorf("session got %s, which nothing named", kv)
		}
	}
	if !got["ISLAND_TEST_PASSED"] || !got["PI_OFFLINE"] {
		t.Errorf("session lacks a named variable:\n%s", out)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Errorf("session got the unnamed secret:\n%s", out)
	}
}

// TestArgsHidesPassEnvValues: `island args` prints a passEnv variable as a
// reference to the shell's own, as docker's `-e K` does, not its value.
func TestArgsHidesPassEnvValues(t *testing.T) {
	t.Setenv("ISLAND_TEST_TOKEN", "hunter2")
	s := testIsland(t, nil, "rw")
	s.Env = map[string]string{"PI_OFFLINE": "1"}
	s.PassEnv = []string{"ISLAND_TEST_TOKEN"}
	a, err := backend{}.Args(s, []string{"/bin/sh"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(a, " ")
	if strings.Contains(j, "hunter2") || !strings.Contains(j, `ISLAND_TEST_TOKEN="$ISLAND_TEST_TOKEN"`) || !strings.Contains(j, "PI_OFFLINE=1") {
		t.Errorf("args: %s", j)
	}
}
