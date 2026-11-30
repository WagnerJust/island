package island

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// AuditExitCode is the exit status of a session that exited 0 but left
// findings. A session that failed keeps its own status (ADR 0006).
const AuditExitCode = 3

// WriteScope is every host path a session started in cwd can write: cwd
// when it is read-write, and each read-write mount's source. cwd "" means
// none.
func (s *Island) WriteScope(cwd string) ([]string, error) {
	var roots []string
	if s.Cwd == "rw" && cwd != "" {
		roots = append(roots, cwd)
	}
	mounts, err := s.ResolveMounts()
	if err != nil {
		return nil, err
	}
	for _, m := range mounts {
		if !m.RO {
			roots = append(roots, m.Src)
		}
	}
	return roots, nil
}

// Audit is one session's: the snapshot from before it started, how to
// tell whether it is still running when its client exits, and the session
// record Finish writes.
type Audit struct {
	before *Snapshot
	// StillRunning, when set, reports whether the session outlived its
	// client, as a detached docker session does. Then the audit is early,
	// and says so.
	StillRunning func() bool
	// Ended, when set, runs once the session's client has returned, before
	// the audit: docker releases the session's use of its forwarders there.
	Ended func()
	// Inherit are files the session's client gets open (ExtraFiles): docker
	// passes its use of the forwarders.
	Inherit []*os.File
	out     io.Writer
	// Record is filled in by StartAudit; a backend whose session ids aren't
	// sessionName's sets Record.Session. Finish completes it and writes it
	// under stateDir, unless stateDir is "".
	Record   Record
	stateDir string
}

// StartAudit snapshots the write scope of a session in cwd ("" for none).
// It refuses when the files the session would write aren't on this
// machine, where the audit runs: a docker engine somewhere else.
func (s *Island) StartAudit(cwd string) (*Audit, error) {
	roots, err := s.WriteScope(cwd)
	if err != nil {
		return nil, err
	}
	engine := s.Engine
	if engine == "" {
		engine = DefaultEngine(s.Isolation)
	}
	if engine == "docker" && len(roots) > 0 {
		if err := localDocker(); err != nil {
			return nil, err
		}
	}
	state, err := s.StateDir()
	if err != nil {
		return nil, err
	}
	// The record is keyed by where island was started, which is cwd unless
	// the backend passed "" for a cwd it doesn't mount.
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	a := &Audit{before: TakeSnapshot(roots), out: os.Stderr, stateDir: state}
	a.Record = Record{Format: RecordFormat, Island: s.Name, Isolation: s.Isolation, Engine: engine,
		Session: sessionName(s), Cwd: dir, Scope: a.before.Roots, Started: time.Now().UTC()}
	return a, nil
}

// Finish audits the scope again and combines the findings with the
// session's exit status: no findings, the status unchanged; findings and a
// failed session, its status; findings and status 0, AuditExitCode. It
// writes the session record before the findings go to stderr, so a dead
// terminal or a closed pipe can't stop the record.
func (a *Audit) Finish(code int) int {
	if a == nil {
		return code
	}
	// The session is over. A hangup now is its terminal going away (a tmux
	// pane closed, say), which is no reason to abandon the audit; SIGTERM
	// and SIGINT still end it.
	signal.Ignore(syscall.SIGHUP)
	if len(a.before.Roots) == 0 {
		a.record(code, code, "skipped", "no write scope: the working directory isn't mounted read-write and no mount is", nil)
		return code
	}
	findings := a.before.Compare(TakeSnapshot(a.before.Roots))
	status := "complete"
	if a.StillRunning != nil && a.StillRunning() {
		status = "early"
		findings = append(findings, Finding{Path: strings.Join(a.before.Roots, ", "),
			What: "the session is still running (detached?), so this audit is not its last word", Kind: "still-running"})
	}
	exit := code
	if len(findings) > 0 && code == 0 {
		exit = AuditExitCode
	}
	a.record(code, exit, status, "", findings)
	if len(findings) == 0 {
		return code
	}
	w := a.out
	fmt.Fprintf(w, "\nisland: audit: %d finding(s): the session left these where the host runs things by itself.\n", len(findings))
	fmt.Fprintln(w, "island: audit: review them before running git, direnv, just, make or an editor here.")
	for _, f := range findings {
		fmt.Fprintf(w, "  %s\n      %s\n", f.Path, f.What)
	}
	if code == 0 {
		fmt.Fprintf(w, "island: audit: the session exited 0; exiting %d for the findings\n", AuditExitCode)
		return AuditExitCode
	}
	fmt.Fprintf(w, "island: audit: the session exited %d; keeping that status\n", code)
	return code
}

