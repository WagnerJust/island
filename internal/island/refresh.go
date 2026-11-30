package island

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Upstream refresh (ADR 0009).
//
// A route's upstream is resolved on the host and baked into its forwarder,
// so when a host's address changes the forwarder dials a dead
// address until something recreates it. While a session runs, a refresher
// on the host re-resolves each route on a timer and has the forwarder
// recreated when, and only when, its address has stopped being an answer.

// RefreshEvery is how often a refresher re-resolves the routes.
const RefreshEvery = 30 * time.Second

// ConfirmAfter is how many successful lookups in a row must lack a
// forwarder's address before it is recreated. One stray answer, or a
// resolver that briefly loses a record, then costs nothing; a real move
// costs up to ConfirmAfter*RefreshEvery of failed connections.
const ConfirmAfter = 2

// upstreamAddrs is every usable address for a route's upstream, IPv4 first,
// resolved with lookup on the host. Loopback answers are dropped: see
// Upstream, which dials the first of these.
func upstreamAddrs(r Route, lookup func(string) ([]string, error)) ([]string, error) {
	name, _ := r.upstreamTarget()
	var addrs []string
	if ip := net.ParseIP(name); ip != nil {
		addrs = []string{name}
	} else {
		var err error
		if addrs, err = lookup(name); err != nil {
			return nil, fmt.Errorf("resolving %s on the host: %w (is it up and reachable from this host?)", name, err)
		}
	}
	var usable []string
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil && !ip.IsLoopback() {
			usable = append(usable, a)
		}
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("%s resolves only to loopback (%s) here, which inside a forwarder is the forwarder itself; "+
			"set \"upstream\" on the route to a name or address reachable from a container, such as its fully qualified name", name, strings.Join(addrs, ", "))
	}
	sort.SliceStable(usable, func(i, j int) bool { // IPv4 first: docker's bridge has no IPv6 by default
		return net.ParseIP(usable[i]).To4() != nil && net.ParseIP(usable[j]).To4() == nil
	})
	return usable, nil
}

// answered reports whether up, an "ip:port" a forwarder dials, is still one
// of the answers for port.
func answered(up string, port int, answers []string) bool {
	h, p, err := net.SplitHostPort(up)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	ip := net.ParseIP(h)
	for _, a := range answers {
		if ip != nil && ip.Equal(net.ParseIP(a)) {
			return true
		}
	}
	return false
}

// UpstreamAnswered reports whether a forwarder dialling up for r is still
// correct: up's address is among r's answers now. A name with several
// addresses, or whose answers rotate, keeps its forwarder. A failed lookup
// reports false, as an exact comparison with a failed lookup would.
func UpstreamAnswered(up string, r Route) bool {
	answers, err := upstreamAddrs(r, lookupHost)
	return err == nil && answered(up, r.UpstreamPort(), answers)
}

// UpLabelAnswered is UpstreamAnswered for a forwarder that serves several
// ports of one host, labelled in UpLabel's form: every route has its port in
// the label, the label has no other ports, and each address is answered.
func UpLabelAnswered(label string, routes []Route) bool {
	up := ParseUpLabel(label)
	if len(routes) == 0 || len(up) != len(routes) {
		return false
	}
	for _, r := range routes {
		u, ok := up[r.Port]
		if !ok || !UpstreamAnswered(u, r) {
			return false
		}
	}
	return true
}

// upstreamTarget is the name (or address) and port a route's forwarder
// dials: Host and Port, unless Upstream names another host, another port
// ("host:port", "[v6]:port") or both.
func (r Route) upstreamTarget() (string, int) {
	if r.Upstream == "" {
		return r.Host, r.Port
	}
	if h, p, err := net.SplitHostPort(r.Upstream); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			return h, n
		}
	}
	return r.Upstream, r.Port
}

// UpstreamPort is the port the route's forwarder dials.
func (r Route) UpstreamPort() int {
	_, p := r.upstreamTarget()
	return p
}

// validUpstream rejects an Upstream whose port part isn't a port.
func (r Route) validUpstream() error {
	if r.Upstream == "" || net.ParseIP(r.Upstream) != nil {
		return nil
	}
	if _, p, err := net.SplitHostPort(r.Upstream); err == nil {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("route %s: upstream %q: %q is not a port", r.Host, r.Upstream, p)
		}
	}
	return nil
}

// lookupHost is the host's resolver; tests replace it.
var lookupHost = net.LookupHost

// Decision is what Decide concluded about one route's forwarder.
type Decision struct {
	Recreate bool
	// Up is the address to dial when Recreate: the preferred fresh answer.
	Up string
	// Absent is the count to pass to the next Decide for this route.
	Absent int
	Why    string
}

