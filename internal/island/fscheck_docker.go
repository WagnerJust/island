package island

import (
	"fmt"
	"os"
	"strings"
)

// startDockerAudit is StartAudit for a docker session container named
// session, which knows to look for the container after its client exits:
// a detached session (^P^Q) is still writing.
func (s *Island) startDockerAudit(cwd, session string) (*Audit, error) {
	a, err := s.StartAudit(cwd)
	if err != nil {
		return nil, err
	}
	a.StillRunning = func() bool {
		out, err := docker("inspect", "--format", "{{.State.Running}}", session)
		return err == nil && strings.TrimSpace(out) == "true"
	}
	return a, nil
}

// checkFiles is the files section of Check: the plants run in a container
// built exactly as a session's (runArgs: the session image and user, the
// runtime, every mount, the cwd mode), with the scratch project as its
// working directory, on the island network.
func (s *Island) checkFiles() int {
	fmt.Println("  files: plants from a session in a scratch project, then the session audit")
	return CheckSessionFiles(s, func(dir, script string) (string, error) {
		cmd := []string{"-c", script}
		args, err := s.runArgs(cmd, false, dir, "")
		if err != nil {
			return "", err
		}
		// The image's own entrypoint, if it has one, must not get in the way
		// of the shell, and the container is the check's, not a session.
		img := len(args) - len(cmd) - 1
		if img < 0 || args[img] != s.Image {
			return "", fmt.Errorf("unexpected docker run line")
		}
		args = append(append(append([]string{}, args[:img]...),
			"--name", fmt.Sprintf("island-%s-fscheck-%d", s.Name, os.Getpid()),
			"--label", "island.role=check", "--entrypoint", "/bin/sh"), args[img:]...)
		return docker(args...)
	})
}
