// Package applecontainer runs islands under isolation "vm" on macOS through
// Apple's `container` CLI, which gives each container its own lightweight
// Virtualization.framework VM.
//
// It keeps ADR 0002's design: an internal network with no route out, and a
// socat forwarder on that network and on container's NAT network as the only
// way out. Two things differ from docker. The internal network reaches the
// Mac itself, so every session also runs behind its own nftables firewall
// (firewall.go). And it has no DNS, so route names go into /etc/hosts.
package applecontainer

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

func init() {
	island.Register("vm", "apple-container", backend{})
}

type backend struct{}

func (backend) Build(s *island.Island, extra []string) error { return build(s, extra) }
func (backend) Up(s *island.Island) error                    { return upAlone(s) }
func (backend) Down(s *island.Island) error                  { return down(s) }
func (backend) Check(s *island.Island) error                 { return check(s) }
func (backend) Args(s *island.Island, cmd []string, cwd string) ([]string, error) {
	return sessionArgs(s, cmd, cwd)
}
func (backend) Run(s *island.Island, cmd []string) error { return run(s, cmd) }

// HasImage, SessionImage and BuildFlag make the backend a
// island.ImageStore: a session runs the image derived from the
// definition's (Image), which `island build` makes.
func (backend) HasImage(ref string) bool {
	_, err := inspectImage(ref)
	return err == nil
}
func (backend) SessionImage(s *island.Island) string { return Image(s) }
func (backend) BuildFlag() string                    { return buildFlag }

// Sessions implements Observer: running session containers, from their
// labels and container's start time.
func (backend) Sessions() ([]island.Session, error) {
	out, err := cli("list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var cs []struct {
		containerInfo
		Status struct {
			State       string `json:"state"`
			StartedDate string `json:"startedDate"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		return nil, fmt.Errorf("container list: %w", err)
	}
	var ss []island.Session
	for _, c := range cs {
		l := c.Configuration.Labels
		if l["island.role"] != "session" || c.Status.State != "running" {
			continue
		}
		started, _ := time.Parse(time.RFC3339, c.Status.StartedDate)
		iso := l["island.isolation"]
		if iso == "" {
			iso = "vm"
		}
		ss = append(ss, island.Session{Island: l["island"], ID: c.Configuration.ID, Isolation: iso,
			Engine: "apple-container", Cwd: l["island.cwd"], Started: started})
	}
	return ss, nil
}

// Stop implements Stopper: it stops the session's container, which sends
// SIGTERM to island-init's waiter, which passes it to the session and lets
// the firewall logger catch up. After 10 seconds container kills the VM.
// Sessions run with --rm, so a stopped one is also removed.
func (backend) Stop(sess island.Session) error {
	if sess.ID == "" {
		return fmt.Errorf("no session id")
	}
	_, err := cli("stop", "--time", "10", sess.ID)
	return err
}

// Logs implements Observer: the forwarders' connections, live and
// archived, each attributed to the session whose firewall logged it, and
// the blocked attempts each session's firewall logged.
func (backend) Logs(s *island.Island, since time.Time, w io.Writer) error {
	fwds, err := s.ArchivedForwarderLogs()
	if err != nil {
		return err
	}
	cs, err := listContainers(s.Name, "forwarder")
	if err != nil {
		return err
	}
	for _, c := range cs {
		if l, err := forwarderLog(c.Configuration.ID); err == nil {
			fwds = append(fwds, l)
		}
	}
	l, err := s.ReadSessionLogs()
	if err != nil {
		return err
	}
	// Sessions' firewalls log each connection's source, so attribution by
	// time, across VMs' clocks, is only the fallback.
	island.WriteConnLog(w, since, fwds, l, time.Second)
	return nil
}
