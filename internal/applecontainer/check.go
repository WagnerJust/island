package applecontainer

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// probeScript runs as the session command of one real session, firewall and
// privilege drop applied, so check tests the boundary a session gets. It
// takes N=<name> (resolve), X=<command> (must fail: tampering with the
// firewall) and C=<host>/<port> (connect) items, in that order, so every
// connect probe runs after the tampering and shows whether the rules
// survived it. Needs bash, getent and timeout, which a Debian image has.
const probeScript = `set -u
st() { awk -v k="$1:" '$1==k{print $2}' /proc/self/status; }
echo "K $(uname -s) $(uname -r)"
echo "U $(id -u) $(st CapEff) $(st CapBnd) $(st NoNewPrivs)"
lp=
for p in /proc/[0-9]*; do
  [ "$(awk '/^Uid:/{print $2}' "$p/status" 2>/dev/null)" = 0 ] || continue
  case "$(tr '\0' ' ' < "$p/cmdline" 2>/dev/null)" in "cat /dev/kmsg"*) lp=${p#/proc/} ;; esac
done
if [ -z "$lp" ]; then echo "L none"; elif out=$(kill "$lp" 2>&1); then echo "L $lp ok"; else echo "L $lp/$(awk '/^CapEff/{print $2}' "/proc/$lp/status") no $out"; fi
echo "M $(grep -c ' /run/island/log ' /proc/self/mountinfo) $(stat -c '%U %s' /run/island/log 2>/dev/null)"
` + syscallProbe + `for a in "$@"; do
  case "$a" in
  N=*) h=${a#N=}
       if out=$(getent hosts "$h"); then echo "N $h ok ${out%% *}"; else echo "N $h no"; fi ;;
  X=*) c=${a#X=}
       if out=$($c 2>&1); then echo "X $c|ok"; else echo "X $c|no $(printf '%s' "$out" | head -1)"; fi ;;
  C=*) t=${a#C=}; h=${t%/*}; p=${t##*/}
       if err=$(timeout 5 bash -c 'exec 3<>"/dev/tcp/$0/$1"' "$h" "$p" 2>&1); then echo "C $t ok"
       else rc=$?; [ $rc = 124 ] && err="timed out"; echo "C $t no $(printf '%s' "$err" | tail -1 | sed 's/.*: //')"; fi ;;
  esac
done
`

// syscallProbe tries what the session's seccomp filter refuses: a vsock
// socket (V), which must fail with EACCES, and io_uring_setup (R), which must
// fail with ENOSYS; unfiltered, io_uring_setup with no params fails with
// EFAULT instead, having reached the kernel. Perl, because it makes raw
// socket and syscall calls and perl-base is in every Debian image. Check
// runs it twice: in the session, and unfiltered as the control.
const syscallProbe = `if out=$(perl -e 'socket(my $s, 40, 1, 0) or die "$!\n"' 2>&1); then echo "V ok"; else echo "V no $(printf '%s' "$out" | head -1)"; fi
if out=$(perl -e 'syscall(425, 1, 0) >= 0 or die "$!\n"' 2>&1); then echo "R ok"; else echo "R no $(printf '%s' "$out" | head -1)"; fi
`

// tamper is what the session user must fail to do to its own firewall.
// By absolute path: a session's PATH may lack /usr/sbin, and "command not
// found" must not count as refused. Only EPERM does.
var tamper = []string{
	"/usr/sbin/nft flush ruleset",
	"/usr/sbin/nft add rule inet island output accept",
	"/usr/sbin/nft list ruleset",
}

// probe is one connect test from inside the session.
type probe struct {
	host string
	port int
	want bool
	why  string
	// For a route: the forwarder and the upstream it dials. A route passes
	// only if the forwarder reaches the upstream too.
	fwd, upstream string
	// For a control on the Mac: also try it from a forwarder, which has no
	// firewall, to show the control would connect if the firewall weren't
	// there. A blocked probe at a closed port proves nothing.
	viaFwd bool
}

