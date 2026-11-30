package seatbelt

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
	"github.com/WagnerJust/island/internal/island"
)

// HTTP routes under seatbelt (ADR 0008).
//
// The proxy is already Go, in this process, so an http route needs no
// forwarder of its own: a CONNECT to one is answered here, by terminating
// TLS with the route's leaf certificate and serving the request with
// httpfwd, rather than by a tunnel. The secret is read per request from
// its copy in the state dir, under the home directory the profile denies.
//
// The session runs as the same user as this process, so the secret's
// safety here also rests on the profile denying inspection of processes
// outside the island. Check probes that (the proxy's memory, its
// environment) rather than assuming it. A secret from an environment
// variable is refused: this process's environment is where it would sit.

// httpRoute is one http route in the proxy. A nil one is a route marked
// http that was never set up: its CONNECTs are refused, never tunnelled.
type httpRoute struct {
	fwd *httpfwd.Forwarder
	srv *http.Server
	ln  *connListener
}

// markHTTP records which routes are http, before anything else can tunnel
// them.
func markHTTP(p *Proxy, routes []island.Route) {
	for _, r := range routes {
		if r.IsHTTP() {
			if p.http == nil {
				p.http = map[string]*httpRoute{}
			}
			p.http[routeKey(r.Host, r.Port)] = nil
		}
	}
}

// enableHTTP sets up every http route for a session with layout l and
// temp dir dir, and returns what it adds to the session's environment.
func (p *Proxy) enableHTTP(s *island.Island, l *layout, dir string) ([]string, error) {
	routes := s.HTTPRoutes()
	if len(routes) == 0 {
		return nil, nil
	}
	state, err := s.StateDir()
	if err != nil {
		return nil, err
	}
	for _, r := range routes {
		if r.Inject.Env != "" {
			return nil, fmt.Errorf("route %s:%d: under seatbelt the session runs as you, beside this process, whose environment would hold "+
				"$%s; use inject.file instead", r.Host, r.Port, r.Inject.Env)
		}
		files, err := s.PrepareHTTPRoute(r, time.Now())
		if err != nil {
			return nil, err
		}
		src := r.Inject.File
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(src, "~/") {
			src = filepath.Join(home, src[2:])
		}
		for _, g := range []string{src, filepath.Join(state, "http"), files.CAKey, files.Secret, files.LeafKey} {
			if readable(g, l) {
				return nil, fmt.Errorf("route %s:%d: the session could read %s; keep secrets and the state dir outside every mount", r.Host, r.Port, g)
			}
		}
		leaf, err := tls.LoadX509KeyPair(files.Leaf, files.LeafKey)
		if err != nil {
			return nil, err
		}
		key := routeKey(r.Host, r.Port)
		var log io.Writer = io.Discard
		if p.debug != nil {
			log = p.debug
		}
		// Roots nil: this process verifies the upstream as the Mac does.
		f, err := httpfwd.New(httpfwd.Config{Host: r.Host, Port: r.Port, Upstream: p.routes[key],
			Header: r.Inject.Header, Prefix: r.Inject.Prefix, Secret: httpfwd.FileSecret(files.Secret), Log: log})
		if err != nil {
			return nil, err
		}
		p.addHTTP(key, f, leaf)
	}
	bundle, err := s.WriteHTTPBundle()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(bundle)
	if err != nil {
		return nil, err
	}
	// The session's own copy, in its temp dir: the profile denies the
	// state dir. The session may write it, which changes only its own trust.
	ca := filepath.Join(dir, "http-ca.crt")
	if err := os.WriteFile(ca, b, 0o644); err != nil {
		return nil, err
	}
	var env []string
	for _, k := range island.CAEnv {
		env = append(env, k+"="+ca)
	}
	return env, nil
}

// addHTTP serves an http route behind key with f and leaf.
func (p *Proxy) addHTTP(key string, f *httpfwd.Forwarder, leaf tls.Certificate) {
	ln := newConnListener()
	srv := f.Server(leaf)
	go srv.ServeTLS(ln, "", "")
	if p.http == nil {
		p.http = map[string]*httpRoute{}
	}
	p.http[key] = &httpRoute{fwd: f, srv: srv, ln: ln}
}

