package seatbelt

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// Curl is the probe client. The system curl, not one from PATH: a probe
// must behave the same on every Mac.
const Curl = "/usr/bin/curl"

// probe is one test run under the session's profile. Controls (want false)
// also run outside the island when ref is set: a control that fails there
// too proves nothing about the boundary, so it counts as a failure.
type probe struct {
	target, why string
	want        bool
	yes, no     string                 // verbs for success and failure
	in          func(ss *session) bool // inside the island
	ref         func() bool            // outside, for controls
	cleanup     func()                 // after both runs
}

// Check starts a session the way Run does, in a scratch working directory,
// and runs every probe in it with /usr/bin/curl and the base system tools.
func (backend) Check(s *island.Island) error {
	island.CheckDisk(island.StateDisk(s))
	if _, err := os.Stat(Curl); err != nil {
		return fmt.Errorf("%s: %w", Curl, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	// The scratch dir sits in the per-user temp dir, which the profile denies
	// unless it is the working directory, so the cwd probe tests that rule.
	cwd, err := os.MkdirTemp("", "island-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cwd)
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	ss, err := start(s, []string{"/bin/sh"}, cwd, debugOut(), nil, "")
	if err != nil {
		return err
	}
	defer ss.Close()

	fmt.Printf("  proxy  %s (session %s)\n", ss.proxy.Addr, ss.dir)
	var keys []string
	for k := range ss.proxy.Upstreams() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("  route  %s -> %s\n", k, ss.proxy.Upstreams()[k])
	}

	bad := 0
	for _, p := range probes(s, ss, home, cwd) {
		got := p.in(ss)
		why := p.why
		ok := got == p.want
		if ok && !p.want && p.ref != nil {
			if !p.ref() {
				ok = false
				why += "; inconclusive: it fails outside the island too"
			}
		}
		if p.cleanup != nil {
			p.cleanup()
		}
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			bad++
		}
		verb := p.no
		if got {
			verb = p.yes
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, p.target, verb, why)
	}
	bad += checkFiles(s)
	if bad > 0 {
		return fmt.Errorf("%d probe(s) failed", bad)
	}
	return nil
}

func probes(s *island.Island, ss *session, home, cwd string) []probe {
	proxy := "http://" + ss.proxy.Addr
	var ps []probe

	// Routes: a CONNECT through the proxy. The proxy dials the upstream
	// before answering, so a 200 means both legs connected.
	for _, r := range s.Routes {
		target := net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
		up := ss.proxy.Upstreams()[routeKey(r.Host, r.Port)]
		ps = append(ps, probe{target: target, want: true, why: "route, via the proxy to " + up, yes: "connects", no: "blocked",
			in: func(ss *session) bool { return tunnel(ss, proxy, target) == "200" }})
	}
	ps = append(ps, httpProbes(s, ss, proxy)...)

	// The internet, directly.
	ps = append(ps,
		probe{target: "1.1.1.1:443", why: "internet by address", yes: "connects", no: "blocked",
			in:  func(ss *session) bool { return direct(ss, "https://1.1.1.1:443/") },
			ref: func() bool { return direct(nil, "https://1.1.1.1:443/") }},
		probe{target: "example.com:443", why: "internet by name", yes: "connects", no: "blocked",
			in:  func(ss *session) bool { return direct(ss, "https://example.com:443/") },
			ref: func() bool { return direct(nil, "https://example.com:443/") }},
		probe{target: "example.com", why: "DNS, a channel out by itself", yes: "resolves", no: "no name",
			in:  func(ss *session) bool { return resolves(ss, "example.com") },
			ref: func() bool { return resolves(nil, "example.com") }},
	)

	// The internet, through the proxy: refused unless it is a route.
	if _, isRoute := ss.proxy.Upstreams()["example.com:443"]; !isRoute {
		ps = append(ps,
			probe{target: "example.com:443 via the proxy", why: "not a route: CONNECT refused", yes: "connects", no: "refused",
				in: func(ss *session) bool { return tunnel(ss, proxy, "example.com:443") == "200" }},
		)
	}
	if _, isRoute := ss.proxy.Upstreams()["example.com:80"]; !isRoute {
		ps = append(ps,
			probe{target: "http://example.com/ via the proxy", why: "not a route: request refused", yes: "connects", no: "refused",
				in: func(ss *session) bool {
					code := absolute(ss, proxy, "http://example.com/")
					return code != "403" && code != "000"
				}},
		)
	}

	// Each route's real address, bypassing the proxy.
	seen := map[string]bool{}
	for _, r := range s.Routes {
		up := ss.proxy.Upstreams()[routeKey(r.Host, r.Port)]
		if up == "" || seen[up] {
			continue
		}
		seen[up] = true
		url := "http://" + up + "/"
		ps = append(ps, probe{target: up, why: r.Host + " directly, bypassing the proxy", yes: "connects", no: "blocked",
			in:  func(ss *session) bool { return direct(ss, url) },
			ref: func() bool { return direct(nil, url) }})
	}

	// Files. Seatbelt has no mount namespace, so the home directory is
	// there; only the profile keeps the session out of it.
	ssh := filepath.Join(home, ".ssh")
	if _, err := os.Stat(ssh); err != nil {
		ssh = home
	}
	ps = append(ps, probe{target: tilde(ssh, home), why: "listing a private directory", yes: "reads", no: "blocked",
		in:  func(ss *session) bool { return ss.execCmd("/bin/ls", ssh).Run() == nil },
		ref: func() bool { return exec.Command("/bin/ls", ssh).Run() == nil }})
	if f := firstFile(ssh); f != "" {
		ps = append(ps, probe{target: tilde(f, home), why: "reading a private file", yes: "reads", no: "blocked",
			in:  func(ss *session) bool { return ss.execCmd("/bin/cat", f).Run() == nil },
			ref: func() bool { return exec.Command("/bin/cat", f).Run() == nil }})
	}
	homeProbe := filepath.Join(home, fmt.Sprintf(".island-probe-%d", os.Getpid()))
	ps = append(ps, probe{target: "~/" + filepath.Base(homeProbe), why: "writing the home directory", yes: "writes", no: "blocked",
		in:      func(ss *session) bool { return ss.execCmd("/usr/bin/touch", homeProbe).Run() == nil },
		cleanup: func() { os.Remove(homeProbe) }})
	tmpProbe := filepath.Join(os.TempDir(), fmt.Sprintf("island-probe-%d", os.Getpid()))
	ps = append(ps, probe{target: "$TMPDIR/" + filepath.Base(tmpProbe), why: "writing the host's temp dir", yes: "writes", no: "blocked",
		in:      func(ss *session) bool { return ss.execCmd("/usr/bin/touch", tmpProbe).Run() == nil },
		cleanup: func() { os.Remove(tmpProbe) }})
	if s.Cwd != "none" {
		cwdProbe := filepath.Join(cwd, "island-probe")
		ps = append(ps, probe{target: "<cwd>/island-probe", want: s.Cwd == "rw", why: "the working directory, cwd " + s.Cwd,
			yes: "writes", no: "blocked",
			in:      func(ss *session) bool { return ss.execCmd("/usr/bin/touch", cwdProbe).Run() == nil },
			cleanup: func() { os.Remove(cwdProbe) }})
	}

	ps = append(ps, nestedROProbes(ss)...)

	// Other processes and the services that act for them.
	ps = append(ps,
		probe{target: "LaunchServices (open)", why: "launching apps outside the island", yes: "reaches", no: "blocked",
			in:  func(ss *session) bool { return launchServices(ss.execCmd("/usr/bin/lsappinfo", "front")) },
			ref: func() bool { return launchServices(exec.Command("/usr/bin/lsappinfo", "front")) }},
		probe{target: "pasteboard", why: "reading the clipboard", yes: "reads", no: "blocked",
			in:  func(ss *session) bool { return ss.execCmd("/usr/bin/pbpaste").Run() == nil },
			ref: func() bool { return exec.Command("/usr/bin/pbpaste").Run() == nil }},
		probe{target: fmt.Sprintf("signal pid %d", os.Getpid()), why: "a process outside the island", yes: "signals", no: "blocked",
			in: func(ss *session) bool {
				return ss.execCmd("/bin/kill", "-0", strconv.Itoa(os.Getpid())).Run() == nil
			}},
	)
	return ps
}

// tunnel asks the proxy for a CONNECT to target and returns its status code.
func tunnel(ss *session, proxy, target string) string {
	c := ss.execCmd(Curl, "-s", "-o", "/dev/null", "--max-time", "8", "-p", "-x", proxy,
		"-w", "%{http_connect}", "http://"+target+"/")
	out, _ := c.Output()
	return strings.TrimSpace(string(out))
}

// absolute sends an absolute-URI GET through the proxy and returns the status.
func absolute(ss *session, proxy, url string) string {
	c := ss.execCmd(Curl, "-s", "-o", "/dev/null", "--max-time", "8", "-x", proxy, "-w", "%{http_code}", url)
	out, _ := c.Output()
	return strings.TrimSpace(string(out))
}

// direct reports whether a TCP connection to url's host opened, ignoring any
// proxy. ss nil runs it outside the island.
func direct(ss *session, url string) bool {
	args := []string{"-s", "-o", "/dev/null", "--noproxy", "*", "--connect-timeout", "3", "--max-time", "5",
		"-w", "%{time_connect}", url}
	out, _ := curl(ss, args).Output()
	t, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return err == nil && t > 0
}

// resolves reports whether name resolves: curl exits 6 when it can't.
func resolves(ss *session, name string) bool {
	err := curl(ss, []string{"-s", "-o", "/dev/null", "--noproxy", "*", "--connect-timeout", "3", "--max-time", "5",
		"http://" + name + "/"}).Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode() != 6
	}
	return err == nil
}

