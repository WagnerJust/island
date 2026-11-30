package seatbelt

import (
	"fmt"

	"github.com/WagnerJust/island/internal/island"
)

// checkFiles is the files section of Check: the plants run under a session
// started exactly as Run starts one (start: the profile, its write rules,
// the cwd mode), in the scratch project.
func checkFiles(s *island.Island) int {
	fmt.Println("  files: plants from a session in a scratch project, then the session audit")
	return island.CheckSessionFiles(s, func(dir, script string) (string, error) {
		ss, err := start(s, []string{"/bin/sh"}, dir, debugOut(), nil, "")
		if err != nil {
			return "", err
		}
		defer ss.Close()
		out, err := ss.execCmd("/bin/sh", "-c", script).Output()
		return string(out), err
	})
}
