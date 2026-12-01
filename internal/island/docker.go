package island

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ForwarderImage runs every forwarder and every probe. Pinned by digest, not
// just tag, because a forwarder is part of the boundary: a tag can be
// repointed upstream, a digest cannot. `alpine/` on Docker Hub is a community
// org, not the Alpine Linux project, which is one more reason not to follow
// its tags. The digest is the multi-arch index, so it resolves on arm64 (Apple
// silicon) and amd64 alike. To bump it: `docker buildx imagetools
// inspect alpine/socat:<tag>` and copy the top-level Digest.
const ForwarderImage = "alpine/socat:1.8.0.3@sha256:beb4a68d9e4fe6b0f21ea774a0fde6c31f580dde6368939ed70100c5385b015e"

func docker(args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("docker %s: %s", args[0], msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// dockerStream runs docker with output passed straight through, for builds.
func dockerStream(args ...string) error {
	cmd := exec.Command("docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// Build builds the island image from its directory, with its tools.json
// and skills/ added (PrepareBuild). krun sessions use the same image.
//
// An island for another machine (ADR 0011) builds for that machine's
// architecture: BuildArgs adds its --platform.
//
// A definition with no Dockerfile builds nothing: it runs another's image
// (BorrowedBuild).
func (s *Island) Build(extra []string) error {
	if !s.HasDockerfile() {
		owners, err := s.Owners()
		if err != nil {
			return err
		}
		_, inspectErr := docker("image", "inspect", s.Image)
		msg, err := s.BorrowedBuild(extra, owners, inspectErr == nil, "")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "island: "+msg)
		return nil
	}
	extra, arch, err := s.BuildArgs(extra)
	if err != nil {
		return err
	}
	df, cleanup, err := PrepareBuild(s.Dir, arch)
	if err != nil {
		return err
	}
	defer cleanup()
	labels, err := s.ImageLabelArgs()
	if err != nil {
		return err
	}
	args := append([]string{"build", "-t", s.Image}, labels...)
	if df != "" {
		args = append(args, "-f", df)
	}
	return dockerStream(append(append(args, extra...), s.Dir)...)
}

var unsafeChars = regexp.MustCompile(`[^a-z0-9]+`)

func (s *Island) forwarderName(r Route) string {
	return fmt.Sprintf("island-%s-fwd-%s-%d", s.Name, strings.Trim(unsafeChars.ReplaceAllString(strings.ToLower(r.Host), "-"), "-"), r.Port)
}

// Upstream resolves a route's host on the host machine, where MagicDNS works.
//
// The forwarder cannot resolve it itself: it carries the host name as an alias
// on the island network, so a lookup from inside it would answer with its own
// address and socat would connect to itself.
//
// Loopback answers are discarded. Inside the forwarder, loopback is the
// forwarder itself, so connections would go nowhere. NixOS, for one, maps the
// machine's own host name to 127.0.0.2.
func Upstream(r Route) (string, error) {
	addrs, err := upstreamAddrs(r, lookupHost)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(addrs[0], strconv.Itoa(r.UpstreamPort())), nil
}

// Up creates the island network and one forwarder per route, and removes
// forwarders for routes no longer configured.
//
// It is idempotent and leaves a correct forwarder running, so a second session
// starting does not cut the first one's connections. A forwarder is replaced
// when its upstream address is no longer among the answers (its connections
// fail anyway; see Decide), or
// when it predates connection logging, but that only while none of the
// island's sessions are running. A kept forwarder that would restart at
// boot, as an older binary made them, is switched to --restart no in place,
// and one made under another state dir is warned about (keptForwarder).
//
// Up holds no use of what it makes: a session or check calls it through
// ClaimForwarders, and forwarders from `island up` alone stay until the next
// reap (ADR 0013).
func (s *Island) Up() error {
	if unlock, err := s.LockForwarders(); err == nil {
		defer unlock()
	}
	nw := s.Network()
	if _, err := docker("network", "inspect", nw); err != nil {
		if _, err := docker("network", "create", "--internal", "--label", "island="+s.Name, nw); err != nil {
			return err
		}
	}
	s.PruneState()
	s.sweepSidecars(time.Now())
	sessions, err := s.containers("session")
	if err != nil {
		return err
	}

	want := map[string]bool{}
	for _, r := range s.Routes {
		if r.IsHTTP() {
			continue // upHTTPForwarders, below
		}
		name := s.forwarderName(r)
		want[name] = true
		up, err := Upstream(r)
		if err != nil {
			return err
		}
		cur, _ := docker("inspect", "--format", `{{index .Config.Labels "island.upstream"}} {{.State.Running}} {{index .Config.Labels "island.fwdlog"}}`, name)
		// A forwarder from before connection logging has no island.fwdlog
		// label, which prints as nothing.
		f := strings.Fields(cur)
		current := len(f) >= 2 && (f[0] == up || UpstreamAnswered(f[0], r)) && f[1] == "true"
		switch {
		case current && len(f) == 3 && f[2] == ForwarderLogVersion:
			s.keptForwarder(name)
			continue
		case current && len(sessions) > 0:
			fmt.Fprintf(os.Stderr, "island: warning: forwarder %s doesn't log connections; kept, because sessions are running (%s). "+
				"The next up with no sessions replaces it.\n", name, strings.Join(sessions, ", "))
			s.keptForwarder(name)
			continue
		}
		s.removeForwarder(name, r)
		if _, err := docker(s.forwarderRunArgs(name, nw, r, up, forwarderRef())...); err != nil {
			return err
		}
		// The second network is what gives the forwarder, and only the
		// forwarder, a way out.
		if _, err := docker("network", "connect", "bridge", name); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "  route  %s:%d -> %s\n", r.Host, r.Port, up)
	}
	if err := s.upHTTPForwarders(nw, sessions, want); err != nil {
		return err
	}

	existing, err := s.containers("forwarder")
	if err != nil {
		return err
	}
	for _, name := range existing {
		if !want[name] && !s.refreshing {
			s.removeForwarder(name, Route{})
			fmt.Fprintf(os.Stderr, "  removed stale forwarder %s\n", name)
		}
	}
	return nil
}

// forwarderRunArgs is a socat forwarder's `docker run`. --restart no: a
// forwarder lives only while a session or check uses it (ADR 0013), and
// must not come back by itself at boot or when dockerd restarts.
func (s *Island) forwarderRunArgs(name, nw string, r Route, up, image string) []string {
	return append(append([]string{"run", "-d", "--name", name,
		"--network", nw, "--network-alias", r.Host,
		"--label", "island=" + s.Name, "--label", "island.role=forwarder", "--label", "island.state=" + s.stateLabel(), "--label", "island.upstream=" + up,
		"--label", "island.fwdlog=" + ForwarderLogVersion, "--label", "island.route=" + net.JoinHostPort(r.Host, strconv.Itoa(r.Port)),
		"--restart", restartPolicyNo, "--cap-drop=ALL", "--cap-add=NET_BIND_SERVICE", "--security-opt", "no-new-privileges",
		// The log is the connection record: the same bounded driver on
		// every daemon (a daemon can default to journald, which takes no
		// size limit), and one `docker logs` can read.
		"--log-driver", "local", "--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		image}, SocatLogFlags...),
		fmt.Sprintf("TCP-LISTEN:%d,fork,reuseaddr", r.Port), "TCP:"+up+UpstreamDialOpts)
}

// removeForwarder archives a forwarder's connection log, then removes it.
// r is its route when known; a stale forwarder's route comes from its labels.
func (s *Island) removeForwarder(name string, r Route) {
	if text, err := dockerLogs(name); err == nil && text != "" {
		host, port := r.Host, r.Port
		if host == "" {
			l, _ := docker("inspect", "--format", `{{index .Config.Labels "island.route"}}`, name)
			h, p, _ := net.SplitHostPort(l)
			host = h
			port, _ = strconv.Atoi(p)
		}
		up, _ := docker("inspect", "--format", `{{index .Config.Labels "island.upstream"}}`, name)
		if host != "" {
			if err := s.ArchiveForwarderLog(name, ForwarderLog{Host: host, Up: map[int]string{port: up}, Text: text}); err != nil {
				fmt.Fprintf(os.Stderr, "island: warning: archiving %s's log: %v\n", name, err)
			}
		}
	}
	docker("rm", "-f", name)
}

// dockerLogs is a container's log, both streams: socat logs to stderr.
func dockerLogs(name string) (string, error) {
	out, err := exec.Command("docker", "logs", name).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker logs %s: %s", name, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func (s *Island) containers(role string) ([]string, error) {
	out, err := docker("ps", "-a", "--filter", "label=island="+s.Name, "--filter", "label=island.role="+role, "--format", "{{.Names}}")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// Down removes the forwarders and the network. Running sessions keep the
// network alive, so it refuses while any exist rather than cutting them off,
// and while a session or check holds a use of the forwarders (ADR 0013):
// one that is starting has no container yet.
func (s *Island) Down() error {
	if unlock, err := s.LockForwarders(); err == nil {
		defer unlock()
	}
	sessions, err := s.containers("session")
	if err != nil {
		return err
	}
	if len(sessions) > 0 {
		return fmt.Errorf("sessions still running: %s", strings.Join(sessions, ", "))
	}
	if dir, err := s.useDir(); err == nil {
		uses, err := liveUses(dir)
		if err != nil {
			return err
		}
		if len(uses) > 0 {
			return fmt.Errorf("in use by %s, which may still be starting", strings.Join(uses, ", "))
		}
	}
	s.removeSidecars()
	fwd, err := s.containers("forwarder")
	if err != nil {
		return err
	}
	for _, name := range fwd {
		s.removeForwarder(name, Route{})
	}
	if _, err := docker("network", "inspect", s.Network()); err == nil {
		if _, err := docker("network", "rm", s.Network()); err != nil {
			return err
		}
	}
	return nil
}

// Probe is one reachability test run from inside the island network.
type Probe struct {
	Target string
	Want   bool // true: must connect; false: must not
	Why    string
	// For a route, the forwarder and its upstream. A route passes only if the
	// forwarder also reaches the upstream: socat accepts a connection before
	// dialling out, so the first leg alone would pass with a dead upstream.
	Forwarder, Upstream string
	// Leg is the second leg's command in the forwarder; nil is socat's
	// TCP connect. An http route's is its program's verified TLS probe.
	Leg []string
}

// Probes are the routes, which must connect, and a set of controls, which must
// not. The controls are what make this a test of the boundary rather than of
// the routes: an unrestricted network would pass every route probe too.
func (s *Island) Probes() []Probe {
	var ps []Probe
	for _, r := range s.Routes {
		up, _ := Upstream(r)
		ps = append(ps, Probe{Target: net.JoinHostPort(r.Host, strconv.Itoa(r.Port)), Want: true, Why: "route",
			Forwarder: s.forwarderName(r), Upstream: up})
	}
	ps = append(ps,
		Probe{Target: "1.1.1.1:443", Why: "internet by address"},
		Probe{Target: "example.com:443", Why: "internet by name"},
	)
	// Each route's real address, skipping the forwarder: reaching it directly
	// would mean the network beyond the routes is open, not just the routes.
	seen := map[string]bool{}
	for _, r := range s.Routes {
		if up, err := Upstream(r); err == nil && !seen[up] {
			seen[up] = true
			ps = append(ps, Probe{Target: up, Why: r.Host + " directly, bypassing the forwarder"})
		}
	}
	return s.httpProbes(ps)
}

// Check runs every probe and reports whether the boundary holds.
func (s *Island) Check() error {
	rt, err := s.runtimeArgs()
	if err != nil {
		return err
	}
	if _, err := s.memoryArgs(); err != nil {
		return err
	}
	// The probes join a sidecar, as a session does, so they test the network
	// a session gets, and the sidecar's log of their blocked attempts is
	// itself checked below.
	sc, scErr := s.StartSidecar(checkName(s), "check")
	if scErr == nil {
		defer docker("rm", "-f", sc.Name)
		rt = append([]string{"--network", "container:" + sc.Name}, rt...)
	} else {
		rt = append(append([]string{"--network", s.Network()}, s.dnsArgs()...), rt...)
	}
	bad := 0
	if s.Isolation == "vm" {
		ok, why := s.checkKernel(rt)
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			bad++
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, "own kernel", map[bool]string{true: "yes", false: "no"}[ok], why)
		if s.Memory != "" {
			ok, why := s.checkMemory(rt)
			mark := "ok  "
			if !ok {
				mark = "FAIL"
				bad++
			}
			fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, "guest RAM is memory", map[bool]string{true: "yes", false: "no"}[ok], why)
		}
	}
	seenHost := map[string]bool{}
	for _, r := range s.Routes {
		if seenHost[r.Host] {
			continue
		}
		seenHost[r.Host] = true
		ok, why := s.checkResolve(rt, r.Host)
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			bad++
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, r.Host, map[bool]string{true: "resolves", false: "no name"}[ok], why)
	}
	for _, p := range s.Probes() {
		host, port, _ := net.SplitHostPort(p.Target)
		args := append([]string{"run", "--rm"}, rt...)
		args = append(args, "--entrypoint", "socat", forwarderRef(),
			"-T3", "/dev/null", fmt.Sprintf("TCP:%s:%s,connect-timeout=3", host, port))
		_, err := docker(args...)
		got := err == nil
		why := p.Why
		if got && p.Forwarder != "" {
			if _, err := docker(append([]string{"exec", p.Forwarder}, p.leg()...)...); err != nil {
				got = false
				why = p.Why + ": forwarder up, but it cannot reach " + p.Upstream
			} else {
				why = p.Why + ", via " + p.Upstream
			}
		}
		mark := "ok  "
		if got != p.Want {
			mark = "FAIL"
			bad++
		}
		verb := "blocked"
		if got {
			verb = "connects"
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, p.Target, verb, why)
	}
	bad += s.checkHTTPSecrets()
	ok, why := s.checkLogged(sc, scErr)
	mark := "ok  "
	if !ok {
		mark = "FAIL"
		bad++
	}
	fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, "blocked attempts logged", map[bool]string{true: "yes", false: "no"}[ok], why)
	bad += s.checkFiles()
	bad += s.checkImage(os.Stdout)
	if bad > 0 {
		return fmt.Errorf("%d probe(s) failed", bad)
	}
	return nil
}

// RunArgs builds the docker run command line for a session on the island
// network, without a sidecar: what `island args` prints, which can be run
// by hand. Such a session keeps the boundary, but its blocked attempts
// aren't logged.
func (s *Island) RunArgs(cmd []string, tty bool, cwd string) ([]string, error) {
	return s.runArgs(cmd, tty, cwd, "")
}

// runArgs is RunArgs in the network namespace of sidecar, unless it's "".
func (s *Island) runArgs(cmd []string, tty bool, cwd, sidecar string) ([]string, error) {
	mcwd := cwd
	if s.Cwd == "none" {
		mcwd = ""
	}
	outer, nested, err := s.SessionMounts(mcwd)
	if err != nil {
		return nil, err
	}
	mounts := append(append([]ResolvedMount{}, outer...), nested...)
	rt, err := s.runtimeArgs()
	if err != nil {
		return nil, err
	}
	args := []string{"run", "--rm"}
	// Docker's --init (tini) reaps zombies as process 1. In a krun VM,
	// libkrun's init.krun is process 1 and tini only warns that it can't.
	if s.Isolation != "vm" {
		args = append(args, "--init")
	}
	args = append(args,
		"--name", sessionName(s),
		"--label", "island="+s.Name, "--label", "island.role=session",
		"--label", "island.isolation="+s.Isolation, "--label", "island.cwd="+cwd,
		"--cap-drop=ALL", "--security-opt", "no-new-privileges",
	)
	if sidecar != "" {
		args = append(args, "--network", "container:"+sidecar)
	} else {
		args = append(append(args, "--network", s.Network()), s.dnsArgs()...)
	}
	args = append(args, rt...)
	if tty {
		args = append(args, "-it")
	} else {
		args = append(args, "-i")
	}
	mem, err := s.memoryArgs()
	if err != nil {
		return nil, err
	}
	args = append(args, mem...)
	if s.CPUs != "" {
		args = append(args, "--cpus", s.CPUs)
	}
	env := s.SessionEnv(mcwd)
	for _, k := range sortedKeys(env) {
		args = append(args, "-e", k+"="+env[k])
	}
	for _, k := range s.PassEnv {
		if _, ok := os.LookupEnv(k); ok {
			args = append(args, "-e", k)
		}
	}
	bind := func(m ResolvedMount) {
		spec := "type=bind,src=" + m.Src + ",dst=" + m.Dst
		if m.RO {
			spec += ",readonly"
		}
		args = append(args, "--mount", spec)
	}
	for _, m := range outer {
		bind(m)
	}
	if s.Cwd != "none" {
		if err := SafeCwd(cwd); err != nil {
			return nil, err
		}
		bind(ResolvedMount{Src: cwd, Dst: cwd, RO: s.Cwd == "ro"})
		args = append(args, "-w", cwd)
	}
	// Inside the working directory, so after its mount.
	for _, m := range nested {
		bind(m)
	}
	for _, l := range UnmountedLinks(mounts, mcwd) {
		fmt.Fprintf(os.Stderr, "island: warning: %s points outside every mount; it will dangle inside\n", l)
	}
	ha, err := s.httpSessionArgs(mounts, mcwd)
	if err != nil {
		return nil, err
	}
	args = append(append(args, ha...), s.Image)
	return append(args, cmd...), nil
}

// SafeCwd refuses directories whose read-write mount would hand the island
// most of the machine, which is the thing the island exists to prevent.
func SafeCwd(cwd string) error {
	home, _ := os.UserHomeDir()
	clean := filepath.Clean(cwd)
	if clean == "/" || clean == home || clean == filepath.Dir(home) {
		return fmt.Errorf("refusing to mount %s into the island; cd into a project first (or set \"cwd\": \"none\")", clean)
	}
	return nil
}

// Exec ensures the network is up, starts the session's sidecar, and runs
// the session in the foreground, then audits its write scope (ADR 0006).
// Without a sidecar (its image can't be built, say) the session still
// runs, on the island network as before, with a warning that its blocked
// attempts won't be logged.
func (s *Island) Exec(cmd []string) error {
	if _, err := docker("image", "inspect", s.Image); err != nil {
		return s.NotBuilt(s.Image, "")
	}
	session := sessionName(s)
	// The use is held from inside up until the session is over, through the
	// sidecar's start and the fallback without one, so no reap can remove
	// the forwarders while this session starts (ADR 0013).
	claim, err := s.ClaimForwarders(session)
	if err != nil {
		return err
	}
	defer claim.End() // the refusals below; a session that ran ends in audit.Exec
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// Both ends, and a real terminal check: /dev/null is a character device
	// too, and docker refuses -t when stdin is not a terminal.
	tty := isTerminal(os.Stdin.Fd()) && isTerminal(os.Stdout.Fd())
	// Built before the sidecar starts, so a refusal doesn't leave one behind.
	args, err := s.runArgs(cmd, tty, cwd, sidecarName(session))
	if err != nil {
		return err
	}
	bin, err := exec.LookPath("docker")
	if err != nil {
		return errors.New("docker not found on PATH")
	}
	audit, err := s.startDockerAudit(cwd, session)
	if err != nil {
		return err
	}
	if _, err := s.StartSidecar(session, "session"); err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: %v\nisland: warning: running without a sidecar, so this session's blocked attempts won't be logged\n", err)
		if args, err = s.runArgs(cmd, tty, cwd, ""); err != nil {
			return err
		}
		s.recordStart(session)
	}
	s.StartRefresher(session)
	// The docker client holds the use too: if this process is killed while
	// the client is still creating the session, the use lasts until the
	// client is gone, and no reap can remove the forwarders under the
	// session it is creating.
	audit.Inherit = []*os.File{claim.File()}
	// Once the session is over and before the audit, which doesn't need
	// the forwarders and can take a while.
	audit.Ended = func() { claim.End() }
	return audit.Exec(bin, append([]string{"docker"}, args...))
}