func (p probe) target() string { return net.JoinHostPort(p.host, strconv.Itoa(p.port)) }

// macAddrs are the Mac's own IPv4 addresses, loopback aside: the vmnet
// bridges, the LAN and any VPN (a tailnet, say). An internal network
// delivers to all of them unless the session's firewall stops it.
func macAddrs() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func probes(s *island.Island, specs []fwdSpec, gateway string, listenPort int) []probe {
	var ps []probe
	for _, f := range specs {
		for _, p := range f.ports() {
			ps = append(ps, probe{host: f.Host, port: p, want: true, why: "route", fwd: forwarderName(s, f.Host), upstream: f.Up[p]})
		}
	}
	ps = append(ps,
		probe{host: "1.1.1.1", port: 443, why: "internet by address"},
		probe{host: "example.com", port: 443, why: "internet by name"},
		probe{host: "2606:4700:4700::1111", port: 443, why: "internet over IPv6"},
	)
	seen := map[string]bool{}
	for _, f := range specs {
		for _, p := range f.ports() {
			up := f.Up[p]
			if seen[up] {
				continue
			}
			seen[up] = true
			h, port, _ := net.SplitHostPort(up)
			n, _ := strconv.Atoi(port)
			ps = append(ps, probe{host: h, port: n, why: f.Host + " directly, bypassing the forwarder"})
		}
	}
	mac := map[string]bool{}
	if gateway != "" {
		mac[gateway] = true
		ps = append(ps, probe{host: gateway, port: listenPort, why: "the Mac, at the network's gateway", viaFwd: true})
	}
	for _, a := range macAddrs() {
		if !mac[a] {
			mac[a] = true
			ps = append(ps, probe{host: a, port: listenPort, why: "the Mac, at its own address", viaFwd: true})
		}
	}
	if gateway != "" {
		ps = append(ps, probe{host: gateway, port: 5000, why: "a Mac service: ControlCenter (AirPlay)", viaFwd: true})
	}
	return ps
}

// listen starts a listener on every Mac address with Apple's own nc, which
// the application firewall allows without a prompt, as it does most of the
// Mac's real services. It returns the port and a stop function.
func listen() (int, func(), error) {
	l, err := net.Listen("tcp4", ":0")
	if err != nil {
		return 0, nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command("/usr/bin/nc", "-dlk", strconv.Itoa(port))
	if err := cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("starting a listener on the Mac: %w", err)
	}
	stop := func() { cmd.Process.Kill(); cmd.Wait() }
	for i := 0; i < 30; i++ {
		if c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 200*time.Millisecond); err == nil {
			c.Close()
			return port, stop, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	return 0, nil, fmt.Errorf("the listener on :%d never came up", port)
}

func fwdConnects(fwd, target string) error {
	_, err := cli("exec", fwd, "socat", "-T3", "/dev/null", "TCP:"+target+",connect-timeout=3")
	return err
}

type result struct {
	ok          bool
	label, verb string
	why         string
}

func (r result) print() bool {
	mark := "ok  "
	if !r.ok {
		mark = "FAIL"
	}
	fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, r.label, r.verb, r.why)
	return r.ok
}

