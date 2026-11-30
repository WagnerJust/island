package island

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Blocked attempts on docker.
//
// A docker session sits on an --internal network. A connect to anything but
// that network fails at the route lookup, before a packet exists, so nothing
// could record it. So each session runs in the network namespace of a
// sidecar: the sidecar is created first, on the internal network, and the
// session joins it with --network container:<sidecar>. The sidecar is the
// only container with NET_ADMIN. It loads nftables rules that leave loopback
// and the internal network alone, log each new attempt to anywhere else
// through NFLOG, and reject it (tcp reset, icmp port unreachable). Only then
// does it add an on-link default route, so those attempts reach the rules
// instead of failing at the route lookup. tcpdump, as an unprivileged user,
// writes the logged packets to the session's pcap file in the state dir.
//
// Under krun the VMM makes the guest's connections in the container's
// network namespace (TSI), which is the sidecar's, so the same rules see
// them. A firewall inside the guest would not (ADR 0003).
//
// The session doesn't share the sidecar's PID namespace: crun's krun handler
// refuses to join one ("unshare: Invalid argument"). A watcher on the host
// ties their lives together instead (watchScript), and Up removes any
// sidecar whose session is gone (sweepSidecars).

// sidecarDockerfile builds the sidecar image: Alpine by digest, and its own
// nftables and tcpdump at exact versions. apk checks every package against
// the signing keys in that pinned base, so the packages are Alpine's own.
// Alpine keeps only a branch's latest revision, so a pin that has been
// superseded fails the build rather than installing something else; bump it
// from `apk policy nftables tcpdump` in the base image. The image is built
// on each host the first time a session needs it.
const sidecarDockerfile = `FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache nftables=1.1.6-r1 tcpdump=4.99.6-r1 \
 && adduser -D -H -u 64999 -s /sbin/nologin islandlog
`

// SidecarImage is tagged by its Dockerfile's hash, so a change rebuilds it.
var SidecarImage = func() string {
	h := sha256.Sum256([]byte(sidecarDockerfile))
	return "island-sidecar:" + hex.EncodeToString(h[:6])
}()

// sidecarMax bounds a session's pcap file. With the rules' snaplens (96
// bytes for an attempt, 160 for a lookup) a record is at most about 230
// bytes, so 16000 of them stay under 4 MiB. After that the sidecar keeps
// rejecting, and stops logging.
const sidecarMax = 16000

// sidecarScript runs as the sidecar's process 1. Besides the attempts, its
// rules log every query to docker's resolver (by conntrack's original port:
// docker redirects 127.0.0.11:53 to another port first), because a name
// that isn't a route never resolves, so it never becomes a packet to log. It refuses to start (and so
// the session runs without it) unless every step works, and it prints
// "ready" only once tcpdump is listening. queue-threshold 1 sends each
// logged packet to tcpdump at once: by default the kernel batches them for
// up to a second, and a packet the host sent has no kernel timestamp, so
// each would be stamped when read, and the last second's lost at exit. If tcpdump dies other than by
// reaching sidecarMax, the sidecar exits, and the watcher stops the session.
const sidecarScript = `set -u
max=$1
nets=$(ip -4 route show scope link | awk '{print $1}' | paste -sd, -)
[ -n "$nets" ] || { echo "sidecar: no on-link IPv4 network" >&2; exit 1; }
nft -f - <<EOF || exit 1
table ip island {
  chain out {
    type filter hook output priority 0; policy accept;
    oifname "lo" ct direction original ct original proto-dst 53 limit rate 20/second burst 40 packets log group 7 snaplen 160 queue-threshold 1
    oifname "lo" accept
    ip daddr { $nets } accept
    ct state established,related accept
    limit rate 20/second burst 40 packets log group 7 snaplen 96 queue-threshold 1
    meta l4proto tcp reject with tcp reset
    reject
  }
}
EOF
ip route add default dev eth0 || exit 1
tcpdump -i nflog:7 -n -U -c "$max" -Z islandlog -w /log 2>/tmp/tcpdump &
td=$!
i=0
until grep -q 'listening on' /tmp/tcpdump; do
  [ -d /proc/$td ] || { cat /tmp/tcpdump >&2; exit 1; }
  i=$((i+1))
  [ $i -lt 200 ] || { echo "sidecar: tcpdump isn't listening" >&2; exit 1; }
  sleep 0.05
done
echo ready
wait $td
if grep -q "^$max packets captured" /tmp/tcpdump; then
  echo "sidecar: logged $max attempts; later ones are rejected but not logged"
  while :; do sleep 3600; done
fi
cat /tmp/tcpdump >&2
exit 1
`