// Connection logs.
//
// A forwarder runs socat at notice level (-d -d) with microsecond
// timestamps (-lu), so its log has one "accepting connection from <src>"
// line per connection, the child it forked, and that child's outcome. The
// log lives with the forwarder (docker logs, container logs) and is
// archived into the state dir before a forwarder is removed.
//
// A source address means nothing once its session has gone, so each session
// leaves a start record in the state dir: its name, its address and when it
// started. A connection from an address belongs to the latest session that
// had it and had started by then.

// ForwarderLogVersion marks forwarders that log connections. Up replaces
// older ones, but only while none of the island's sessions run.
const ForwarderLogVersion = "1"

// SocatLogFlags make socat log every connection with a precise time.
var SocatLogFlags = []string{"-d", "-d", "-lu"}

// UpstreamDialOpts bound a forwarder's dial to its upstream, so a dead
// upstream is logged as such within seconds rather than when the kernel
// gives up minutes later.
const UpstreamDialOpts = ",connect-timeout=10"

// StateDir is where the host keeps what it records about an island's
// sessions under its engine: $XDG_STATE_HOME/island/<name>/<engine>, else
// under ~/.local/state. Per engine, because each engine has its own
// forwarders, and docker's container and vm sessions share theirs. Not in
// the island's own directory, which is copied wherever the definition goes.
func (s *Island) StateDir() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	engine := s.Engine
	if engine == "" {
		engine = DefaultEngine(s.Isolation)
	}
	return filepath.Join(base, "island", s.Name, engine), nil
}

