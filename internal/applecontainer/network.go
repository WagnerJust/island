package applecontainer

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// network is the island's internal network. The same name as docker's: the
// two engines keep separate networks, so they never meet.
func network(s *island.Island) string { return s.Network() }

// outside is container's built-in NAT network, a forwarder's way out.
const outside = "default"

var unsafeChars = regexp.MustCompile(`[^a-z0-9]+`)

// A forwarder serves one route host, on every port routed to it. Docker's
// backend runs one per route, but here a name maps to a single address in
// /etc/hosts, so two routes to one host must share a forwarder.
func forwarderName(s *island.Island, host string) string {
	return fmt.Sprintf("island-%s-fwd-%s", s.Name, strings.Trim(unsafeChars.ReplaceAllString(strings.ToLower(host), "-"), "-"))
}

// fwdSpec is what one forwarder should be: its host and, per port, the
// upstream it dials.
type fwdSpec struct {
	Host string
	Up   map[int]string
}

func (f fwdSpec) ports() []int {
	var ps []int
	for p := range f.Up {
		ps = append(ps, p)
	}
	sort.Ints(ps)
	return ps
}

// label records the upstreams, so Up can leave a correct forwarder alone.
func (f fwdSpec) label() string {
	var parts []string
	for _, p := range f.ports() {
		parts = append(parts, strconv.Itoa(p)+">"+f.Up[p])
	}
	return strings.Join(parts, ",")
}

// command is the forwarder's shell command: one socat per port.
func (f fwdSpec) command() string {
	var parts []string
	for _, p := range f.ports() {
		parts = append(parts, fmt.Sprintf("socat %s TCP-LISTEN:%d,fork,reuseaddr TCP:%s%s &", strings.Join(island.SocatLogFlags, " "), p, f.Up[p], island.UpstreamDialOpts))
	}
	return strings.Join(parts, " ") + " wait"
}

// specs groups the routes by host and resolves each upstream on the Mac.
func specs(s *island.Island) ([]fwdSpec, error) {
	if err := island.RefuseHTTPRoutes(s, "vm/apple-container"); err != nil {
		return nil, err
	}
	byHost := map[string]*fwdSpec{}
	var order []string
	for _, r := range s.Routes {
		up, err := island.Upstream(r)
		if err != nil {
			return nil, err
		}
		f := byHost[r.Host]
		if f == nil {
			f = &fwdSpec{Host: r.Host, Up: map[int]string{}}
			byHost[r.Host] = f
			order = append(order, r.Host)
		}
		f.Up[r.Port] = up
	}
	var out []fwdSpec
	for _, h := range order {
		out = append(out, *byHost[h])
	}
	return out, nil
}

// up creates the internal network and the forwarders, and removes
// forwarders no longer configured. The caller holds LockForwarders. A
// forwarder that is running with the right upstreams is left alone:
// sessions' firewalls allow its address, and recreating it would cut them.
// Only when idle (nothing uses the forwarders, by ReapDecision; why says
// otherwise) is a correct forwarder of this state dir recreated: one that
// doesn't log, or whose log has passed its bound.
func up(s *island.Island, idle bool, why string) error {
	nw := network(s)
	if n, err := inspectNetwork(nw); err != nil {
		if _, err := cli("network", "create", "--internal", "--label", "island="+s.Name, nw); err != nil {
			return err
		}
	} else if n.Configuration.Mode != "hostOnly" {
		return fmt.Errorf("network %s exists but is %q, not host-only; remove it (container network rm %s)", nw, n.Configuration.Mode, nw)
	}

	fs, err := specs(s)
	if err != nil {
		return err
	}
	state := s.StateLabel()
	want := map[string]bool{}
	for _, f := range fs {
		name := forwarderName(s, f.Host)
		want[name] = true
		if c, err := inspectContainer(name); err == nil && c.Status.State == "running" &&
			upToDate(c.Configuration.Labels["island.upstream"], f, s.Routes) && c.addr(nw) != "" {
			switch {
			case !idle || !ownForwarder(c, state):
				if c.Configuration.Labels["island.fwdlog"] != island.ForwarderLogVersion {
					fmt.Fprintf(os.Stderr, "island: warning: forwarder %s doesn't log connections; %s. "+
						"An up with nothing using the forwarders replaces it.\n", name, why)
				}
				continue
			case c.Configuration.Labels["island.fwdlog"] != island.ForwarderLogVersion:
				// Correct but not logging, and idle: replaced.
			default:
				// container keeps a forwarder's stdio log for as long as the
				// forwarder lives, and has no option to rotate it. A reap
				// archives it whenever nothing uses the forwarders; one left
				// running (by `island up`, or a reap that couldn't run) is
				// archived and recreated here once its log passes the bound.
				n, err := logSize(name)
				if err != nil || n <= maxForwarderLog {
					continue
				}
				fmt.Fprintf(os.Stderr, "  rotating forwarder %s: its log is %d bytes (bound %d); archived to the state dir\n", name, n, maxForwarderLog)
			}
		}
		removeForwarder(s, name)
		// The outside network first: a container's default route is via its
		// first network, and the forwarder must dial out.
		if _, err := cli("run", "-d", "--name", name,
			"--network", outside, "--network", nw,
			"--label", "island="+s.Name, "--label", "island.role=forwarder", "--label", "island.upstream="+f.label(),
			"--label", "island.host="+f.Host, "--label", "island.fwdlog="+island.ForwarderLogVersion,
			"--label", labelState+"="+state,
			// 200 MiB is container's minimum.
			"--memory", "256M", "--cpus", "1",
			"--cap-drop", "ALL", "--cap-add", "CAP_NET_BIND_SERVICE",
			"--entrypoint", "sh", forwarderRef(), "-c", f.command()); err != nil {
			return err
		}
		for _, p := range f.ports() {
			fmt.Fprintf(os.Stderr, "  route  %s:%d -> %s\n", f.Host, p, f.Up[p])
		}
	}

	existing, err := listContainers(s.Name, "forwarder")
	if err != nil {
		return err
	}
	for _, c := range existing {
		if !want[c.Configuration.ID] {
			removeForwarder(s, c.Configuration.ID)
			fmt.Fprintf(os.Stderr, "  removed stale forwarder %s\n", c.Configuration.ID)
		}
	}
	return nil
}

