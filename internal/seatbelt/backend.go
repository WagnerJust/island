// Package seatbelt runs an island's command natively on macOS, under a
// Seatbelt (sandbox-exec) profile, with no image and no VM.
//
// It keeps ADR 0002's boundary by other means. Writes are denied except to
// the working directory, the read-write mounts and a per-session temp dir.
// Reads are denied under the home directory and the other places private
// files live, except for those paths and the read-only mounts. The network is
// denied except for one port on localhost, where an in-process proxy accepts
// only the routes. Seatbelt can't filter by remote host, only `*` or
// `localhost`, so the proxy is what makes the allowlist per host.
package seatbelt

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

func init() {
	island.Register("seatbelt", "seatbelt", backend{})
}

type backend struct{}

// debugOut is where the proxy logs each request: stderr when
// $ISLAND_DEBUG is set, else nowhere, since a session usually owns the
// terminal.
func debugOut() io.Writer {
	if os.Getenv("ISLAND_DEBUG") != "" {
		return os.Stderr
	}
	return nil
}

// Build has no image to build. It checks what a session needs from the host:
// sandbox-exec, the command on the host PATH, and mounts it can honour.
func (backend) Build(s *island.Island, extra []string) error {
	if len(extra) > 0 {
		return fmt.Errorf("seatbelt has no image, so build takes no extra arguments (got %s)", strings.Join(extra, " "))
	}
	if _, err := os.Stat(SandboxExec); err != nil {
		return fmt.Errorf("%s: %w (seatbelt isolation needs macOS)", SandboxExec, err)
	}
	cwd, err := buildCwd(s)
	if err != nil {
		return err
	}
	l, err := plan(s, s.Command, cwd)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "  seatbelt: no image; %s runs as %s on the host\n", s.Command[0], l.command[0])
	if t, err := island.LoadTools(s.Dir); err == nil && (len(t.Tools) > 0 || len(island.Skills(s.Dir)) > 0) {
		fmt.Fprintln(os.Stderr, "  seatbelt: tools.json and skills/ go into images, so a seatbelt session doesn't get them; it uses the Mac's own programs")
	}
	return nil
}

// buildCwd is a directory that passes SafeCwd, so Build can check the rest
// of the plan from anywhere, including the home directory.
func buildCwd(s *island.Island) (string, error) {
	if s.Cwd == "none" {
		return "", nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if island.SafeCwd(cwd) != nil {
		return s.Dir, nil
	}
	return cwd, nil
}

// Up has nothing to create: each session starts its own proxy and stops it
// when it ends, so sessions never share network state.
func (backend) Up(s *island.Island) error {
	fmt.Fprintln(os.Stderr, "  seatbelt: nothing to bring up; each session starts its own proxy")
	return nil
}

// Down has nothing to remove, for the same reason.
func (backend) Down(s *island.Island) error {
	fmt.Fprintln(os.Stderr, "  seatbelt: nothing to take down; proxies end with their sessions")
	return nil
}

// Args is the command Run would execute: env -i with the session's
// environment, then sandbox-exec. The proxy port and session dir exist only
// while a session runs, so they appear as placeholders.
func (backend) Args(s *island.Island, cmd []string, cwd string) ([]string, error) {
	l, err := plan(s, cmd, cwd)
	if err != nil {
		return nil, err
	}
	const dir = "$TMPDIR/island-" + "<session>"
	ss := &session{layout: l, dir: dir, profile: dir + "/profile.sb"}
	a := []string{"env", "-i"}
	a = append(a, argsEnv(s, l.cwd, dir, "http://127.0.0.1:<port>")...)
	return append(a, ss.argv(l.command)...), nil
}

// Run starts the proxy, runs the command under the profile with the terminal
// inherited, and exits with the command's status once it has cleaned up and
// audited the write scope (ADR 0006).
//
// While it runs, the session has a record under StateRoot()/seatbelt for
// `island ps`, and its proxy decisions and denied network attempts go to
// a log file under StateRoot()/logs/<island> for `island logs`.
func (backend) Run(s *island.Island, cmd []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	pid, started := os.Getpid(), time.Now()
	clog, err := openLog(s.Name, pid, started)
	if err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: not recording connections: %v\n", err)
	}
	tag := sessionTag(s.Name, pid, started)
	audit, err := s.StartAudit(cwd)
	if err != nil {
		clog.Close()
		return err
	}
	audit.Record.Session = strconv.Itoa(pid) // the id ps shows
	ss, err := start(s, cmd, cwd, debugOut(), clog.add, tag)
	if err != nil {
		clog.Close()
		return err
	}
	rec, err := register(record{Island: s.Name, PID: pid, Cwd: cwd, Started: started, Log: clog.Path()})
	if err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: this session won't show in ps: %v\n", err)
	}
	var tp *tap
	if clog != nil {
		if tp, err = startTap(tag, ss.profile, clog.add); err != nil {
			fmt.Fprintf(os.Stderr, "island: warning: direct blocked attempts won't be logged: %v\n", err)
		}
	}
	for _, l := range island.UnmountedLinks(mountsOf(s), ss.cwd) {
		fmt.Fprintf(os.Stderr, "island: warning: %s points outside every mount; the session can't read it\n", l)
	}
	stopRefresh := refreshRoutes(ss.proxy, s.Routes)
	code, err := runForeground(ss.execCmd(ss.command...))
	// From here a hangup is the terminal going away, not a reason to skip
	// the cleanup, the audit and its record.
	signal.Ignore(syscall.SIGHUP)
	stopRefresh()
	tp.Close()
	refused := ss.proxy.Refused()
	ss.Close()
	if rec != "" {
		os.Remove(rec)
	}
	if dropped := clog.Close(); dropped > 0 {
		fmt.Fprintf(os.Stderr, "island: %s is full; %d later events weren't recorded\n", clog.Path(), dropped)
	}
	if len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "island: the proxy refused: %s\n", strings.Join(refused, ", "))
	}
	if err != nil {
		return err
	}
	os.Exit(audit.Finish(code))
	return nil
}

func mountsOf(s *island.Island) []island.ResolvedMount {
	m, _ := s.ResolveMounts()
	return m
}

// runForeground runs c in its own process group. On a terminal that group
// takes the foreground, so ^C and ^Z reach the command and not this process;
// SIGINT, SIGTERM and SIGHUP sent to this process are passed on to the group.
// It returns the command's exit status, 128+n for a signal.
func runForeground(c *exec.Cmd) (int, error) {
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	tty := isTerminal(os.Stdin.Fd())
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if tty {
		c.SysProcAttr.Foreground = true
		c.SysProcAttr.Ctty = 0
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if tty {
		// Taking the terminal back afterwards is a tcsetpgrp from the
		// background, which would stop this process without this.
		signal.Ignore(syscall.SIGTTOU)
	}
	if err := c.Start(); err != nil {
		return 0, err
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigs:
				syscall.Kill(-c.Process.Pid, sig.(syscall.Signal))
			case <-done:
				return
			}
		}
	}()
	err := c.Wait()
	close(done)
	if tty {
		reclaimTerminal(0)
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return 0, err
	}
	ws, ok := c.ProcessState.Sys().(syscall.WaitStatus)
	if ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return c.ProcessState.ExitCode(), nil
}
