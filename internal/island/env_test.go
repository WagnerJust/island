package island

import (
	"strings"
	"testing"
)

// envFlags returns the value of every -e in a docker run line.
func envFlags(args []string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-e" {
			out = append(out, args[i+1])
		}
	}
	return out
}

// TestRunArgsEnvAllowlist: docker gives a container only what its run line
// names, so the run line is the whole story. Every -e must be an env entry
// or a passEnv name that is set; a host variable named nowhere must not
// appear, by name or by value.
func TestRunArgsEnvAllowlist(t *testing.T) {
	t.Setenv("ISLAND_TEST_SECRET", "hunter2")
	t.Setenv("ISLAND_TEST_PASSED", "yes")
	s := &Island{Name: "x", Config: Config{Image: "island-x", Isolation: "container", Cwd: "none",
		Env:     map[string]string{"PI_OFFLINE": "1"},
		PassEnv: []string{"ISLAND_TEST_PASSED", "ISLAND_TEST_UNSET"},
	}}
	for _, sidecar := range []string{"", "island-x-1-net"} {
		a, err := s.runArgs([]string{"bash"}, false, "/tmp/w", sidecar)
		if err != nil {
			t.Fatal(err)
		}
		got := envFlags(a)
		if strings.Join(got, " ") != "PI_OFFLINE=1 ISLAND_TEST_PASSED" {
			t.Errorf("sidecar %q: -e flags %q, want exactly PI_OFFLINE=1 and ISLAND_TEST_PASSED", sidecar, got)
		}
		if j := strings.Join(a, " "); strings.Contains(j, "ISLAND_TEST_SECRET") || strings.Contains(j, "hunter2") ||
			strings.Contains(j, "--env-file") || strings.Contains(j, "ISLAND_TEST_UNSET") {
			t.Errorf("sidecar %q: run line carries an unnamed variable: %s", sidecar, j)
		}
	}
}