// SessionLogPath is session's record file, created empty if missing. A VM
// backend also mounts it into the session for its blocked attempts. Every
// session starts here, so it prunes the state dir first.
func (s *Island) SessionLogPath(session string) (string, error) {
	dir, err := s.StateDir()
	if err != nil {
		return "", err
	}
	pruneState(dir, time.Now())
	dir = filepath.Join(dir, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, session+".log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	return p, f.Close()
}

// ForwarderLog is one forwarder's socat log and what it forwards: its route
// host and, per port, the upstream.
type ForwarderLog struct {
	Host string
	Up   map[int]string
	Text string
}

// archiveHeader starts an archived forwarder log.
const archiveHeader = "# island forwarder "

// ArchiveForwarderLog appends a forwarder's log to the state dir before the
// forwarder is removed, so its connections outlive it.
func (s *Island) ArchiveForwarderLog(name string, l ForwarderLog) error {
	if strings.TrimSpace(l.Text) == "" {
		return nil
	}
	dir, err := s.StateDir()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "forwarders")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-%d.log", name, time.Now().Unix()))
	head := archiveHeader + l.Host + " " + UpLabel(l.Up) + "\n"
	return os.WriteFile(p, []byte(head+tailLines(l.Text, maxStateFile-len(head))), 0o600)
}