// Decide is the refresher's rule for one route, given the address its
// forwarder dials (current, "" when there is no running forwarder), the
// fresh answers for the route's upstream or the lookup's error, and how many
// successful lookups in a row have already lacked current (absent).
//
//   - No running forwarder: keep. Creating one is up's job.
//   - The lookup failed or found nothing usable: keep, and don't count it.
//     A resolver hiccup must never tear down a working forwarder.
//   - current is among the answers, in any position: keep, and reset.
//   - current is missing: count it; at ConfirmAfter, recreate to dial the
//     first answer.
func Decide(current string, port int, answers []string, lookupErr error, absent int) Decision {
	switch {
	case current == "":
		return Decision{Why: "no running forwarder"}
	case lookupErr != nil || len(answers) == 0:
		return Decision{Absent: absent, Why: "lookup failed; kept"}
	case answered(current, port, answers):
		return Decision{Why: "still answered"}
	case absent+1 < ConfirmAfter:
		return Decision{Absent: absent + 1, Why: "not answered; waiting for confirmation"}
	}
	return Decision{Recreate: true, Up: net.JoinHostPort(answers[0], strconv.Itoa(port)), Why: "not answered " + strconv.Itoa(absent+1) + " times in a row"}
}

// RouteSeam is how a refresher sees and changes one backend's forwarders.
type RouteSeam interface {
	// Current is the "ip:port" r's forwarder dials, as recorded when it was
	// made, or "" when it has no running forwarder.
	Current(r Route) string
	// Recreate makes r's forwarder dial a fresh upstream; up is what Decide
	// chose. It is called with the refresher's lock held. A backend that
	// re-resolves for itself may dial a different answer: the refresher
	// reports what Current says afterwards.
	Recreate(r Route, up string) error
}

// Refresher re-resolves an island's routes and keeps its forwarders'
// upstreams current. Several may run at once, one per session: Lock
// serialises their recreations, and each re-reads the forwarder under it,
// so a forwarder another refresher already fixed is left alone.
type Refresher struct {
	Routes []Route
	Seam   RouteSeam
	// Lookup resolves a name on the host.
	Lookup func(string) ([]string, error)
	// Lock takes the lock shared with every other refresher of these
	// forwarders, and with up, and returns its release.
	Lock func() (func(), error)
	// Say reports a recreation, or why one didn't happen.
	Say func(string)
	// Effect ends a recreation's report: what it did to open connections.
	Effect string

	absent map[string]int
	said   map[string]string
}

// Run ticks until done is closed or ticks ends.
func (f *Refresher) Run(ticks <-chan time.Time, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			select {
			case <-done: // a tick and done together: done wins
				return
			default:
			}
			f.Tick()
		}
	}
}

// Tick re-resolves every route once and recreates what Decide says to.
func (f *Refresher) Tick() {
	if f.absent == nil {
		f.absent, f.said = map[string]int{}, map[string]string{}
	}
	type pending struct {
		r       Route
		answers []string
		d       Decision
	}
	before := map[string]string{}
	var todo []pending
	for _, r := range f.Routes {
		key := routeKey(r)
		answers, err := upstreamAddrs(r, f.Lookup)
		cur := f.Seam.Current(r)
		before[key] = cur
		d := Decide(cur, r.UpstreamPort(), answers, err, f.absent[key])
		f.absent[key] = d.Absent
		if d.Recreate {
			todo = append(todo, pending{r, answers, d})
		}
	}
	if len(todo) == 0 {
		return
	}
	unlock, err := f.Lock()
	if err != nil {
		f.once("lock", "not refreshing routes: "+err.Error())
		return
	}
	for _, p := range todo {
		key := routeKey(p.r)
		// Another session's refresher, or an up, may have got here first.
		if cur := f.Seam.Current(p.r); cur == "" || answered(cur, p.r.UpstreamPort(), p.answers) {
			continue
		}
		if err := f.Seam.Recreate(p.r, p.d.Up); err != nil {
			f.once(key, fmt.Sprintf("route %s: upstream %s no longer resolves (now %s), but %v", key, before[key], p.d.Up, err))
		}
	}
	unlock()
	// Report every forwarder that changed, not only those asked for: a
	// backend's recreation may fix more than one route at a time.
	for _, r := range f.Routes {
		key := routeKey(r)
		if after := f.Seam.Current(r); after != before[key] && after != "" && before[key] != "" {
			f.absent[key] = 0
			delete(f.said, key)
			f.Say(fmt.Sprintf("route %s: upstream moved from %s to %s; %s", key, before[key], after, f.Effect))
		}
	}
}

// once says msg unless it is what was last said under key.
func (f *Refresher) once(key, msg string) {
	if f.said[key] == msg {
		return
	}
	f.said[key] = msg
	f.Say(msg)
}

func routeKey(r Route) string { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }
