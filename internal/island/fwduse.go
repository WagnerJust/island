package island

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Forwarder lifetime on docker (ADR 0013).
//
// A forwarder is the one way out of an island's internal network, so it
// runs only while something uses it: a session or a check. Each user holds
// a use: a file in <state dir>/uses that it keeps an exclusive flock on
// for as long as it runs. The kernel drops the flock when the last
// descriptor of it is closed, however its holders die, so a held use is a
// live user and a file whose lock can be taken was left by a dead one. A
// session hands its descriptor to its docker client too, so the use lasts
// until both are gone.
//
// A use is taken in the same LockForwarders section as the up that makes
// the forwarders, before that lock is released; the reap decides under
// that lock too. So a reap either runs before a starter's up, which then
// recreates what it removed, or after the starter's use is visible.
//
// Forwarders are created with --restart no, so they never come back by
// themselves after a reboot or a daemon restart.

// useDir holds the uses of the island's forwarders.
func (s *Island) useDir() (string, error) {
	dir, err := s.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "uses"), nil
}

// holdUse takes the use id in dir and returns its open, locked file and
// its release. The caller holds LockForwarders. Go opens the file
// close-on-exec, so a child gets it only when handed it (ExtraFiles): the
// refresher, the sidecar's watcher and recordStart's shell never hold it.
func holdUse(dir, id string) (*os.File, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	p := filepath.Join(dir, id)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, err
	}
	if err := flockNB(f); err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("%s is held by another process: %w", p, err)
	}
	f.Truncate(0)
	fmt.Fprintf(f, "pid %d since %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	done := false
	return f, func() {
		if done {
			return
		}
		done = true
		os.Remove(p)
		f.Close()
	}, nil
}

func flockNB(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EINTR {
			return err
		}
	}
}

// liveUses lists the uses whose holder is alive, and removes the files of
// those that died. The caller holds LockForwarders, under which uses are
// only ever created, so a file found unlocked can't be one being taken.
// A use this process holds itself shows as live: flock locks belong to the
// open file, not the process.
func liveUses(dir string) ([]string, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var live []string
	for _, e := range es {
		if !e.Type().IsRegular() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		held, err := probeUse(p, true)
		if err != nil {
			return nil, err
		}
		if held {
			live = append(live, e.Name())
		}
	}
	sort.Strings(live)
	return live, nil
}

// probeUse reports whether the use file at p is held, removing it when it
// isn't and remove is set. A file that is gone isn't held.
func probeUse(p string, remove bool) (bool, error) {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	switch err := flockNB(f); {
	case err == nil:
		if remove {
			os.Remove(p) // its holders died without releasing it
		}
		return false, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return true, nil
	default:
		return false, err
	}
}

// fwdUsers is what a reap consults: who holds a use, and which session or
// check containers are live. The containers are there for users that hold
// no use: sessions started by hand from `island args` output, and
// sessions and checks of an island binary older than uses.
type fwdUsers struct {
	Uses, Containers []string
}

// reapDecision is the reap's rule: forwarders go only when nothing uses
// them. err is either lookup's failure, which keeps them: a reap that
// can't see the users must not guess there are none.
func reapDecision(u fwdUsers, err error) (reap bool, why string) {
	switch {
	case err != nil:
		return false, "kept: can't tell who uses them: " + err.Error()
	case len(u.Uses) > 0:
		return false, "kept: in use by " + strings.Join(u.Uses, ", ")
	case len(u.Containers) > 0:
		// A live session or check container whose use isn't held here:
		// one whose client died with this binary's use gone (a VM or a
		// sidecar-less session runs on), one run from `island args`, an
		// older binary's, or another state dir's.
		return false, "kept: session or check containers are live with no use held here: " + strings.Join(u.Containers, ", ")
	}
	return true, "removed: nothing else uses them"
}

// ownedForwarder is a forwarder and the state dir that made it (its
// island.state label; "" for one made before the label).
type ownedForwarder struct{ Name, State string }

// reapOps are the reap's effects, so its sequence is testable without
// docker.
type reapOps struct {
	lock       func() (func(), error)
	users      func() (fwdUsers, error)
	forwarders func() ([]ownedForwarder, error)
	remove     func(name string)
	// state is this state dir, as forwarders are labelled with it.
	state string
}