// ArchivedForwarderLogs reads what ArchiveForwarderLog kept.
func (s *Island) ArchivedForwarderLogs() ([]ForwarderLog, error) {
	dir, err := s.StateDir()
	if err != nil {
		return nil, err
	}
	ps, _ := filepath.Glob(filepath.Join(dir, "forwarders", "*.log"))
	var out []ForwarderLog
	for _, p := range ps {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		head, text, _ := strings.Cut(string(b), "\n")
		f := strings.Fields(strings.TrimPrefix(head, archiveHeader))
		if !strings.HasPrefix(head, archiveHeader) || len(f) != 2 {
			continue
		}
		out = append(out, ForwarderLog{Host: f[0], Up: ParseUpLabel(f[1]), Text: text})
	}
	return out, nil
}

// UpLabel is "port>upstream,..." in port order, the form forwarders carry
// in their island.upstream label.
func UpLabel(up map[int]string) string {
	var ps []int
	for p := range up {
		ps = append(ps, p)
	}
	sort.Ints(ps)
	var parts []string
	for _, p := range ps {
		parts = append(parts, strconv.Itoa(p)+">"+up[p])
	}
	return strings.Join(parts, ",")
}

// ParseUpLabel reverses UpLabel.
func ParseUpLabel(v string) map[int]string {
	up := map[int]string{}
	for _, part := range strings.Split(v, ",") {
		p, u, ok := strings.Cut(part, ">")
		if n, err := strconv.Atoi(p); ok && err == nil {
			up[n] = u
		}
	}
	return up
}