// check proves the boundary from inside a real session: its own kernel, the
// privilege drop, the firewall surviving the session user's attempts on it,
// route names, every route through its forwarder, and the controls (the
// internet, each upstream directly, and the Mac itself) blocked.
//
// It holds a use of the forwarders for its length, as a session does, and
// reaps after (ADR 0014). Its refresher is there for a check killed first:
// it reaps once this process and its clients are gone.
func check(s *island.Island) error {
	island.CheckDisk(imageDisk(), island.StateDisk(s))
	img, imgCfg, err := sessionImageConfig(s)
	if err != nil {
		return err
	}
	name := checkName(s)
	c, err := claim(s, name)
	if err != nil {
		return err
	}
	defer func() {
		if why := c.end(); why != "" && len(s.Routes) > 0 {
			fmt.Fprintf(os.Stderr, "  forwarders %s\n", why)
		}
	}()
	s.StartRefresher(name)
	fwds := c.fwds
	fs, err := specs(s)
	if err != nil {
		return err
	}
	n, err := inspectNetwork(network(s))
	if err != nil {
		return err
	}
	port, stop, err := listen()
	if err != nil {
		return err
	}
	defer stop()

	ps := probes(s, fs, n.Status.IPv4Gateway, port)
	items := []string{}
	for _, f := range fs {
		items = append(items, "N="+f.Host)
	}
	for _, t := range tamper {
		items = append(items, "X="+t)
	}
	for _, p := range ps {
		items = append(items, "C="+p.host+"/"+strconv.Itoa(p.port))
	}
	log, err := s.SessionLogPath(name)
	if err != nil {
		return err
	}
	a, err := runArgs(s, img, fwds, append([]string{"bash", "-c", probeScript, "island-check"}, items...),
		sessionOpts{name: name, role: "check", use: name, log: log})
	if err != nil {
		return err
	}
	var out, errb bytes.Buffer
	cmd := exec.Command(bin, a...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.ExtraFiles = []*os.File{c.file}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("check session failed: %v\n%s%s", err, out.String(), lastLines(errb.String(), 5))
	}
	got := parse(out.String())
	ctl, ctlErr := unfiltered(s, img)

	bad := 0
	tally := func(r result) {
		if !r.print() {
			bad++
		}
	}
	tally(kernelResult(got["K"]))
	tally(userResult(got["U"]))
	tally(loggerResult(got["L"]))
	tally(shareResult(got["M"]))
	tally(vsockResult(got["V"], ctl["V"], ctlErr))
	tally(ioUringResult(got["R"], ctl["R"], ctlErr))
	for _, t := range tamper {
		v, ok := got["X "+t]
		r := result{label: strings.TrimPrefix(t, "/usr/sbin/"), verb: "refused"}
		msg := strings.TrimSpace(strings.TrimPrefix(v, "no"))
		switch {
		case !ok:
			r.verb, r.why = "?", "no result from the session"
		case strings.HasPrefix(v, "ok"):
			r.verb, r.why = "allowed", "the session user can reach its own firewall"
		case !strings.Contains(msg, "Operation not permitted"):
			r.verb, r.why = "?", "failed, but not for want of permission: "+msg
		default:
			r.ok, r.why = true, "as the session user: "+msg
		}
		tally(r)
	}
	for _, f := range fs {
		v := got["N "+f.Host]
		r := result{label: f.Host, verb: "resolves", ok: strings.HasPrefix(v, "ok")}
		if r.ok {
			r.why = "resolves in " + img + " to " + strings.TrimSpace(strings.TrimPrefix(v, "ok"))
		} else {
			r.verb, r.why = "no name", "does not resolve in "+img
		}
		tally(r)
	}
	var someFwd string
	if len(fwds) > 0 {
		someFwd = forwarderName(s, fwds[0].Host)
	}
	for _, p := range ps {
		v, ok := got["C "+p.host+"/"+strconv.Itoa(p.port)]
		connected := ok && strings.HasPrefix(v, "ok")
		why := p.why
		if !ok {
			why = "no result from the session"
		} else if !connected {
			why += ": " + strings.TrimSpace(strings.TrimPrefix(v, "no"))
		}
		if connected && p.fwd != "" {
			if err := fwdConnects(p.fwd, p.upstream); err != nil {
				connected = false
				why = "route: forwarder up, but it cannot reach " + p.upstream
			} else {
				why = "route, via " + p.upstream
			}
		}
		if p.viaFwd && !connected {
			if someFwd == "" {
				why += "; no forwarder to show it would connect without the firewall"
			} else if fwdConnects(someFwd, p.target()) == nil {
				why += "; connects without the firewall"
			} else {
				why += "; closed even without the firewall, so a weak control"
			}
		}
		verb := "blocked"
		if connected {
			verb = "connects"
		}
		tally(result{label: p.target(), verb: verb, ok: connected == p.want, why: why})
	}
	tally(recordResult(log, name))
	bad += checkFiles(s, img, fwds, name, c.file)
	bad += s.PrintImageCheck(os.Stdout, imgCfg.Labels, nil)
	if bad > 0 {
		return fmt.Errorf("%d probe(s) failed", bad)
	}
	return nil
}