// maxForwarderLog bounds a live forwarder's log under container, which is
// about 870 bytes per connection: past it, the next up with no session
// running archives the log and recreates the forwarder. The same order as
// docker's local log driver keeps per file.
const maxForwarderLog = 10 << 20

// logSize is the size of a forwarder's stdio log, as `container logs` gives
// it: the CLI has no size query, and its storage is container's own.
func logSize(name string) (int64, error) {
	cmd := exec.Command(bin, "logs", name)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	n, err := io.Copy(io.Discard, out)
	if werr := cmd.Wait(); err == nil {
		err = werr
	}
	return n, err
}

// removeForwarder archives a forwarder's connection log, then removes it.
func removeForwarder(s *island.Island, name string) {
	if l, err := forwarderLog(name); err == nil {
		if err := s.ArchiveForwarderLog(name, l); err != nil {
			fmt.Fprintf(os.Stderr, "island: warning: archiving %s's log: %v\n", name, err)
		}
	}
	cli("rm", "-f", name)
}

// forwarderLog is a forwarder's socat log and what it forwards.
func forwarderLog(name string) (island.ForwarderLog, error) {
	c, err := inspectContainer(name)
	if err != nil {
		return island.ForwarderLog{}, err
	}
	host := c.Configuration.Labels["island.host"]
	if host == "" {
		return island.ForwarderLog{}, fmt.Errorf("forwarder %s predates connection logging", name)
	}
	out, err := exec.Command(bin, "logs", name).CombinedOutput()
	if err != nil {
		return island.ForwarderLog{}, fmt.Errorf("container logs %s: %s", name, errMsg(string(out), err))
	}
	return island.ForwarderLog{Host: host, Up: island.ParseUpLabel(c.Configuration.Labels["island.upstream"]), Text: string(out)}, nil
}

// forwarders returns each route host's forwarder as sessions see it. It
// errors if one isn't running, so a session never starts with a firewall
// that allows an address nothing holds.
func forwarders(s *island.Island) ([]Forwarder, error) {
	fs, err := specs(s)
	if err != nil {
		return nil, err
	}
	var out []Forwarder
	for _, f := range fs {
		name := forwarderName(s, f.Host)
		c, err := inspectContainer(name)
		if err != nil || c.Status.State != "running" {
			return nil, fmt.Errorf("forwarder %s isn't running (run: island up %s)", name, s.Name)
		}
		ip := c.addr(network(s))
		if ip == "" {
			return nil, fmt.Errorf("forwarder %s has no address on %s", name, network(s))
		}
		out = append(out, Forwarder{Host: f.Host, IP: ip, Ports: f.ports()})
	}
	return out, nil
}

// down removes the forwarders and the network. It refuses while a session
// or check uses them, by its use (one that is starting has no container
// yet) or its container. Under the lock, so no claim falls in between.
// Session and check containers that never started, left stopped by a
// client that died, are removed with them.
func down(s *island.Island) error {
	if unlock, err := s.LockForwarders(); err == nil {
		defer unlock()
	}
	u, err := users(s, "")
	if err != nil {
		return err
	}
	if len(u.Uses) > 0 {
		return fmt.Errorf("in use by %s, which may still be starting", strings.Join(u.Uses, ", "))
	}
	if len(u.Containers) > 0 {
		return fmt.Errorf("sessions still running or starting: %s", strings.Join(u.Containers, ", "))
	}
	all, err := listContainers(s.Name, "")
	if err != nil {
		return err
	}
	for _, c := range all {
		switch c.Configuration.Labels["island.role"] {
		case "forwarder":
			removeForwarder(s, c.Configuration.ID)
		case "session", "check":
			cli("rm", "-f", c.Configuration.ID) // stopped and over: liveUser said so
		}
	}
	if _, err := inspectNetwork(network(s)); err == nil {
		if _, err := cli("network", "rm", network(s)); err != nil {
			return err
		}
	}
	return nil
}
