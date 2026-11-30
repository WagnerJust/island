package applecontainer

import (
	"errors"

	"github.com/WagnerJust/island/internal/island"
)

// upToDate reports whether a forwarder labelled label still serves f: the
// label is exactly f's, or it has f's ports and each of its addresses is
// still among its route's answers. A name with several addresses, or whose
// answers rotate, then keeps its forwarder.
func upToDate(label string, f fwdSpec, routes []island.Route) bool {
	return label == f.label() || island.UpLabelAnswered(label, hostRoutes(routes, f.Host))
}

// hostRoutes are the routes a forwarder for host serves.
func hostRoutes(routes []island.Route, host string) []island.Route {
	var out []island.Route
	for _, r := range routes {
		if r.Host == host {
			out = append(out, r)
		}
	}
	return out
}

// errPinned is why the refresher never recreates a forwarder here.
var errPinned = errors.New("its forwarder is kept: every running session's firewall and /etc/hosts name the forwarder's own address, " +
	"which a new forwarder need not get, so recreating it can't reach running sessions and would cut any connection still working. " +
	"Start a new session to get the new address (its up recreates the forwarder)")

// RouteSeam implements island.RouteRefresher. Under Apple container a
// session's firewall allows its forwarders by address and its /etc/hosts maps
// each route host to one, both fixed when the session starts. So the
// refresher here detects a moved upstream and says so, and leaves the
// forwarder for the next session's up to replace.
func (backend) RouteSeam(s *island.Island) (island.RouteSeam, string) {
	// The refresher never recreates here, so a change it sees was another
	// session's up.
	return seam{s}, "another session's up recreated the forwarder. If its address on the island network changed, " +
		"this session can't reach it: start a new session"
}

type seam struct{ s *island.Island }

func (a seam) Current(r island.Route) string {
	c, err := inspectContainer(forwarderName(a.s, r.Host))
	if err != nil || c.Status.State != "running" {
		return ""
	}
	return island.ParseUpLabel(c.Configuration.Labels["island.upstream"])[r.Port]
}

func (seam) Recreate(island.Route, string) error { return errPinned }
