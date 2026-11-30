package seatbelt

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// A seatbelt session's proxy resolves each route once, when it starts, and
// lives in the session's own process for as long as the session does. So
// its refresher is a goroutine there, and a "recreation" only re-points the
// route's entry in the proxy's table: tunnels already open keep the address
// they dialled, and nothing is cut. Each session has its own proxy, so
// there is nothing to share and nothing to lock.

// upstream is the address the proxy dials for a route key, if it is one.
func (p *Proxy) upstream(key string) (string, bool) {
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	up, ok := p.routes[key]
	return up, ok
}

func (p *Proxy) upstreamOf(key string) string {
	up, _ := p.upstream(key)
	return up
}

// upstreams is a copy of the route table.
func (p *Proxy) upstreams() map[string]string {
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	out := make(map[string]string, len(p.routes))
	for k, v := range p.routes {
		out[k] = v
	}
	return out
}

// setUpstream re-points an existing route, and drops the idle keep-alive
// connections that still go to the old address. It never adds a route.
func (p *Proxy) setUpstream(key, up string) bool {
	p.rmu.Lock()
	_, ok := p.routes[key]
	if ok {
		p.routes[key] = up
	}
	p.rmu.Unlock()
	if ok && p.rp != nil {
		if t, isT := p.rp.Transport.(*http.Transport); isT {
			t.CloseIdleConnections()
		}
	}
	return ok
}

type proxySeam struct{ p *Proxy }

func (s proxySeam) Current(r island.Route) string { return s.p.upstreamOf(routeKey(r.Host, r.Port)) }

func (s proxySeam) Recreate(r island.Route, up string) error {
	if !s.p.setUpstream(routeKey(r.Host, r.Port), up) {
		return fmt.Errorf("%s is not a route of this proxy", routeKey(r.Host, r.Port))
	}
	return nil
}

// refreshRoutes re-resolves the proxy's routes every RefreshEvery until the
// returned stop is called. stop doesn't wait for a lookup in flight: the
// session is ending, and its process with it.
func refreshRoutes(p *Proxy, routes []island.Route) (stop func()) {
	if len(routes) == 0 {
		return func() {}
	}
	f := &island.Refresher{
		Routes: routes, Seam: proxySeam{p}, Lookup: net.LookupHost,
		Lock: func() (func(), error) { return func() {}, nil },
		Say: func(msg string) {
			// The session owns the terminal, which may be in raw mode.
			fmt.Fprintf(os.Stderr, "\r\nisland: %s\r\n", msg)
		},
		Effect: "the proxy dials the new address from now on; tunnels already open are unaffected",
	}
	t := time.NewTicker(island.RefreshEvery)
	done := make(chan struct{})
	go f.Run(t.C, done)
	return func() {
		t.Stop()
		close(done)
	}
}
