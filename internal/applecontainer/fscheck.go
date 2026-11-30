package applecontainer

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"

	"github.com/WagnerJust/island/internal/island"
)

// startAudit is StartAudit for a session container named as run names it,
// which knows to look for the container after its client exits.
func startAudit(s *island.Island, cwd string) (*island.Audit, error) {
	a, err := s.StartAudit(cwd)
	if err != nil {
		return nil, err
	}
	name := sessionName(s)
	a.Record.Session = name
	a.StillRunning = func() bool {
		cs, err := listContainers(s.Name, "session")
		if err != nil {
			return false
		}
		for _, c := range cs {
			if c.Configuration.ID == name && c.Status.State == "running" {
				return true
			}
		}
		return false
	}
	return a, nil
}

// checkFiles is the files section of check: the plants run in a VM started
// exactly as a session's (runArgs: the session image, island-init's drop,
// every mount, the cwd mode), with the scratch project as its working
// directory.
//
// use is the check's, and useFile its file, which the client holds too.
func checkFiles(s *island.Island, img string, fwds []Forwarder, use string, useFile *os.File) int {
	fmt.Println("  files: plants from a session in a scratch project, then the session audit")
	return island.CheckSessionFiles(s, func(dir, script string) (string, error) {
		cwd := dir
		if s.Cwd == "none" {
			cwd = ""
		}
		name := fmt.Sprintf("island-%s-fscheck-%d", s.Name, os.Getpid())
		a, err := runArgs(s, img, fwds, []string{"/bin/sh", "-c", script},
			sessionOpts{name: name, role: "check", use: use, cwd: cwd, mounts: true})
		if err != nil {
			return "", err
		}
		var out, errb bytes.Buffer
		cmd := exec.Command(bin, a...)
		cmd.Stdout, cmd.Stderr = &out, &errb
		cmd.ExtraFiles = []*os.File{useFile}
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("%v: %s", err, lastLines(errb.String(), 3))
		}
		return out.String(), nil
	})
}