// record writes the session record, warning on stderr if it can't.
func (a *Audit) record(code, exit int, status, reason string, findings []Finding) {
	if a.stateDir == "" {
		return
	}
	r := a.Record
	r.Ended, r.SessionExit, r.Exit = time.Now().UTC(), code, exit
	r.Audit = RecordAudit{Status: status, Reason: reason, FindingCount: len(findings), Findings: findings}
	if len(findings) > maxRecordFindings {
		r.Audit.Findings = findings[:maxRecordFindings]
	}
	if err := WriteRecord(a.stateDir, &r); err != nil {
		fmt.Fprintf(a.out, "island: warning: no session record, so `island audit` won't show this session: %v\n", err)
	}
}

// Exec runs argv (path is argv[0] resolved) as the session in the
// foreground, then audits and exits with the combined status. It replaces
// syscall.Exec, which left nothing to audit with. It returns only if the
// session couldn't start.
func (a *Audit) Exec(path string, argv []string) error {
	c := exec.Command(path, argv[1:]...)
	c.Env = os.Environ()
	c.ExtraFiles = a.Inherit
	code, err := RunForeground(c)
	if a.Ended != nil {
		a.Ended()
	}
	if err != nil {
		return err
	}
	os.Exit(a.Finish(code))
	return nil
}

// RunForeground runs c in its own process group. On a terminal that group
// takes the foreground, so ^C and ^Z reach the session and not this process;
// SIGINT, SIGTERM and SIGHUP sent to this process are passed on to the
// group. It returns the exit status, 128+n for a signal.
func RunForeground(c *exec.Cmd) (int, error) {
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
		pgrp := syscall.Getpgrp()
		syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCSPGRP, uintptr(unsafe.Pointer(&pgrp)))
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return 0, err
	}
	if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return c.ProcessState.ExitCode(), nil
}

// localDocker refuses a docker engine that isn't on this machine. Bind
// mounts name the engine's host's paths, so a session there would write
// files this process can't see, and the audit would pass on an untouched
// directory. Only a unix socket (or a Windows named pipe) is taken as local.
func localDocker() error {
	host, from, err := dockerEndpoint(os.Getenv, os.UserHomeDir)
	if err != nil {
		return err
	}
	if host == "" || strings.HasPrefix(host, "unix://") || strings.HasPrefix(host, "npipe://") {
		return nil
	}
	return fmt.Errorf("the docker engine is %s (from %s), not this machine: a session's files would be written there, "+
		"where the session audit can't look. Run island on that machine instead", host, from)
}

// dockerEndpoint is where the docker CLI sends requests, as it decides it:
// $DOCKER_HOST, else the context named by $DOCKER_CONTEXT or by the CLI
// config's currentContext. "" is the default local socket.
func dockerEndpoint(getenv func(string) string, home func() (string, error)) (host, from string, err error) {
	if h := getenv("DOCKER_HOST"); h != "" {
		return h, "$DOCKER_HOST", nil
	}
	cfg := getenv("DOCKER_CONFIG")
	if cfg == "" {
		h, err := home()
		if err != nil {
			return "", "", err
		}
		cfg = filepath.Join(h, ".docker")
	}
	name, from := getenv("DOCKER_CONTEXT"), "$DOCKER_CONTEXT"
	if name == "" {
		from = filepath.Join(cfg, "config.json")
		if b, err := os.ReadFile(from); err == nil {
			var c struct {
				CurrentContext string `json:"currentContext"`
			}
			if err := json.Unmarshal(b, &c); err != nil {
				return "", "", fmt.Errorf("%s: %w", from, err)
			}
			name = c.CurrentContext
		}
	}
	if name == "" || name == "default" {
		return "", "", nil
	}
	sum := sha256.Sum256([]byte(name))
	meta := filepath.Join(cfg, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json")
	b, err := os.ReadFile(meta)
	if err != nil {
		return "", "", fmt.Errorf("docker context %q (from %s): %w", name, from, err)
	}
	var m struct {
		Endpoints map[string]struct {
			Host string `json:"Host"`
		} `json:"Endpoints"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", "", fmt.Errorf("%s: %w", meta, err)
	}
	return m.Endpoints["docker"].Host, "docker context " + name, nil
}