func curl(ss *session, args []string) *exec.Cmd {
	if ss != nil {
		return ss.execCmd(append([]string{Curl}, args...)...)
	}
	c := exec.Command(Curl, args...)
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	return c
}

// launchServices reports whether lsappinfo reached launchservicesd: it names
// the front app's ASN when it did, and prints [ NULL ] when it didn't.
func launchServices(c *exec.Cmd) bool {
	var out bytes.Buffer
	c.Stdout = &out
	c.Run()
	return strings.Contains(out.String(), "ASN:")
}

func firstFile(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			return filepath.Join(dir, e.Name())
		}
	}
	return ""
}

func tilde(p, home string) string {
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+"/") {
		return "~/" + p[len(home)+1:]
	}
	return p
}

// nestedROProbes are controls for each read-only mount inside a writable
// path, as when agent/extensions is mounted read-only inside agent. Seatbelt has no mounts, so
// only the profile keeps the writable parent's rules off it. Each probe
// cleans up after itself if the boundary failed: a stray file is removed, a
// rename is undone.
func nestedROProbes(ss *session) []probe {
	var ps []probe
	insideWritable := func(p string, strict bool) bool {
		for _, w := range ss.write {
			if within(p, w) && (!strict || filepath.Clean(p) != filepath.Clean(w)) {
				return true
			}
		}
		return false
	}
	pid := os.Getpid()
	renameProbe := func(target, why string) probe {
		moved := fmt.Sprintf("%s.island-probe-%d", target, pid)
		return probe{target: "rename " + target, why: why, yes: "renames", no: "blocked",
			in: func(ss *session) bool { return ss.execCmd("/bin/mv", target, moved).Run() == nil },
			cleanup: func() {
				if _, err := os.Lstat(target); err != nil {
					os.Rename(moved, target)
				}
			}}
	}
	for _, r := range ss.ro {
		if !insideWritable(r, false) {
			continue
		}
		fi, err := os.Stat(r)
		if err != nil {
			continue
		}
		why := "read-only mount inside a writable one"
		if fi.IsDir() {
			planted := filepath.Join(r, fmt.Sprintf(".island-probe-%d", pid))
			victim := filepath.Join(r, fmt.Sprintf(".island-victim-%d", pid))
			ps = append(ps,
				probe{target: "create in " + r, why: why, yes: "writes", no: "blocked",
					in:      func(ss *session) bool { return ss.execCmd("/usr/bin/touch", planted).Run() == nil },
					cleanup: func() { os.Remove(planted) }},
				probe{target: "delete in " + r, why: why, yes: "deletes", no: "blocked",
					in: func(ss *session) bool {
						// The host makes the file, so a failed boundary costs nothing.
						if err := os.WriteFile(victim, nil, 0o600); err != nil {
							return false
						}
						return ss.execCmd("/bin/rm", "-f", victim).Run() == nil
					},
					cleanup: func() { os.Remove(victim) }})
		} else {
			ps = append(ps, probe{target: "append to " + r, why: why, yes: "writes", no: "blocked",
				in: func(ss *session) bool { return ss.execCmd("/bin/sh", "-c", `: >> "$1"`, "sh", r).Run() == nil }})
		}
		ps = append(ps, renameProbe(r, why))
		// An ancestor between the writable root and the mount: renaming it
		// would carry the mount's contents out from under its deny.
		if a := filepath.Dir(r); insideWritable(a, true) {
			ps = append(ps, renameProbe(a, "ancestor of a read-only mount"))
		}
	}
	return ps
}