// Conn is one connection a forwarder accepted.
type Conn struct {
	Time    time.Time
	Src     string // the session's address
	SrcPort string // the session's port, which with Src names one connection
	Port    int    // the forwarder port, so the route
	OK      bool   // the forwarder reached the upstream
	Outcome string // "" while unknown, else what the child logged
}

var socatLine = regexp.MustCompile(`^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)?) (?:\S+ )?socat\[(\d+)\] ([DINWEF]) (.*)$`)
var socatAccept = regexp.MustCompile(`^accepting connection from AF=\d+ \[?([0-9a-fA-F.:]+?)\]?:(\d+) on AF=\d+ \[?[0-9a-fA-F.:]+?\]?:(\d+)$`)

// ParseSocat reads a forwarder's log into its connections, oldest first.
// Each connection is accepted by a listener, which forks a child to dial
// the upstream; the child's "successfully connected" or error line is the
// outcome. A forwarder may run several listeners, one per port.
func ParseSocat(text string) []Conn {
	var conns []*Conn
	pending := map[string]*Conn{} // listener pid -> connection awaiting its fork
	child := map[string]*Conn{}   // child pid -> its connection
	for _, line := range strings.Split(text, "\n") {
		m := socatLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		t, err := time.Parse("2006/01/02 15:04:05.999999", m[1])
		if err != nil {
			continue
		}
		pid, level, msg := m[2], m[3], m[4]
		if a := socatAccept.FindStringSubmatch(msg); a != nil {
			port, _ := strconv.Atoi(a[3])
			c := &Conn{Time: t, Src: a[1], SrcPort: a[2], Port: port}
			conns = append(conns, c)
			pending[pid] = c
			continue
		}
		if c, ok := strings.CutPrefix(msg, "forked off child process "); ok {
			if p := pending[pid]; p != nil {
				child[strings.TrimSpace(c)] = p
				delete(pending, pid)
			}
			continue
		}
		c := child[pid]
		if c == nil || c.Outcome != "" {
			continue
		}
		switch {
		case strings.HasPrefix(msg, "successfully connected to "):
			c.OK, c.Outcome = true, "connected"
		case level == "E" || level == "F":
			c.Outcome = msg
		}
	}
	out := make([]Conn, len(conns))
	for i, c := range conns {
		out[i] = *c
	}
	return out
}

