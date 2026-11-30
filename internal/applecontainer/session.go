package applecontainer

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// sessionOpts are the parts of a session's command line that vary between a
// real session and a check probe.
type sessionOpts struct {
	name, role string
	// use labels the container with the use it belongs to; "" for none.
	use    string
	tty    bool
	cwd    string // "" for none
	mounts bool
	// log is the session's record file on the Mac, mounted for islandInit;
	// "" for none.
	log string
}

// initInputs are islandInit's environment, which a definition can't set.
var initInputs = map[string]bool{
	"ISLAND_NFT": true, "ISLAND_HOSTS": true, "ISLAND_CWD": true, "ISLAND_USER": true, "ISLAND_WORKDIR": true,
	"ISLAND_LOG": true,
}

// runArgs builds the `container run` arguments for a session of image img
// whose firewall allows fwds.
func runArgs(s *island.Island, img string, fwds []Forwarder, cmd []string, o sessionOpts) ([]string, error) {
	rules, err := Ruleset(fwds)
	if err != nil {
		return nil, err
	}
	args := []string{"run", "--rm", "--init",
		"--name", o.name,
		"--label", "island=" + s.Name, "--label", "island.role=" + o.role,
		"--label", "island.isolation=" + s.Isolation, "--label", "island.cwd=" + o.cwd,
	}
	if o.use != "" {
		args = append(args, "--label", labelUse+"="+o.use)
	}
	args = append(args, "--network", network(s), "--no-dns",
		// Root only for islandInit, which loads the firewall and then drops
		// to the image's user with every capability gone.
		"--user", "0:0", "--cap-drop", "ALL",
	)
	for _, c := range initCaps {
		args = append(args, "--cap-add", c)
	}
	if o.tty {
		args = append(args, "-it")
	} else {
		args = append(args, "-i")
	}
	if s.Memory != "" {
		args = append(args, "--memory", s.Memory)
	}
	if s.CPUs != "" {
		n, err := cpus(s.CPUs)
		if err != nil {
			return nil, err
		}
		args = append(args, "--cpus", n)
	}
	env := s.SessionEnv(o.cwd)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range append(append([]string{}, keys...), s.PassEnv...) {
		if initInputs[k] {
			return nil, fmt.Errorf("env %s is reserved: island-init reads it to set up the session's firewall", k)
		}
	}
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	for _, k := range s.PassEnv {
		if _, ok := os.LookupEnv(k); ok {
			args = append(args, "-e", k)
		}
	}
	args = append(args, "-e", "ISLAND_NFT="+rules)
	if o.log != "" {
		v, err := volume(o.log, LogMount, false)
		if err != nil {
			return nil, err
		}
		args = append(args, "-v", v, "-e", "ISLAND_LOG="+LogMount)
	}
	if h := HostsEntries(fwds); h != "" {
		args = append(args, "-e", "ISLAND_HOSTS="+h)
	}
	var outer, nested []island.ResolvedMount
	if o.mounts {
		if outer, nested, err = s.SessionMounts(o.cwd); err != nil {
			return nil, err
		}
	}
	mounts := append(append([]island.ResolvedMount{}, outer...), nested...)
	addVolumes := func(ms []island.ResolvedMount) error {
		for _, m := range ms {
			v, err := volume(m.Src, m.Dst, m.RO)
			if err != nil {
				return err
			}
			args = append(args, "-v", v)
		}
		return nil
	}
	if err := addVolumes(outer); err != nil {
		return nil, err
	}
	if o.cwd != "" {
		if err := island.SafeCwd(o.cwd); err != nil {
			return nil, err
		}
		v, err := volume(o.cwd, o.cwd, s.Cwd == "ro")
		if err != nil {
			return nil, err
		}
		args = append(args, "-v", v, "-e", "ISLAND_CWD="+o.cwd)
	}
	// Inside the working directory, so after its share.
	if err := addVolumes(nested); err != nil {
		return nil, err
	}
	// islandInit enters the working directory itself, after the drop.
	args = append(args, "-w", "/")
	if o.mounts {
		for _, l := range island.UnmountedLinks(mounts, o.cwd) {
			fmt.Fprintf(os.Stderr, "island: warning: %s points outside every mount; it will dangle inside\n", l)
		}
	}
	args = append(args, img)
	return append(args, cmd...), nil
}

// volume is a -v spec. container's --mount refuses a single file ("is not a
// directory"); -v takes files and directories alike, as live virtio-fs
// shares, and enforces :ro. It has no escaping, so a path with a colon or a
// comma can't be expressed.
func volume(src, dst string, ro bool) (string, error) {
	for _, p := range []string{src, dst} {
		if strings.ContainsAny(p, ":,") {
			return "", fmt.Errorf("mount %s: Apple container can't mount a path containing ':' or ','", p)
		}
	}
	v := src + ":" + dst
	if ro {
		v += ":ro"
	}
	return v, nil
}

// cpus converts docker's --cpus (a fraction allowed) to container's whole
// count, rounding up so a session never gets less than it asked for.
func cpus(v string) (string, error) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return "", fmt.Errorf("cpus %q: want a positive number", v)
	}
	return strconv.Itoa(int(math.Ceil(f))), nil
}

func sessionName(s *island.Island) string {
	return fmt.Sprintf("island-%s-%d", s.Name, os.Getpid())
}

func sessionArgs(s *island.Island, cmd []string, cwd string) ([]string, error) {
	img, err := sessionImage(s)
	if err != nil {
		return nil, err
	}
	fwds, err := forwarders(s)
	if err != nil {
		return nil, err
	}
	if s.Cwd == "none" {
		cwd = ""
	}
	dir, err := s.StateDir()
	if err != nil {
		return nil, err
	}
	// Run creates the record file; Args only names it.
	log := filepath.Join(dir, "sessions", sessionName(s)+".log")
	a, err := runArgs(s, img, fwds, cmd, sessionOpts{name: sessionName(s), role: "session", tty: true, cwd: cwd, mounts: true, log: log})
	if err != nil {
		return nil, err
	}
	return append([]string{bin}, a...), nil
}

// run brings the network up, runs the session in the foreground, and then
// audits its write scope (ADR 0006). The session holds a use of the
// forwarders from the claim, which also reads the addresses its firewall
// pins, until its client returns; the client holds it too, so it outlives
// this process being killed (ADR 0014).
func run(s *island.Island, cmd []string) error {
	img, err := sessionImage(s)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if s.Cwd == "none" {
		cwd = ""
	}
	name := sessionName(s)
	log, err := s.SessionLogPath(name)
	if err != nil {
		return err
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return errors.New("Apple's container CLI not found on PATH (brew install container)")
	}
	// Before the claim, so the time between the claim and the session's
	// container being listed is only the client's start.
	audit, err := startAudit(s, cwd)
	if err != nil {
		return err
	}
	c, err := claim(s, name)
	if err != nil {
		return err
	}
	defer c.end() // the refusals below; a session that ran ends in audit.Exec
	tty := isTerminal(os.Stdin.Fd()) && isTerminal(os.Stdout.Fd())
	a, err := runArgs(s, img, c.fwds, cmd, sessionOpts{name: name, role: "session", use: name, tty: tty, cwd: cwd, mounts: true, log: log})
	if err != nil {
		return err
	}
	s.StartRefresher(name)
	audit.Inherit = []*os.File{c.file}
	audit.Ended = func() { c.end() }
	return audit.Exec(path, append([]string{bin}, a...))
}