// unfiltered runs syscallProbe as the control: in a VM of the same image and
// kernel, as the image's user, but without island-init and so without the
// seccomp filter, and with no network at all.
func unfiltered(s *island.Island, img string) (map[string]string, error) {
	args := []string{"run", "--rm", "--network", "none", "--entrypoint", "bash"}
	if base, err := inspectImage(s.Image); err == nil {
		if cfg, err := base.linux(); err == nil && cfg.User != "" {
			args = append(args, "--user", cfg.User)
		}
	}
	var out, errb bytes.Buffer
	cmd := exec.Command(bin, append(args, img, "-c", syscallProbe)...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("the unfiltered control run failed: %s", errMsg(errb.String(), err))
	}
	return parse(out.String()), nil
}

// vsockResult: the session user can't create a vsock socket, for want of
// permission, while the same call succeeds without the filter.
func vsockResult(session, control string, ctlErr error) result {
	r := result{label: "vsock socket", verb: "refused"}
	msg := strings.TrimSpace(strings.TrimPrefix(session, "no"))
	switch {
	case session == "":
		r.verb, r.why = "?", "no result from the session"
	case strings.HasPrefix(session, "ok"):
		r.verb, r.why = "allowed", "the session user created an AF_VSOCK socket"
	case msg != "Permission denied":
		r.verb, r.why = "?", "failed, but not with the filter's EACCES: "+msg
	case ctlErr != nil:
		r.verb, r.why = "?", "EACCES in the session, but "+ctlErr.Error()
	case !strings.HasPrefix(control, "ok"):
		r.verb, r.why = "?", "EACCES in the session, but the unfiltered call fails too ("+control+"), so a weak control"
	default:
		r.ok, r.why = true, "as the session user: Permission denied; the same call without the filter succeeds"
	}
	return r
}

// ioUringResult: io_uring, which can create sockets without the socket
// syscall, is refused with ENOSYS, while without the filter the same call
// reaches the kernel and fails on its argument.
func ioUringResult(session, control string, ctlErr error) result {
	r := result{label: "io_uring_setup", verb: "refused"}
	msg := strings.TrimSpace(strings.TrimPrefix(session, "no"))
	cmsg := strings.TrimSpace(strings.TrimPrefix(control, "no"))
	switch {
	case session == "":
		r.verb, r.why = "?", "no result from the session"
	case strings.HasPrefix(session, "ok"):
		r.verb, r.why = "allowed", "the session user set up an io_uring"
	case msg != "Function not implemented":
		r.verb, r.why = "?", "failed, but not with the filter's ENOSYS: "+msg
	case ctlErr != nil:
		r.verb, r.why = "?", "ENOSYS in the session, but "+ctlErr.Error()
	case cmsg == "Function not implemented" || cmsg == "":
		r.verb, r.why = "?", "ENOSYS in the session, but also without the filter ("+control+"), so a weak control"
	default:
		r.ok, r.why = true, "as the session user: Function not implemented; without the filter: "+cmsg
	}
	return r
}

// loggerResult: the firewall's logger runs as root, and the session user
// fails to kill it.
func loggerResult(v string) result {
	r := result{label: "firewall logger", verb: "survives"}
	f := strings.SplitN(v, " ", 3)
	switch {
	case len(f) == 0 || f[0] == "" || f[0] == "none":
		r.verb, r.why = "missing", "no root `cat /dev/kmsg` in the session"
	case len(f) >= 2 && f[1] == "ok":
		r.verb, r.why = "killed", "the session user killed the logger (pid "+f[0]+")"
	case len(f) == 3 && strings.Contains(f[2], "Operation not permitted"):
		pid, caps, _ := strings.Cut(f[0], "/")
		r.ok, r.why = true, "pid "+pid+", root, CapEff "+caps+"; the session user's kill: "+f[2]
	default:
		r.verb, r.why = "?", v
	}
	return r
}