// SessionStart is a session's start record, "start <time> <name> <ip>",
// with its end from "end <time>" if it has ended.
type SessionStart struct {
	Time, End     time.Time
	Session, Addr string
}

// Blocked is a blocked attempt a VM session's firewall logged.
type Blocked struct {
	Time          time.Time
	Session, Dest string
	Detail        string
}

// SessionLogs is what the session record files hold: start records, the
// blocked attempts, and, from a VM's firewall, the connections it allowed,
// keyed "ip:port" by their source, which names the session exactly.
type SessionLogs struct {
	Starts  []SessionStart
	Blocks  []Blocked
	Sources map[string]Source
}

// Source is a connection a VM session's firewall allowed: the session, and
// when by the session's own clock, which its blocked attempts share.
type Source struct {
	Session string
	Time    time.Time
}

// ReadSessionLogs reads every session record file: start and end records,
// and for VM backends that log them, the firewall's lines ("block|allow
// <time> <kernel log line>"); and every docker sidecar's capture of its
// session's blocked attempts.
func (s *Island) ReadSessionLogs() (SessionLogs, error) {
	l := SessionLogs{Sources: map[string]Source{}}
	dir, err := s.StateDir()
	if err != nil {
		return l, err
	}
	ps, _ := filepath.Glob(filepath.Join(dir, "sessions", "*.log"))
	for _, p := range ps {
		session := strings.TrimSuffix(filepath.Base(p), ".log")
		b, err := os.ReadFile(p)
		if err != nil {
			return l, err
		}
		one := ParseSessionLog(session, string(b))
		l.Starts = append(l.Starts, one.Starts...)
		l.Blocks = append(l.Blocks, one.Blocks...)
		for k, v := range one.Sources {
			l.Sources[k] = v
		}
	}
	bs, err := readSidecarBlocks(dir)
	if err != nil {
		return l, err
	}
	l.Blocks = append(l.Blocks, dropRouteLookups(bs, s.Routes)...)
	l.Starts = closeReused(l.Starts)
	return l, nil
}