// watchScript runs on the host, in its own session so the terminal's signals
// don't reach it, for as long as the sidecar lives. Arguments: the session
// container ("" for check's probes), the sidecar, the record file for the
// end record, and the client's pid (this process, which becomes docker).
//
//   - It waits for the session container to be running. If the client exits
//     first, the session never started, or was over before it was seen.
//   - Then it waits for the session or the sidecar to exit, or the client to
//     die. A dead client stops the session: a krun session would otherwise
//     outlive its terminal. A sidecar that went first stops the session too,
//     because nothing would log it.
//   - Then, after a second for tcpdump to write the last attempts, it
//     removes the sidecar and writes the end record.
const watchScript = `sess=$1 sc=$2 rec=$3 client=$4
d=$(mktemp -d) || exit 1
if [ -n "$sess" ]; then
  i=0
  until [ "$(docker inspect --format '{{.State.Running}}' "$sess" 2>/dev/null)" = true ]; do
    i=$((i+1))
    if [ $i -gt 1200 ] || ! kill -0 "$client" 2>/dev/null; then sess=; break; fi
    sleep 0.1
  done
fi
[ -z "$sess" ] || ( docker wait "$sess" >/dev/null 2>&1; : > "$d/end" ) &
( docker wait "$sc" >/dev/null 2>&1; : > "$d/end" ) &
gone=
while [ ! -e "$d/end" ]; do
  if [ -z "$gone" ] && ! kill -0 "$client" 2>/dev/null; then
    gone=1
    if [ -n "$sess" ]; then docker stop -t 10 "$sess" >/dev/null 2>&1 & else : > "$d/end"; fi
  fi
  sleep 1
done
[ -z "$sess" ] || docker stop -t 10 "$sess" >/dev/null 2>&1
sleep 1 # tcpdump writes the session's last attempts
docker rm -f "$sc" >/dev/null 2>&1
[ -z "$rec" ] || printf 'end %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >> "$rec"
rm -rf "$d"
`

// Sidecar is one session's network namespace owner.
type Sidecar struct {
	Name, IP string
	Started  time.Time
	Pcap     string // the capture of its blocked attempts, in the state dir
}

func sidecarName(session string) string { return session + "-net" }

// ensureSidecarImage builds SidecarImage if this host doesn't have it.
func ensureSidecarImage() error {
	if _, err := docker("image", "inspect", SidecarImage); err == nil {
		return nil
	}
	fmt.Fprintf(os.Stderr, "island: building %s (once per host)\n", SidecarImage)
	cmd := exec.Command("docker", "build", "-q", "-t", SidecarImage, "-")
	cmd.Stdin = strings.NewReader(sidecarDockerfile)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building %s: %s", SidecarImage, strings.TrimSpace(string(out)))
	}
	return nil
}

