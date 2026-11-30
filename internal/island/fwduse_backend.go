package island

// The pieces of forwarder lifetime (ADR 0013) a backend with its own
// forwarders uses: Apple container (ADR 0014). It claims with
// ClaimForwardersWith and reaps with Reap; what differs is only how it
// lists its forwarders and its session and check containers.

// LiveUses lists the uses whose holder is alive, removing dead ones'
// files. The caller holds LockForwarders. A use this process holds shows
// as live.
func (s *Island) LiveUses() ([]string, error) {
	dir, err := s.useDir()
	if err != nil {
		return nil, err
	}
	return liveUses(dir)
}

// UseHeld reports whether the use id is held, without the lock and
// without removing it; true when it can't tell.
func (s *Island) UseHeld(id string) bool { return s.useHeld(id) }

// StateLabel is this state dir as forwarders are labelled with it.
func (s *Island) StateLabel() string { return s.stateLabel() }

// ForwarderUsers is what a reap consults.
type ForwarderUsers = fwdUsers

// ReapDecision is the reap's rule: true when nothing uses the forwarders.
// err is the lookup's failure, which keeps them.
func ReapDecision(u ForwarderUsers, err error) (bool, string) { return reapDecision(u, err) }

// OwnedForwarder is a forwarder and its island.state label.
type OwnedForwarder = ownedForwarder

// AbandonedAfter is how old a session or check container that has not
// started must be before it no longer counts as starting.
const AbandonedAfter = abandonedAfter

// ReapOps are a backend's reap effects; State is StateLabel.
type ReapOps struct {
	Lock       func() (func(), error)
	Users      func() (ForwarderUsers, error)
	Forwarders func() ([]OwnedForwarder, error)
	Remove     func(name string)
	State      string
}

// Reap removes, under Lock and only if nothing uses them, the forwarders
// this state dir made, and says what it did or why not.
func Reap(o ReapOps) ([]string, string) {
	return reap(reapOps{lock: o.Lock, users: o.Users, forwarders: o.Forwarders, remove: o.Remove, state: o.State})
}