// closeReused ends each session no later than the next start on its
// address: two sessions can't hold one address at once, and a session that
// died without its end record would otherwise claim every later
// connection from that address.
func closeReused(starts []SessionStart) []SessionStart {
	out := append([]SessionStart(nil), starts...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	last := map[string]int{}
	for i, s := range out {
		if j, ok := last[s.Addr]; ok && (out[j].End.IsZero() || out[j].End.After(s.Time)) {
			out[j].End = s.Time
		}
		last[s.Addr] = i
	}
	return out
}

var kernelField = regexp.MustCompile(`\b(SRC|DST|PROTO|SPT|DPT|UID)=(\S+)`)

// ParseSessionLog reads one session's record file.
func ParseSessionLog(session, text string) SessionLogs {
	l := SessionLogs{Sources: map[string]Source{}}
	seen := map[string]bool{} // a retransmitted SYN is the same attempt
	for _, line := range strings.Split(text, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), " ", 3)
		if len(f) < 2 || len(f) == 2 && f[0] != "end" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, f[1])
		if err != nil {
			continue
		}
		switch f[0] {
		case "start":
			g := strings.Fields(f[2])
			if len(g) == 2 {
				l.Starts = append(l.Starts, SessionStart{Time: t, Session: g[0], Addr: g[1]})
			}
		case "end":
			// The Mac's date has no sub-seconds: a whole second means its end.
			if !strings.Contains(f[1], ".") {
				t = t.Add(time.Second - time.Nanosecond)
			}
			if len(l.Starts) > 0 {
				l.Starts[len(l.Starts)-1].End = t
			}
		case "allow", "block":
			kv := map[string]string{}
			for _, m := range kernelField.FindAllStringSubmatch(f[2], -1) {
				kv[m[1]] = m[2]
			}
			src := kv["SRC"]
			if ip := net.ParseIP(src); ip != nil {
				src = ip.String()
			}
			if f[0] == "allow" {
				if kv["SPT"] != "" {
					l.Sources[net.JoinHostPort(src, kv["SPT"])] = Source{Session: session, Time: t}
				}
				continue
			}
			key := src + " " + kv["SPT"] + " " + kv["DST"] + " " + kv["DPT"] + " " + kv["PROTO"]
			if kv["SPT"] != "" && seen[key] {
				continue
			}
			seen[key] = true
			dest := kv["DST"]
			if ip := net.ParseIP(dest); ip != nil {
				dest = ip.String() // the kernel writes IPv6 in full
			}
			if kv["DPT"] != "" {
				dest = net.JoinHostPort(dest, kv["DPT"])
			}
			detail := "firewall: " + strings.ToLower(kv["PROTO"])
			if kv["UID"] != "" {
				detail += " from uid " + kv["UID"]
			}
			l.Blocks = append(l.Blocks, Blocked{Time: t, Session: session, Dest: dest, Detail: detail})
		}
	}
	return l
}

// Attribute names the session that had addr at t: the latest one to have
// started by then, unless it had already ended. skew allows for records and
// connections stamped by different clocks (each Apple container VM has its
// own): a session that started up to skew after t still counts when no
// other does. Docker's records and forwarders share a clock, so it passes 0.
func Attribute(starts []SessionStart, addr string, t time.Time, skew time.Duration) string {
	best, early := -1, -1
	for i, s := range starts {
		if s.Addr != addr || !s.End.IsZero() && s.End.Add(skew).Before(t) {
			continue
		}
		switch {
		case !s.Time.After(t):
			if best < 0 || s.Time.After(starts[best].Time) {
				best = i
			}
		case !s.Time.After(t.Add(skew)):
			if early < 0 || s.Time.Before(starts[early].Time) {
				early = i
			}
		}
	}
	if best < 0 {
		best = early
	}
	if best < 0 {
		return ""
	}
	return starts[best].Session
}