// reap removes, under the lock and only if nothing uses them, the
// forwarders this state dir made. One made under another state dir (sudo,
// another $XDG_STATE_HOME, another user) is kept: that dir's users are
// invisible here, and its own reap removes it. An unlabelled one, made
// before the label, is taken as this dir's. It returns what it removed and
// why. Without the lock it removes nothing.
func reap(ops reapOps) ([]string, string) {
	unlock, err := ops.lock()
	if err != nil {
		return nil, "kept: no lock: " + err.Error()
	}
	defer unlock()
	ok, why := reapDecision(ops.users())
	if !ok {
		return nil, why
	}
	fwds, err := ops.forwarders()
	if err != nil {
		return nil, "kept: listing forwarders: " + err.Error()
	}
	var removed, foreign []string
	for _, f := range fwds {
		if f.State != "" && f.State != ops.state {
			foreign = append(foreign, f.Name+" (made under "+f.State+")")
			continue
		}
		ops.remove(f.Name)
		removed = append(removed, f.Name)
	}
	if len(foreign) > 0 {
		why += "; kept " + strings.Join(foreign, ", ") + ": another state dir's users can't be seen from here"
	}
	return removed, why
}

// abandonedAfter is how old a container still in "created" must be before
// a reap stops counting it. `docker run` creates and starts in two
// requests, so a session's container is "created" for the length of one
// start request. One that stays so has lost its client (killed between the
// two) and will never start: --rm acts only on exit, so docker never
// removes it. Two minutes is the bound sweepSidecars already puts on a
// session that hasn't started; a start (a krun VM's included) that takes
// longer has failed.
const abandonedAfter = 2 * time.Minute

// liveContainers reads "name\tstate\trole\tcreated" lines (docker ps,
// CreatedAt) and keeps the session and check containers that are not over:
// any state but exited, dead and removing, and "created" only while
// younger than abandonedAfter.
func liveContainers(out string, now time.Time) []string {
	var live []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(l), "\t")
		if len(f) < 4 || f[0] == "" || f[2] != "session" && f[2] != "check" {
			continue
		}
		t, _ := time.Parse("2006-01-02 15:04:05 -0700 MST", f[3])
		if containerLive(f[1], t, now) {
			live = append(live, f[0])
		}
	}
	return live
}

// containerLive is the rule for one container: its state, and when it was
// created (zero when unknown, which counts as young).
func containerLive(state string, created, now time.Time) bool {
	switch state {
	case "exited", "dead", "removing":
		return false
	case "created":
		return created.IsZero() || now.Sub(created) < abandonedAfter
	}
	return true
}

// forwarderUsers lists the island's live uses and its live session and
// check containers. Check containers are counted for an older binary's
// check, which holds no use; this binary's checks hold one.
func (s *Island) forwarderUsers() (fwdUsers, error) {
	var u fwdUsers
	dir, err := s.useDir()
	if err != nil {
		return u, err
	}
	if u.Uses, err = liveUses(dir); err != nil {
		return u, err
	}
	out, err := docker("ps", "-a", "--filter", "label=island="+s.Name, "--format",
		`{{.Names}}	{{.State}}	{{.Label "island.role"}}	{{.CreatedAt}}`)
	if err != nil {
		return u, err
	}
	u.Containers = liveContainers(out, time.Now())
	return u, nil
}

// stateLabel is this state dir as forwarders are labelled with it
// (island.state): its real path, so two spellings of one directory match.
func (s *Island) stateLabel() string {
	dir, err := s.StateDir()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return filepath.Clean(dir)
}

// ownedForwarders lists the island's forwarders with their makers.
func (s *Island) ownedForwarders() ([]ownedForwarder, error) {
	out, err := docker("ps", "-a", "--filter", "label=island="+s.Name, "--filter", "label=island.role=forwarder",
		"--format", `{{.Names}}	{{.Label "island.state"}}`)
	if err != nil || out == "" {
		return nil, err
	}
	var fs []ownedForwarder
	for _, l := range strings.Split(out, "\n") {
		name, state, _ := strings.Cut(l, "\t")
		if name != "" {
			fs = append(fs, ownedForwarder{name, state})
		}
	}
	return fs, nil
}

// ReapForwarders removes the island's forwarders if nothing uses them, and
// says what it did (or why not) in the returned text. The network stays:
// it holds nothing open, and the next up reuses it.
func (s *Island) ReapForwarders() ([]string, string) {
	return reap(reapOps{
		lock:       s.LockForwarders,
		users:      s.forwarderUsers,
		forwarders: s.ownedForwarders,
		remove:     func(n string) { s.removeForwarder(n, Route{}) },
		state:      s.stateLabel(),
	})
}

