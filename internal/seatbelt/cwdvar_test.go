package seatbelt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestEnvExpandsCwd(t *testing.T) {
	s := testIsland(t, nil, "rw")
	s.Env = map[string]string{"PI_CODING_AGENT_DIR": "${cwd}/.pi-agent"}
	if got := strings.Join(env(s, "/work/run-1", "/tmp/session", "http://127.0.0.1:9"), "\n"); !strings.Contains(got, "PI_CODING_AGENT_DIR=/work/run-1/.pi-agent") {
		t.Errorf("env:\n%s", got)
	}
}

// Seatbelt can't remap a path, so nothing mounts at ${cwd}.
func TestPlanRefusesCwdMount(t *testing.T) {
	s := testIsland(t, []island.Mount{{Src: "skills", Dst: "${cwd}/skills"}}, "rw")
	os.MkdirAll(filepath.Join(s.Dir, "skills"), 0o755)
	cwd := t.TempDir()
	os.MkdirAll(filepath.Join(cwd, "skills"), 0o755)
	if _, err := plan(s, []string{"sh"}, cwd); err == nil || !strings.Contains(err.Error(), "can't mount anything into the working directory") {
		t.Fatalf("plan err = %v", err)
	}
}
