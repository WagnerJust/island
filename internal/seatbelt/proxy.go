package seatbelt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Proxy is the session's only way out: an HTTP proxy on localhost that
// tunnels CONNECT and forwards absolute-URI requests, and only for the
// routes' exact host:port. Each route's upstream is resolved on the host when
// the proxy starts, as the docker forwarders resolve theirs at `up`, and
// re-resolved while a session runs (refresh.go).
type Proxy struct {
	Addr string // 127.0.0.1:port

	ln     net.Listener
	srv    *http.Server
	routes map[string]string // "host:port", lowercased -> upstream ip:port; read with upstream
	rmu    sync.RWMutex      // guards routes' values, which the refresher changes
	debug  io.Writer
	sink   Sink
	rp     *httputil.ReverseProxy
	http   map[string]*httpRoute // http routes, terminated here (httproute.go)

	mu      sync.Mutex
	refused map[string]int
	passed  map[string]int
}

// Sink receives one event per proxy decision, in island.LogLine's terms:
// verdict "allow" or "block", dest the requested host:port.
type Sink func(t time.Time, verdict, dest, detail string)

// StartProxy resolves every route and starts listening. debug, if not nil,
// gets one line per request; sink, if not nil, gets every decision.
func StartProxy(routes []island.Route, debug io.Writer, sink Sink) (*Proxy, error) {
	table := map[string]string{}
	for _, r := range routes {
		up, err := island.Upstream(r)
		if err != nil {
			return nil, err
		}
		table[routeKey(r.Host, r.Port)] = up
	}
	p, err := listen(table, debug, sink)
	if err == nil {
		markHTTP(p, routes)
	}
	return p, err
}

// listen serves an already resolved route table.
func listen(table map[string]string, debug io.Writer, sink Sink) (*Proxy, error) {
	p := &Proxy{routes: table, debug: debug, sink: sink, refused: map[string]int{}, passed: map[string]int{}}
	p.rp = p.newForwarder()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p.ln, p.Addr = ln, ln.Addr().String()
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	go p.srv.Serve(ln)
	return p, nil
}

// Port is the port the proxy listens on.
func (p *Proxy) Port() int {
	_, port, _ := net.SplitHostPort(p.Addr)
	n, _ := strconv.Atoi(port)
	return n
}

// Upstreams maps each route's host:port to the address the proxy dials.
func (p *Proxy) Upstreams() map[string]string { return p.upstreams() }

// Close stops the proxy. Tunnels already open stay up until either end
// closes; they end with this process.
func (p *Proxy) Close() error {
	err := p.srv.Close()
	p.closeHTTP()
	if t, ok := p.rp.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Refused summarises the destinations the proxy turned away, most first.
func (p *Proxy) Refused() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ks []string
	for k := range p.refused {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool {
		if p.refused[ks[i]] != p.refused[ks[j]] {
			return p.refused[ks[i]] > p.refused[ks[j]]
		}
		return ks[i] < ks[j]
	})
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = fmt.Sprintf("%s (%d)", k, p.refused[k])
	}
	return out
}

func routeKey(host string, port int) string {
	return net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), strconv.Itoa(port))
}

// target normalises a request's destination to a route key.
func target(hostport, defaultPort string) (string, bool) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, defaultPort
	}
	n, err := strconv.Atoi(port)
	if err != nil || host == "" {
		return "", false
	}
	return routeKey(strings.Trim(host, "[]"), n), true
}

func (p *Proxy) note(kind, key string, ok bool) {
	if p.sink != nil {
		if ok {
			p.sink(time.Now(), "allow", key, kind+" via "+p.upstreamOf(key))
		} else {
			p.sink(time.Now(), "block", key, kind+": not a route")
		}
	}
	p.mu.Lock()
	if ok {
		p.passed[key]++
	} else {
		p.refused[key]++
	}
	p.mu.Unlock()
	if p.debug != nil {
		verdict := "refused"
		if ok {
			verdict = "-> " + p.upstreamOf(key)
		}
		fmt.Fprintf(p.debug, "island proxy: %s %s %s\n", kind, key, verdict)
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if r.URL.Host == "" || r.URL.Scheme != "http" {
		http.Error(w, "island proxy: only CONNECT and absolute http:// requests", http.StatusBadRequest)
		return
	}
	key, ok := target(r.URL.Host, "80")
	_, allowed := p.upstream(key)
	p.note(r.Method, key, ok && allowed)
	if !ok || !allowed {
		http.Error(w, "island proxy: "+r.URL.Host+" is not a route of this island", http.StatusForbidden)
		return
	}
	if p.refuseHTTP(w, key) {
		return
	}
	p.rp.ServeHTTP(w, r)
}

// connect tunnels to an allowed route. It dials before answering, so a 200
// means both legs are up; Check relies on that.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	key, ok := target(r.Host, "443")
	up, allowed := p.upstream(key)
	p.note("CONNECT", key, ok && allowed)
	if !ok || !allowed {
		http.Error(w, "island proxy: "+r.Host+" is not a route of this island", http.StatusForbidden)
		return
	}
	if h, isHTTP := p.http[key]; isHTTP {
		p.terminate(w, key, h)
		return
	}
	dst, err := net.DialTimeout("tcp", up, 10*time.Second)
	if err != nil {
		if p.sink != nil {
			p.sink(time.Now(), "allow", key, "CONNECT via "+up+" failed: "+err.Error())
		}
		http.Error(w, "island proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		dst.Close()
		http.Error(w, "island proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	src, buf, err := hj.Hijack()
	if err != nil {
		dst.Close()
		return
	}
	if _, err := src.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		src.Close()
		dst.Close()
		return
	}
	go func() {
		// Bytes the client sent after the CONNECT headers are already in buf.
		io.Copy(dst, buf)
		closeWrite(dst)
	}()
	io.Copy(src, dst)
	closeWrite(src)
	src.Close()
	dst.Close()
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		tc.CloseWrite()
	}
}

// newForwarder relays an absolute-URI request to its route's upstream. The
// transport dials only through the route table and never through a proxy of
// its own, whatever the host environment says.
func (p *Proxy) newForwarder() *httputil.ReverseProxy {
	d := &net.Dialer{Timeout: 10 * time.Second}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.Host = pr.In.Host
		},
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				key, _ := target(addr, "80")
				up, ok := p.upstream(key)
				if !ok {
					return nil, fmt.Errorf("%s is not a route", addr)
				}
				return d.DialContext(ctx, "tcp", up)
			},
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 0, // a model may think for minutes
		},
		FlushInterval: -1, // stream: model servers answer with server-sent events
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "island proxy: "+err.Error(), http.StatusBadGateway)
		},
	}
}
