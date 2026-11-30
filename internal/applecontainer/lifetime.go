package applecontainer

import (
	"os"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Forwarder lifetime (ADR 0014, on docker's ADR 0013).
//
// A forwarder runs only while a session or check of its island does. Each
// claims with island.ClaimForwardersWith: a use taken under LockForwarders
// in the same section as the up that makes the forwarders and the read of
// their addresses, which the session's firewall and /etc/hosts then pin
// for its whole life. The use's file is also handed to the `container`
// client, so the use lasts while either this process or the client lives.
// A reap (island.Reap), under the same lock, removes the forwarders when
// no use is held and no session or check container is live.
//
// What may change a forwarder's address under a session is therefore what
// must see it: a reap, and up's recreation of a correct forwarder when idle
// (its log past the bound, or one that doesn't log). Both decide from
// users, under the lock.

// labelUse names the use a session or check container belongs to, so the
// refresher of that use can wait for it.
const labelUse = "island.use"

// labelState is the state dir whose sessions made a forwarder
// (island.StateLabel), as docker's forwarders carry it.
const labelState = "island.state"

// liveUser reports whether c is a session or check container that uses the
// forwarders: anything not stopped, or stopped but created less than
// island.AbandonedAfter ago. container lists a container as stopped from
// its creation until its VM is up (about a second here), and a client
// killed in that time can leave it to start anyway: seen on 1.7.1, stopped
// when its client died and running 0.1 s later. One stopped for longer
// never started, or has ended, and holds nothing. A creation date that
// doesn't parse counts as young.
func liveUser(c containerInfo, now time.Time) bool {
	switch c.Configuration.Labels["island.role"] {
	case "session", "check":
	default:
		return false
	}
	if c.Status.State != "stopped" {
		return true
	}
	t, err := time.Parse(time.RFC3339, c.Configuration.CreationDate)
	return err != nil || now.Sub(t) < island.AbandonedAfter
}

// users lists the island's live uses other than self's, and its live
// session and check containers. The caller holds LockForwarders.
func users(s *island.Island, self string) (island.ForwarderUsers, error) {
	var u island.ForwarderUsers
	uses, err := s.LiveUses()
	if err != nil {
		return u, err
	}
	for _, id := range uses {
		if id != self {
			u.Uses = append(u.Uses, id)
		}
	}
	cs, err := listContainers(s.Name, "")
	if err != nil {
		return u, err
	}
	now := time.Now()
	for _, c := range cs {
		if liveUser(c, now) {
			u.Containers = append(u.Containers, c.Configuration.ID)
		}
	}
	return u, nil
}

// ownForwarder reports whether this state dir may idly recreate c: it made
// c, or c predates the label. The reap applies the same rule.
func ownForwarder(c containerInfo, state string) bool {
	l := c.Configuration.Labels[labelState]
	return l == "" || l == state
}

// reapForwarders removes the island's forwarders, archiving their logs, if
// nothing uses them. Forwarders another state dir made are left. The
// network stays: it holds nothing open, and the next up reuses it.
func reapForwarders(s *island.Island) ([]string, string) {
	return island.Reap(island.ReapOps{
		Lock:  s.LockForwarders,
		Users: func() (island.ForwarderUsers, error) { return users(s, "") },
		Forwarders: func() ([]island.OwnedForwarder, error) {
			cs, err := listContainers(s.Name, "forwarder")
			var out []island.OwnedForwarder
			for _, c := range cs {
				out = append(out, island.OwnedForwarder{Name: c.Configuration.ID, State: c.Configuration.Labels[labelState]})
			}
			return out, err
		},
		Remove: func(n string) { removeForwarder(s, n) },
		State:  s.StateLabel(),
	})
}

// claimed is what a session or check gets from claim.
type claimed struct {
	// fwds are the forwarders' addresses, read under the claim's lock: what
	// the session's firewall and /etc/hosts pin.
	fwds []Forwarder
	// file is the use's, for the container client (exec.Cmd.ExtraFiles).
	file *os.File
	// end releases the use and reaps, saying what the reap did. Call it
	// once the client has returned; further calls do nothing.
	end func() string
}

// claim brings the island up for a session or check named id and holds a
// use of its forwarders, in one LockForwarders section that also reads the
// addresses the session will pin. Like docker's, it refuses without the
// lock or the use.
func claim(s *island.Island, id string) (*claimed, error) {
	var fwds []Forwarder
	c, err := s.ClaimForwardersWith(id, func() error {
		idle, why := island.ReapDecision(users(s, id))
		if err := up(s, idle, why); err != nil {
			return err
		}
		var err error
		fwds, err = forwarders(s)
		return err
	}, func() string { _, why := reapForwarders(s); return why })
	if err != nil {
		return nil, err
	}
	return &claimed{fwds: fwds, file: c.File(), end: c.End}, nil
}

// upAlone is `island up`: no use is held, so what it makes stays until
// the next reap (a session or check of the island ending) or down.
func upAlone(s *island.Island) error {
	unlock, err := s.LockForwarders()
	if err != nil {
		return err
	}
	defer unlock()
	idle, why := island.ReapDecision(users(s, ""))
	return up(s, idle, why)
}

// InUse implements island.ForwarderReaper: the refresher for use id waits
// while the use is held (by the session's client, which outlives a killed
// island process) or a container of that use is live (a VM outlives its
// client: seen on 1.7.1 after a kill -9 of `container run`). When container
// can't be asked, it says yes, as docker's does: a leak, never a removal.
func (backend) InUse(s *island.Island, id string) bool {
	if s.UseHeld(id) {
		return true
	}
	cs, err := listContainers(s.Name, "")
	if err != nil {
		return true
	}
	now := time.Now()
	for _, c := range cs {
		if c.Configuration.Labels[labelUse] == id && liveUser(c, now) {
			return true
		}
	}
	return false
}

// ReapForwarders implements island.ForwarderReaper.
func (backend) ReapForwarders(s *island.Island) { reapForwarders(s) }
