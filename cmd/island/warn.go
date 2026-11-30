package main

import (
	"os"

	"github.com/WagnerJust/island/internal/island"
)

// checkAndWarn prints the write scope, runs the backend's check, then prints the disclosure
// warnings whatever its result. Done here, above the backends, so no backend
// can lack them: every check, on its own or from install, comes through.
func checkAndWarn(b island.Backend, s *island.Island) error {
	err := island.RunCheck(b, s)
	s.PrintDisclosures(os.Stdout)
	return err
}

// warnSession prints, before a session starts, the isolation warning and the
// files in the working directory that look like secrets. check can't: it doesn't run from the
// directory a session will.
func warnSession(s *island.Island) {
	s.WarnIsolation(os.Stderr)
	if cwd, err := os.Getwd(); err == nil {
		s.WarnCwdSecrets(os.Stderr, cwd)
	}
}