// StartSidecar starts the sidecar a session or check's probes join, waits
// until its rules are loaded and its logger listens, writes the start
// record, and starts the watcher. kind is "session" or "check".
func (s *Island) StartSidecar(session, kind string) (*Sidecar, error) {
	if err := ensureSidecarImage(); err != nil {
		return nil, err
	}
	rec, err := s.SessionLogPath(session)
	if err != nil {
		return nil, err
	}
	pcap := strings.TrimSuffix(rec, ".log") + ".pcap"
	// tcpdump writes it as an unprivileged user inside the sidecar. The
	// sessions dir is 0700, so no other user on the host can reach it.
	if err := os.WriteFile(pcap, nil, 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(pcap, 0o666); err != nil {
		return nil, err
	}
	name := sidecarName(session)
	args := []string{"run", "-d", "--name", name, "--network", s.Network()}
	args = append(args, s.dnsArgs()...)
	args = append(args,
		"--label", "island="+s.Name, "--label", "island.role=sidecar",
		"--label", "island.session="+session, "--label", "island.kind="+kind,
		"--cap-drop=ALL", "--cap-add=NET_ADMIN", "--cap-add=SETUID", "--cap-add=SETGID",
		"--security-opt", "no-new-privileges",
		"--log-driver", "local", "--log-opt", "max-size=1m",
		"--mount", "type=bind,src="+pcap+",dst=/log",
		"--entrypoint", "sh", SidecarImage, "-c", sidecarScript, "sidecar", strconv.Itoa(sidecarMax))
	if _, err := docker(args...); err != nil {
		return nil, err
	}
	fail := func(err error) (*Sidecar, error) {
		docker("rm", "-f", name)
		return nil, err
	}
	for i := 0; ; i++ {
		out, _ := dockerLogs(name)
		if strings.Contains(out, "ready\n") {
			break
		}
		running, _ := docker("inspect", "--format", "{{.State.Running}}", name)
		if running != "true" || i == 150 {
			return fail(fmt.Errorf("sidecar %s didn't start: %s", name, strings.TrimSpace(out)))
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, err := docker("inspect", "--format", `{{.State.StartedAt}} {{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`, name)
	f := strings.Fields(out)
	if err != nil || len(f) < 2 {
		return fail(fmt.Errorf("sidecar %s has no address: %v", name, err))
	}
	started, err := time.Parse(time.RFC3339Nano, f[0])
	if err != nil {
		return fail(err)
	}
	sc := &Sidecar{Name: name, IP: f[1], Started: started, Pcap: pcap}
	if err := appendLine(rec, fmt.Sprintf("start %s %s %s", started.UTC().Format(time.RFC3339Nano), session, sc.IP)); err != nil {
		return fail(err)
	}
	sess := session
	if kind != "session" {
		sess = ""
	}
	w := exec.Command("sh", "-c", watchScript, "sh", sess, name, rec, strconv.Itoa(os.Getpid()))
	w.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := w.Start(); err != nil {
		return fail(fmt.Errorf("starting the sidecar's watcher: %w", err))
	}
	w.Process.Release()
	return sc, nil
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Sidecar sweep bounds: a session's sidecar is ready before its session
// starts, and the session is running within seconds, so one older than
// sweepSession with no session has lost its watcher. Check's sidecars live
// for the check's length.
const (
	sweepSession = 2 * time.Minute
	sweepCheck   = 15 * time.Minute
)

// sweepSidecars removes this island's sidecars that have stopped, or whose
// session is gone and whose watcher should have removed them. It's the
// backstop for a watcher that died.
func (s *Island) sweepSidecars(now time.Time) {
	out, err := docker("ps", "-a", "--filter", "label=island="+s.Name, "--filter", "label=island.role=sidecar", "--format",
		`{{.Names}}	{{.Label "island.session"}}	{{.Label "island.kind"}}	{{.State}}	{{.CreatedAt}}`)
	if err != nil || out == "" {
		return
	}
	running, _ := docker("ps", "--filter", "label=island="+s.Name, "--filter", "label=island.role=session", "--format", "{{.Names}}")
	live := map[string]bool{}
	for _, n := range strings.Fields(running) {
		live[n] = true
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 5 {
			continue
		}
		created, _ := time.Parse("2006-01-02 15:04:05 -0700 MST", f[4])
		if staleSidecar(f[2], f[3], live[f[1]], now.Sub(created)) {
			docker("rm", "-f", f[0])
		}
	}
}

// staleSidecar says whether a sidecar in state, of kind, aged age, should go.
func staleSidecar(kind, state string, sessionRunning bool, age time.Duration) bool {
	switch {
	case state != "running" && state != "created":
		return true
	case kind == "check":
		return age > sweepCheck
	default:
		return !sessionRunning && age > sweepSession
	}
}

// removeSidecars removes every sidecar of the island, for Down.
func (s *Island) removeSidecars() {
	names, _ := s.containers("sidecar")
	for _, n := range names {
		docker("rm", "-f", n)
	}
}

// pcap link type for Linux netfilter log messages, and the NFLOG attribute
// that holds the packet.
const (
	linkNFLOG     = 239
	nflogPayload  = 9
	pcapHeaderLen = 24
)

// ParseNflogPcap reads a sidecar's capture: a pcap file of the packets its
// rules logged, one per new attempt. A record cut short, as the last one of
// a file being written can be, ends the read. A retransmitted packet of the
// same attempt is dropped.
func ParseNflogPcap(session string, b []byte) []Blocked {
	if len(b) < pcapHeaderLen {
		return nil
	}
	var bo binary.ByteOrder
	nano := false
	for _, o := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		switch o.Uint32(b) {
		case 0xa1b2c3d4:
			bo = o
		case 0xa1b23c4d:
			bo, nano = o, true
		}
	}
	if bo == nil || bo.Uint32(b[20:]) != linkNFLOG {
		return nil
	}
	var out []Blocked
	seen := map[string]bool{}
	for off := pcapHeaderLen; off+16 <= len(b); {
		sec, frac, n := bo.Uint32(b[off:]), bo.Uint32(b[off+4:]), int(bo.Uint32(b[off+8:]))
		off += 16
		if n < 0 || off+n > len(b) {
			break
		}
		rec := b[off : off+n]
		off += n
		if !nano {
			frac *= 1000
		}
		t := time.Unix(int64(sec), int64(frac)).UTC()
		// The TLVs are in the capturing host's byte order, which is the file's.
		dest, proto, key, ok := parseIPv4(nflogPacket(rec, bo))
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		detail := "sidecar: " + proto
		if proto == "dns" {
			detail = "sidecar: looked up, and no route has that name"
		}
		out = append(out, Blocked{Time: t, Session: session, Dest: dest, Detail: detail})
	}
	return out
}

// dropRouteLookups removes the lookups of route names, which resolve, and of
// a name already looked up with a search domain added, which is the same
// attempt.
func dropRouteLookups(bs []Blocked, routes []Route) []Blocked {
	route := map[string]bool{}
	for _, r := range routes {
		route[strings.ToLower(r.Host)] = true
	}
	var out []Blocked
	asked := map[string][]string{} // session -> names looked up
	for _, b := range bs {
		if b.Detail != "sidecar: looked up, and no route has that name" {
			out = append(out, b)
			continue
		}
		name := b.Dest
		if route[name] {
			continue
		}
		dup := false
		for _, n := range asked[b.Session] {
			dup = dup || strings.HasPrefix(name, n+".")
		}
		for r := range route {
			dup = dup || strings.HasPrefix(name, r+".")
		}
		if !dup {
			asked[b.Session] = append(asked[b.Session], name)
			out = append(out, b)
		}
	}
	return out
}

// nflogPacket finds the packet in one NFLOG record: a 4-byte header, then
// TLVs of length (header included) and type, each padded to 4 bytes.
func nflogPacket(rec []byte, bo binary.ByteOrder) []byte {
	for off := 4; off+4 <= len(rec); {
		l, typ := int(bo.Uint16(rec[off:])), bo.Uint16(rec[off+2:])
		if l < 4 || off+l > len(rec) {
			return nil
		}
		if typ == nflogPayload {
			return rec[off+4 : off+l]
		}
		off += (l + 3) &^ 3
	}
	return nil
}

// parseIPv4 names an IPv4 packet's destination and protocol, and a key that
// is the same for every packet of one attempt.
func parseIPv4(p []byte) (dest, proto, key string, ok bool) {
	if len(p) < 20 || p[0]>>4 != 4 {
		return "", "", "", false
	}
	ihl := int(p[0]&0x0f) * 4
	src, dst := net.IP(p[12:16]).String(), net.IP(p[16:20]).String()
	dest = dst
	// The rules log only lookups on loopback.
	if net.IP(p[16:20]).IsLoopback() {
		name, ok := dnsQuestion(p, ihl)
		return name, "dns", "dns " + name, ok
	}
	switch p[9] {
	case 6, 17:
		proto = map[byte]string{6: "tcp", 17: "udp"}[p[9]]
		if len(p) < ihl+4 {
			return "", "", "", false
		}
		sport, dport := binary.BigEndian.Uint16(p[ihl:]), binary.BigEndian.Uint16(p[ihl+2:])
		dest = net.JoinHostPort(dst, strconv.Itoa(int(dport)))
		return dest, proto, fmt.Sprintf("%s %s %d %d %s", proto, src, sport, dport, dst), true
	case 1:
		proto = "icmp"
	default:
		proto = "ip proto " + strconv.Itoa(int(p[9]))
	}
	// Without ports, every packet is its own attempt.
	return dest, proto, fmt.Sprintf("%s %s %s %x", proto, src, dst, p[4:6]), true
}

// dnsQuestion is the name a DNS query over UDP or TCP asks for, lowercased.
// A TCP segment without a query (the handshake) has none.
func dnsQuestion(p []byte, ihl int) (string, bool) {
	var msg []byte
	switch p[9] {
	case 17:
		if len(p) < ihl+8 {
			return "", false
		}
		msg = p[ihl+8:]
	case 6:
		if len(p) < ihl+13 {
			return "", false
		}
		off := ihl + int(p[ihl+12]>>4)*4
		if len(p) < off+2 {
			return "", false
		}
		msg = p[off+2:] // after the length prefix
	default:
		return "", false
	}
	// A header of 12 bytes, a query (QR clear) with one question or more.
	if len(msg) < 12 || msg[2]&0x80 != 0 || binary.BigEndian.Uint16(msg[4:]) == 0 {
		return "", false
	}
	var labels []string
	for off := 12; ; {
		if off >= len(msg) {
			return "", false // cut off by the snaplen
		}
		n := int(msg[off])
		if n == 0 {
			break
		}
		if n > 63 || off+1+n > len(msg) {
			return "", false
		}
		labels = append(labels, string(msg[off+1:off+1+n]))
		off += 1 + n
	}
	if len(labels) == 0 {
		return "", false
	}
	return strings.ToLower(strings.Join(labels, ".")), true
}

// readSidecarBlocks reads every sidecar capture in the sessions dir.
func readSidecarBlocks(dir string) ([]Blocked, error) {
	ps, _ := filepath.Glob(filepath.Join(dir, "sessions", "*.pcap"))
	var out []Blocked
	for _, p := range ps {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, ParseNflogPcap(strings.TrimSuffix(filepath.Base(p), ".pcap"), b)...)
	}
	return out, nil
}

// checkLogged proves the check's sidecar logged its probes' blocked
// attempts: every control must be in its capture, a control by address as
// its address and port, and the control by name, which never resolves, as
// its lookup.
func (s *Island) checkLogged(sc *Sidecar, scErr error) (bool, string) {
	if scErr != nil {
		return false, scErr.Error()
	}
	var want []string
	for _, p := range s.Probes() {
		host, _, _ := net.SplitHostPort(p.Target)
		switch {
		case p.Want:
		case net.ParseIP(host) != nil:
			want = append(want, p.Target)
		default:
			want = append(want, host)
		}
	}
	var missing []string
	var got []Blocked
	// tcpdump writes each packet as it comes; allow it a moment.
	for i := 0; i < 20; i++ {
		b, err := os.ReadFile(sc.Pcap)
		if err != nil {
			return false, err.Error()
		}
		got = dropRouteLookups(ParseNflogPcap(sc.Name, b), s.Routes)
		seen := map[string]bool{}
		for _, g := range got {
			seen[g.Dest] = true
		}
		missing = missing[:0]
		for _, w := range want {
			if !seen[w] {
				missing = append(missing, w)
			}
		}
		if len(missing) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(missing) > 0 {
		return false, fmt.Sprintf("%s not in %s (%d logged)", strings.Join(missing, ", "), sc.Pcap, len(got))
	}
	return true, fmt.Sprintf("%d in %s, %s among them", len(got), sc.Pcap, strings.Join(want, ", "))
}
