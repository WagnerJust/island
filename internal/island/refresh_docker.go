package island

import (
	"strings"
	"time"
)

// RouteSeam implements RouteRefresher for docker, containers and krun VMs
// alike: they share the forwarders.
//
// A docker forwarder can be recreated under running sessions. They reach it
// by its alias through docker's DNS, and their sidecar's firewall allows the
// whole on-link network rather than one address, so a new forwarder with a
// new address on the island network is reached by their next connection.
func (dockerBackend) RouteSeam(s *Island) (RouteSeam, string) {
	return dockerSeam{s}, "its forwarder was recreated, so connections open through it were cut; new ones go to the new address"
}

type dockerSeam struct{ s *Island }

func (d dockerSeam) Current(r Route) string {
	out, err := docker("inspect", "--format", `{{index .Config.Labels "island.upstream"}} {{.State.Running}}`, d.s.forwarderName(r))
	f := strings.Fields(out)
	if err != nil || len(f) != 2 || f[1] != "true" {
		return ""
	}
	return f[0]
}

// Recreate runs up, which replaces every forwarder whose address is no
// longer answered and keeps the rest, with the same forwarder definition a
// session's up uses. It doesn't remove forwarders for routes no longer
// configured: sessions started before the definition changed may still be
// using them, and that is for an up to decide, not a timer.
//
// Not when nothing uses the forwarders: a refresher can tick after its
// session ended and before it notices, and must not bring back forwarders
// a reap would remove (ADR 0013). The refresher holds the lock, so the
// answer can't change before up runs.
func (d dockerSeam) Recreate(r Route, up string) error {
	if unused, _ := reapDecision(d.s.forwarderUsers()); unused {
		return nil
	}
	d.s.refreshing = true
	defer func() { d.s.refreshing = false }()
	return d.s.Up()
}

// InUse implements ForwarderReaper. Only "no such container" or an answer
// that the container is over ends the wait: a daemon that is busy or
// restarting must not end it, or the reap that follows can't list the
// users, keeps the forwarders, and nothing reaps after.
func (dockerBackend) InUse(s *Island, session string) bool {
	if s.useHeld(session) {
		return true
	}
	out, err := docker("inspect", "--format", "{{.State.Status}}\t{{.Created}}", session)
	if err != nil {
		return !noSuchContainer(err)
	}
	state, created, _ := strings.Cut(out, "\t")
	t, _ := time.Parse(time.RFC3339Nano, created)
	return containerLive(state, t, time.Now())
}

// noSuchContainer reports whether a docker error says the container
// doesn't exist ("No such object", "No such container").
func noSuchContainer(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "no such ")
}

// ReapForwarders implements ForwarderReaper.
func (dockerBackend) ReapForwarders(s *Island) { s.ReapForwarders() }