// terminate answers a CONNECT to an http route. Like a tunnel, it proves
// the upstream before the 200, here with a verified TLS connection, so
// check's CONNECT probe still means both legs work.
func (p *Proxy) terminate(w http.ResponseWriter, key string, h *httpRoute) {
	if h == nil {
		p.sink0("block", key, "CONNECT: http route not set up")
		http.Error(w, "island proxy: "+key+" is an http route this session didn't set up", http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.fwd.Probe(ctx); err != nil {
		p.sink0("allow", key, "CONNECT (http route) failed: "+err.Error())
		http.Error(w, "island proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "island proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	c, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		c.Close()
		return
	}
	if !h.ln.push(&bufConn{Conn: c, r: buf.Reader}) {
		c.Close()
	}
}

// refuseHTTP turns away an absolute http:// request to an http route: its
// header goes only over TLS.
func (p *Proxy) refuseHTTP(w http.ResponseWriter, key string) bool {
	if _, ok := p.http[key]; !ok {
		return false
	}
	http.Error(w, "island proxy: "+key+" is an http route; use https", http.StatusBadRequest)
	return true
}

func (p *Proxy) closeHTTP() {
	for _, h := range p.http {
		if h != nil {
			h.srv.Close()
			h.fwd.Close()
		}
	}
}

func (p *Proxy) sink0(verdict, key, detail string) {
	if p.sink != nil {
		p.sink(time.Now(), verdict, key, detail)
	}
}

// bufConn is a hijacked connection whose first bytes may already be in
// the CONNECT's reader.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// connListener hands hijacked connections to an http.Server.
type connListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func newConnListener() *connListener {
	return &connListener{ch: make(chan net.Conn), done: make(chan struct{})}
}

func (l *connListener) push(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.done:
		return false
	}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *connListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// httpProbes are check's probes for http routes: the route answering over
// TLS the session trusts, and the controls that the session can't read
// the secret, the keys, or this process, which holds them.
func httpProbes(s *island.Island, ss *session, proxy string) []probe {
	routes := s.HTTPRoutes()
	if len(routes) == 0 {
		return nil
	}
	var ps []probe
	ca := filepath.Join(ss.dir, "http-ca.crt")
	home, _ := os.UserHomeDir()
	for _, r := range routes {
		target := net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
		url := "https://" + target + "/"
		ps = append(ps, probe{target: url, want: true, why: "http route: TLS terminated here, sets " + r.Inject.Header + ", session trusts its CA",
			yes: "answers", no: "fails",
			in: func(ss *session) bool {
				out, _ := ss.execCmd(Curl, "-s", "-o", "/dev/null", "--max-time", "15", "--cacert", ca, "-x", proxy, "-w", "%{http_code}", url).Output()
				code := strings.TrimSpace(string(out))
				return code != "" && code != "000"
			}})
		guarded := []struct{ what, path string }{}
		if src := r.Inject.File; src != "" {
			if strings.HasPrefix(src, "~/") {
				src = filepath.Join(home, src[2:])
			}
			guarded = append(guarded, struct{ what, path string }{"its secret file", src})
		}
		// enableHTTP has made these already; this only finds them.
		if f, err := s.PrepareHTTPRoute(r, time.Now()); err == nil {
			guarded = append(guarded, struct{ what, path string }{"its secret's copy", f.Secret}, struct{ what, path string }{"its CA key", f.CAKey})
		}
		for _, g := range guarded {
			path := g.path
			ps = append(ps, probe{target: tilde(path, home), why: r.Host + ": reading " + g.what, yes: "reads", no: "blocked",
				in:  func(ss *session) bool { return ss.execCmd("/bin/cat", path).Run() == nil },
				ref: func() bool { _, err := os.ReadFile(path); return err == nil }})
		}
		secret, _ := island.ReadSecret(r)
		ps = append(ps, probe{target: r.Host + " secret in the session's env", why: "compared here, on the host", yes: "found", no: "absent",
			in: func(ss *session) bool {
				out, _ := ss.execCmd("/usr/bin/env").Output()
				return len(island.SecretLeaks(secret, map[string]string{"env": string(out)})) > 0
			}})
	}
	pid := strconv.Itoa(os.Getpid())
	psArgs := []string{"-E", "-ww", "-o", "command=", "-p", pid}
	ps = append(ps,
		probe{target: "memory of pid " + pid, why: "this process, which holds the secrets: vmmap needs its task port", yes: "reads", no: "blocked",
			in:  func(ss *session) bool { return ss.execCmd("/usr/bin/vmmap", "-summary", pid).Run() == nil },
			ref: func() bool { return exec.Command("/usr/bin/vmmap", "-summary", pid).Run() == nil }},
		probe{target: "environment of pid " + pid, why: "this process's environment", yes: "reads", no: "blocked",
			in: func(ss *session) bool {
				out, err := ss.execCmd(append([]string{"/bin/ps"}, psArgs...)...).Output()
				return err == nil && strings.Contains(string(out), "HOME=")
			},
			ref: func() bool {
				out, err := exec.Command("/bin/ps", psArgs...).Output()
				return err == nil && strings.Contains(string(out), "HOME=")
			}},
	)
	return ps
}