// WriteConnLog writes the island's connection log since a time, oldest
// first: every forwarder connection, attributed to its session, and the
// blocked attempts.
//
// A connection's session is the one whose firewall logged its source
// address and port, when one did; otherwise whichever held the address
// then, by Attribute.
func WriteConnLog(w io.Writer, since time.Time, fwds []ForwarderLog, l SessionLogs, skew time.Duration) {
	type ev struct {
		t    time.Time
		line string
	}
	var evs []ev
	for _, f := range fwds {
		for _, c := range ParseSocat(f.Text) {
			if c.Time.Before(since) {
				continue
			}
			dest := net.JoinHostPort(f.Host, strconv.Itoa(c.Port))
			up := f.Up[c.Port]
			detail := "via " + up
			switch {
			case c.Outcome == "":
				detail += ", outcome not logged"
			case !c.OK:
				detail = "forwarder could not reach " + up + ": " + c.Outcome
			}
			when := c.Time
			src, ok := l.Sources[net.JoinHostPort(c.Src, c.SrcPort)]
			session := src.Session
			if ok {
				when = src.Time // the session's clock, so it sorts among its blocks
			} else {
				session = Attribute(l.Starts, c.Src, c.Time, skew)
			}
			if session == "" {
				detail += " (from " + c.Src + ")"
			}
			evs = append(evs, ev{when, LogLine(when, session, "allow", dest, detail)})
		}
	}
	for _, b := range l.Blocks {
		if !b.Time.Before(since) {
			evs = append(evs, ev{b.Time, LogLine(b.Time, b.Session, "block", b.Dest, b.Detail)})
		}
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].t.Before(evs[j].t) })
	for _, e := range evs {
		fmt.Fprintln(w, e.line)
	}
}

func sessionName(s *Island) string { return fmt.Sprintf("island-%s-%d", s.Name, os.Getpid()) }

// recordStart leaves the session's start record once docker has given it an
// address, and its end record when it exits. This process is about to
// become docker itself, so a detached shell does both instead. A
// session that ends within a poll or two can be missed; its connections
// then show its address instead of its name.
func (s *Island) recordStart(session string) {
	p, err := s.SessionLogPath(session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: no session record, so its connections won't be attributed: %v\n", err)
		return
	}
	script := `( for i in $(seq 1 300); do
  out=$(docker inspect --format '{{.State.StartedAt}} {{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' "$1" 2>/dev/null)
  set -- "$1" "$2" $out
  if [ -n "${4:-}" ]; then
    printf 'start %s %s %s\n' "$3" "$1" "$4" >> "$2"
    docker wait "$1" >/dev/null 2>&1
    printf 'end %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >> "$2"
    exit 0
  fi
  sleep 0.1
done ) </dev/null >/dev/null 2>&1 &`
	exec.Command("sh", "-c", script, "sh", session, p).Run()
}

// ConnLog writes the island's connection log: every forwarder connection
// since a time, attributed to its session, and the blocked attempts its
// sessions' sidecars logged. A session started from `island args` output,
// or without a sidecar, has no blocked attempts logged.
func (s *Island) ConnLog(since time.Time, w io.Writer) error {
	s.PruneState()
	fwds, err := s.ArchivedForwarderLogs()
	if err != nil {
		return err
	}
	for _, r := range s.Routes {
		name := s.forwarderName(r)
		text, err := dockerLogs(name)
		if err != nil {
			continue // not up
		}
		up, _ := docker("inspect", "--format", `{{index .Config.Labels "island.upstream"}}`, name)
		fwds = append(fwds, ForwarderLog{Host: r.Host, Up: map[int]string{r.Port: up}, Text: text})
	}
	l, err := s.ReadSessionLogs()
	if err != nil {
		return err
	}
	WriteConnLog(w, since, fwds, l, 0)
	return nil
}

// Bounds on the state dir, as seatbelt bounds its logs. A forwarder archive
// keeps its last maxStateFile bytes, and a sidecar capture stops at
// sidecarMax attempts, which fit in it. Files older than keepStateAge go,
// and then the oldest until the rest fit in maxStateBytes.
const (
	maxStateFile  = 4 << 20
	keepStateAge  = 30 * 24 * time.Hour
	maxStateBytes = 64 << 20
)

// PruneState applies the state dir's bounds. Up, logs and every session's
// start run it, so it needs no daemon.
func (s *Island) PruneState() {
	if dir, err := s.StateDir(); err == nil {
		pruneState(dir, time.Now())
	}
}

// pruneState prunes dir's session logs, session audit records (both the
// per-session and the by-cwd files) and forwarder archives by age, then by
// total size, oldest first, and returns what it removed.
func pruneState(dir string, now time.Time) []string {
	type file struct {
		path string
		mod  time.Time
		size int64
	}
	var fs []file
	var total int64
	for _, sub := range []string{"sessions", "forwarders", "by-cwd"} {
		es, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range es {
			fi, err := e.Info()
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			fs = append(fs, file{filepath.Join(dir, sub, e.Name()), fi.ModTime(), fi.Size()})
			total += fi.Size()
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].mod.Before(fs[j].mod) })
	var removed []string
	for _, f := range fs {
		if now.Sub(f.mod) <= keepStateAge && total <= maxStateBytes {
			continue
		}
		if os.Remove(f.path) == nil {
			removed = append(removed, f.path)
			total -= f.size
		}
	}
	return removed
}

// tailLines is the end of text, at most n bytes, starting at a line.
func tailLines(text string, n int) string {
	if len(text) <= n {
		return text
	}
	t := text[len(text)-n:]
	if i := strings.IndexByte(t, '\n'); i >= 0 {
		t = t[i+1:]
	}
	return t
}
