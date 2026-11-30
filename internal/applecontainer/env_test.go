package applecontainer

import (
	"strings"
	"testing"
)

// TestRunArgsEnvAllowlist: container gives a VM only what its run line
// names. Every -e must be an env entry, a passEnv name that is set, or one
// of island-init's own inputs; a host variable named nowhere must not
// appear, by name or by value.
func TestRunArgsEnvAllowlist(t *testing.T) {
	t.Setenv("ISLAND_TEST_SECRET", "hunter2")
	t.Setenv("ISLAND_TEST_PASSED", "yes")
	s := testIsland(t)
	s.PassEnv = []string{"ISLAND_TEST_PASSED", "ISLAND_TEST_UNSET"}
	fwds := []Forwarder{{Host: "homeserver", IP: "192.168.128.2", Ports: []int{80}}}
	a, err := runArgs(s, "i", fwds, []string{"x"}, sessionOpts{name: "n", role: "session", cwd: t.TempDir(), log: "/state/n.log"})
	if err != nil {
		t.Fatal(err)
	}
	var user []string
	for i := 0; i+1 < len(a); i++ {
		if a[i] != "-e" {
			continue
		}
		k, _, _ := strings.Cut(a[i+1], "=")
		if !initInputs[k] {
			user = append(user, a[i+1])
		}
	}
	if strings.Join(user, " ") != "A=1 B=2 ISLAND_TEST_PASSED" {
		t.Errorf("-e flags %q, want exactly A=1, B=2 and ISLAND_TEST_PASSED", user)
	}
	if j := strings.Join(a, " "); strings.Contains(j, "ISLAND_TEST_SECRET") || strings.Contains(j, "hunter2") ||
		strings.Contains(j, "--env-file") || strings.Contains(j, "ISLAND_TEST_UNSET") {
		t.Errorf("run line carries an unnamed variable: %s", j)
	}
}