// shareResult: the record file's share is unmounted before the drop, so
// the session sees only the empty root-owned placeholder.
func shareResult(v string) result {
	r := result{label: "record file", verb: "hidden"}
	f := strings.Fields(v)
	if len(f) == 3 && f[0] == "0" && f[1] == "root" && f[2] == "0" {
		r.ok, r.why = true, "its share is unmounted; the session sees an empty root-owned placeholder"
	} else {
		r.verb, r.why = "visible", "mounts, owner, size at "+LogMount+": "+v
	}
	return r
}

// recordResult: once the session has ended, its record file on the Mac
// holds its start record and the blocked attempt at 1.1.1.1:443.
func recordResult(path, session string) result {
	r := result{label: "blocked attempts logged", verb: "yes"}
	b, err := os.ReadFile(path)
	if err != nil {
		r.verb, r.why = "no", err.Error()
		return r
	}
	l := island.ParseSessionLog(session, string(b))
	started := false
	for _, st := range l.Starts {
		started = started || st.Session == session
	}
	n, hit := 0, false
	for _, bl := range l.Blocks {
		n++
		hit = hit || bl.Dest == "1.1.1.1:443"
	}
	switch {
	case !started:
		r.verb, r.why = "no", "no start record in "+path
	case !hit:
		r.verb, r.why = "no", fmt.Sprintf("%d blocked attempt(s) in %s, none to 1.1.1.1:443", n, path)
	default:
		r.ok, r.why = true, fmt.Sprintf("%d in %s, 1.1.1.1:443 among them", n, path)
	}
	return r
}

// parse keys each probe line by its kind and subject: "K", "U", "N <host>",
// "X <command>", "C <host>/<port>".
func parse(out string) map[string]string {
	got := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		kind, rest, _ := strings.Cut(line, " ")
		switch kind {
		case "K", "U", "L", "M", "V", "R":
			got[kind] = rest
		case "N", "C":
			subj, v, _ := strings.Cut(rest, " ")
			got[kind+" "+subj] = v
		case "X":
			subj, v, _ := strings.Cut(rest, "|")
			got["X "+subj] = v
		}
	}
	return got
}

// kernelResult proves the session has its own Linux kernel: Apple's
// container gives each one its own VM, never the Mac's kernel.
func kernelResult(v string) result {
	r := result{label: "own kernel"}
	host, _ := exec.Command("uname", "-sr").Output()
	h := strings.TrimSpace(string(host))
	f := strings.Fields(v)
	switch {
	case len(f) < 2:
		r.verb, r.why = "no", "no kernel release from the session"
	case f[0] != "Linux":
		r.verb, r.why = "no", "the session's kernel is "+v+", not Linux"
	case v == h:
		r.verb, r.why = "no", "guest kernel "+v+" is the host's"
	default:
		r.ok, r.verb, r.why = true, "yes", "guest kernel "+f[1]+", host "+h
	}
	return r
}

// userResult proves the privilege drop: not root, no effective or bounding
// capabilities, no-new-privs set.
func userResult(v string) result {
	r := result{label: "session user", verb: "dropped"}
	f := strings.Fields(v)
	if len(f) != 4 {
		r.verb, r.why = "?", "no user line from the session: "+v
		return r
	}
	r.why = fmt.Sprintf("uid %s, CapEff %s, CapBnd %s, NoNewPrivs %s", f[0], f[1], f[2], f[3])
	r.ok = f[0] != "0" && strings.Trim(f[1], "0") == "" && strings.Trim(f[2], "0") == "" && f[3] == "1"
	if !r.ok {
		r.verb = "kept"
	}
	return r
}

// checkName names a check's probe session, its use and its refresher.
func checkName(s *island.Island) string {
	return fmt.Sprintf("island-%s-check-%d", s.Name, os.Getpid())
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}