// Claim is a session's or check's hold on the island's forwarders.
type Claim struct {
	file    *os.File
	release func()
	reap    func() string
}

// File is the use's open file. A session hands it to its docker client,
// so that the use outlives this process for as long as the client runs.
func (c *Claim) File() *os.File { return c.file }

// End releases the use and reaps, and says what the reap did. Later calls
// do nothing and say nothing.
func (c *Claim) End() string {
	if c == nil || c.release == nil {
		return ""
	}
	c.release()
	c.release = nil
	return c.reap()
}

// ClaimForwarders is up for a session or check named id: it brings the
// island up and holds a use of its forwarders, both under one
// LockForwarders section, so no reap can fall between the forwarders being
// made and the use that keeps them. The caller calls End once the session
// or check is over.
//
// It refuses when the lock or the use can't be had. Another process may
// still be able to take both (another user's, root's), and then reap under
// this one, so running unprotected would mean a session that can lose its
// only way out mid-start.
func (s *Island) ClaimForwarders(id string) (*Claim, error) {
	return s.ClaimForwardersWith(id, s.Up, func() string { _, why := s.ReapForwarders(); return why })
}

// ClaimForwardersWith is ClaimForwarders for an engine whose up and reap
// are its own (Apple container): up runs under the lock, with the use held,
// and reap runs at End or when up fails.
func (s *Island) ClaimForwardersWith(id string, up func() error, reap func() string) (*Claim, error) {
	dir, err := s.useDir()
	if err != nil {
		return nil, fmt.Errorf("can't hold island %s's forwarders: %w", s.Name, err)
	}
	unlock, err := s.LockForwarders()
	if err != nil {
		return nil, fmt.Errorf("can't take the forwarders lock in %s: %w; not starting, because without it another session's end could remove the forwarders under this one", filepath.Dir(dir), err)
	}
	defer unlock()
	f, release, err := holdUse(dir, id)
	if err != nil {
		return nil, fmt.Errorf("can't hold a use of the forwarders at %s: %w; not starting, because without it another session's end could remove them under this one", filepath.Join(dir, id), err)
	}
	c := &Claim{file: f, release: release, reap: reap}
	if err := up(); err != nil {
		// Up may have made some forwarders before it failed.
		c.End()
		return nil, err
	}
	return c, nil
}

// useHeld reports whether the use id is held, without removing it: for a
// refresher, which waits without the lock.
func (s *Island) useHeld(id string) bool {
	dir, err := s.useDir()
	if err != nil {
		return false
	}
	held, err := probeUse(filepath.Join(dir, id), false)
	return held || err != nil
}

// checkName names a check's sidecar, its use and its refresher.
func checkName(s *Island) string { return fmt.Sprintf("island-%s-check-%d", s.Name, os.Getpid()) }

// restartPolicyNo is the restart policy of every forwarder.
const restartPolicyNo = "no"

// needsRestartFix says whether a running forwarder kept by up carries a
// restart policy other than "no": made by an older binary, with
// unless-stopped, which dockerd would start again at every boot. An empty
// name is how older daemons report no policy.
func needsRestartFix(policy string) bool { return policy != restartPolicyNo && policy != "" }

// keptForwarder is what up does to a forwarder it keeps. Its restart policy
// becomes "no" in place: docker update changes the policy of a running
// container without restarting it, so sessions using it keep their
// connections. And one made under another state dir is reported, because
// this state dir's reaps leave it alone and its maker's may remove it
// under this one's sessions while they start (ADR 0013).
func (s *Island) keptForwarder(name string) {
	out, err := docker("inspect", "--format", `{{.HostConfig.RestartPolicy.Name}}	{{index .Config.Labels "island.state"}}`, name)
	if err != nil {
		return
	}
	policy, state, _ := strings.Cut(out, "\t")
	if needsRestartFix(policy) {
		if _, err := docker("update", "--restart", restartPolicyNo, name); err != nil {
			fmt.Fprintf(os.Stderr, "island: warning: forwarder %s restarts at boot (%s), and changing that failed: %v\n", name, policy, err)
		}
	}
	if own := s.stateLabel(); state != "" && state != own {
		fmt.Fprintf(os.Stderr, "island: warning: forwarder %s was made under another state dir (%s, here %s): "+
			"its sessions can't see this one's, so the end of its last session can remove it while one starting here still needs it. "+
			"Run every session of an island with the same $XDG_STATE_HOME and $HOME, and not under sudo\n", name, state, own)
	}
}
