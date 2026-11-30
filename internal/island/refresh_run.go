package island

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Where a refresher runs.
//
// There is no daemon. A docker or Apple container session's `island`
// process waits on the engine's CLI and then audits (ADR 0006), but it can
// be killed, and then nothing it would have done after the CLI runs.
// Instead, just before the CLI starts, the session starts a
// detached copy of this binary (RefreshCommand), in its own session, that
// watches the session's pid and refreshes the routes until it exits. One
// refresher per session, so the forwarders are refreshed exactly while some
// session uses them. A check starts one too, and once its starter is gone,
// its use is free (its engine client holds it too) and its container is
// over, a refresher reaps the forwarders (ADR 0013, ADR 0014). A seatbelt session's proxy lives in its own
// long-lived process and refreshes in-process.

// RefreshCommand is the hidden command a session's refresher runs as.
const RefreshCommand = "__refresh-routes"

// RouteRefresher is what a backend implements to have its forwarders'
// upstreams refreshed while a session runs. effect describes what a
// recreation does to connections already open, for the report.
type RouteRefresher interface {
	RouteSeam(s *Island) (seam RouteSeam, effect string)
}

// StartRefresher starts the detached refresher for a session this process
// is about to run. It watches this process's pid, which lives until the
// session has ended and been audited. A refresher that can't start is a warning, not a
// reason to refuse the session: the forwarders are as correct as up made
// them, which is all a session had before.
func (s *Island) StartRefresher(session string) {
	if len(s.Routes) == 0 {
		return
	}
	exe, err := os.Executable()
	if err == nil {
		cmd := exec.Command(exe, RefreshCommand, s.Dir, s.Isolation, strconv.Itoa(os.Getpid()), session)
		// Stdin and stdout are /dev/null. Stderr stays the terminal's, so
		// a recreation is said where the user is looking. Its own session,
		// so ^C at the terminal doesn't reach it.
		cmd.Stderr = refresherStderr(os.Stderr)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = cmd.Start(); err == nil {
			cmd.Process.Release()
			return
		}
	}
	fmt.Fprintf(os.Stderr, "island: warning: route upstreams won't be refreshed during this session: %v\n", err)
}

// RefreshMain is RefreshCommand: dir isolation pid session.
func RefreshMain(args []string) error {
	if len(args) != 4 {
		return fmt.Errorf("%s: want dir isolation pid session", RefreshCommand)
	}
	pid, err := strconv.Atoi(args[2])
	if err != nil {
		return fmt.Errorf("%s: pid %q: %w", RefreshCommand, args[2], err)
	}
	s, err := LoadWith(args[0], LoadOptions{Isolation: args[1]})
	if err != nil {
		return err
	}
	b, err := s.Backend()
	if err != nil {
		return err
	}
	rr, ok := b.(RouteRefresher)
	if !ok {
		return nil
	}
	seam, effect := rr.RouteSeam(s)
	f := &Refresher{
		Routes: s.Routes, Seam: seam, Lookup: lookupHost,
		Lock: s.LockForwarders, Say: s.sayer(args[3]), Effect: effect,
	}
	reaper, reaps := b.(ForwarderReaper)
	done := make(chan struct{})
	go func() {
		for alive(pid) || reaps && reaper.InUse(s, args[3]) {
			time.Sleep(refreshPoll)
		}
		close(done)
	}()
	t := time.NewTicker(RefreshEvery)
	f.Run(t.C, done)
	t.Stop()
	if reaps {
		reaper.ReapForwarders(s)
	}
	return nil
}

// ForwarderReaper is a backend whose forwarders are removed once nothing
// uses them (ADR 0013). A refresher outlives the process that started it,
// so after that process is gone, however it went, the refresher reaps:
// a session killed with its pane, or a check stopped with ^C, has no other
// chance to.
type ForwarderReaper interface {
	// InUse reports whether the session or check named session may still
	// use the forwarders after its starter died: its use is still held (a
	// docker client creating the session holds it), or its container is
	// live (until the sidecar's watcher stops it, or for good without a
	// sidecar). When it can't tell, it says yes, and the refresher waits.
	InUse(s *Island, session string) bool
	// ReapForwarders removes the forwarders if nothing uses them.
	ReapForwarders(s *Island)
}

// refreshPoll is how often a refresher looks whether its session is over.
var refreshPoll = 2 * time.Second

// refresherStderr is what a refresher's stderr is, given its starter's: the
// same terminal or file, or nil (/dev/null) for anything else. A pipe would
// outlive the starter in the refresher, and a caller that reads to EOF,
// like out=$(island check x 2>&1), would wait for the refresher, which
// for a session lasts as long as the session's container. What it says is
// also in <state dir>/sessions/<session>.routes (sayer).
func refresherStderr(f *os.File) *os.File {
	if f == nil {
		return nil
	}
	if isTerminal(f.Fd()) {
		return f
	}
	if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
		return f
	}
	return nil
}

// alive reports whether pid is still running. A zombie is not: kill(pid, 0)
// succeeds for one, and its parent may be waiting to reap it until the
// refresher lets go of a pipe the two share.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || err == syscall.EPERM) && !zombie(pid)
}

// procState is the state field of a /proc/<pid>/stat line, or 0. The
// command name before it is in parentheses and may hold spaces and
// parentheses itself, so the state is what follows the last ")".
func procState(stat string) byte {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 || i+2 >= len(stat) || stat[i+1] != ' ' {
		return 0
	}
	return stat[i+2]
}

// sayer reports to stderr, which is the session's terminal, and to
// <state dir>/sessions/<session>.routes, which is pruned with the session
// records. The terminal may be in raw mode, so lines end in \r\n.
func (s *Island) sayer(session string) func(string) {
	return func(msg string) {
		fmt.Fprintf(os.Stderr, "\r\nisland: %s\r\n", msg)
		dir, err := s.StateDir()
		if err != nil {
			return
		}
		dir = filepath.Join(dir, "sessions")
		if os.MkdirAll(dir, 0o700) != nil {
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, session+".routes"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), msg)
	}
}
