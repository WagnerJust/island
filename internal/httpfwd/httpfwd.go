// Package httpfwd is the forwarder of an http route (ADR 0008): the one
// kind of forwarder that terminates TLS. It serves the route's host name
// with a certificate from that route's own CA, sets one header to a secret
// it reads on the host side of the boundary, and sends the request on over
// its own TLS connection to the upstream, verified against the route's host
// name.
//
// Every other route stays raw TCP pass-through (ADR 0002). This package
// imports nothing from the rest of island, because it is also compiled for
// linux as the forwarder program (fwd/), which runs in a forwarder
// container.
package httpfwd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is one http route's forwarder.
type Config struct {
	// Host is the route's host: the name the session dials, the name the
	// forwarder's own certificate carries, and the name the upstream's
	// certificate must be valid for.
	Host string
	// Port is the route's port, on both legs.
	Port int
	// Upstream is the address to dial, ip:port, resolved on the host. It
	// must be an address: the forwarder carries Host as an alias on the
	// island network, so resolving anything itself would find itself.
	Upstream string
	// Header is set on every request to Prefix + the secret, replacing any
	// value the session sent under that name.
	Header, Prefix string
	// Secret returns the value. It is called per request, so a secret
	// rotated on the host is used from the next request on.
	Secret func() (string, error)
	// Roots verify the upstream; nil means the system's.
	Roots *x509.CertPool
	// Allow is where per-request rules (method, path) go: a non-nil error
	// refuses the request with 403 before the secret is read. nil allows
	// every request. Nothing sets it yet.
	Allow func(*http.Request) error
	// Log gets one line per request; nil discards them.
	Log io.Writer
}

// Forwarder is an http.Handler for the session side of an http route.
type Forwarder struct {
	c  Config
	tr *http.Transport
	rp *httputil.ReverseProxy
	mu sync.Mutex // serialises log lines
}

// New checks c and builds its forwarder.
func New(c Config) (*Forwarder, error) {
	c.Host = strings.ToLower(strings.TrimSuffix(c.Host, "."))
	if c.Host == "" || c.Port < 1 || c.Port > 65535 {
		return nil, fmt.Errorf("http route: bad host or port %q:%d", c.Host, c.Port)
	}
	h, _, err := net.SplitHostPort(c.Upstream)
	if err != nil || net.ParseIP(h) == nil {
		return nil, fmt.Errorf("http route %s: upstream %q must be ip:port, resolved on the host", c.Host, c.Upstream)
	}
	if err := ValidHeader(c.Header); err != nil {
		return nil, err
	}
	if err := ValidValue(c.Prefix); err != nil {
		return nil, fmt.Errorf("http route %s: prefix: %w", c.Host, err)
	}
	if c.Secret == nil {
		return nil, fmt.Errorf("http route %s: no secret", c.Host)
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	f := &Forwarder{c: c}
	d := &net.Dialer{Timeout: 10 * time.Second}
	f.tr = &http.Transport{
		Proxy: nil, // never through a proxy, whatever the environment says
		// Every connection goes to the one upstream, whatever the request
		// names: the request's own authority is overwritten below anyway.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", c.Upstream)
		},
		TLSClientConfig:     f.upstreamTLS(),
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	f.rp = &httputil.ReverseProxy{
		Rewrite:        f.rewrite,
		Transport:      f.tr,
		FlushInterval:  -1, // stream: model APIs answer with server-sent events
		ModifyResponse: f.response,
		ErrorHandler:   f.fail,
	}
	return f, nil
}

// upstreamTLS verifies the upstream against the route's host name. There
// is deliberately no way to turn verification off: the header goes only to
// a server that proves it is Host.
func (f *Forwarder) upstreamTLS() *tls.Config {
	return &tls.Config{ServerName: f.c.Host, RootCAs: f.c.Roots, MinVersion: tls.VersionTLS12}
}

// authority is the route as a URL authority, without a default port.
func (f *Forwarder) authority() string {
	if f.c.Port == 443 {
		return f.c.Host
	}
	return net.JoinHostPort(f.c.Host, strconv.Itoa(f.c.Port))
}

// reqKey carries, from ServeHTTP to rewrite and response, what an
// outbound request doesn't hold itself.
type reqKey struct{}

type reqInfo struct{ value, src string }

func (f *Forwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil {
		f.refuse(w, r, http.StatusBadRequest, "an http route takes https only")
		return
	}
	if host := requestHost(r.Host); host != f.c.Host {
		f.refuse(w, r, http.StatusMisdirectedRequest, fmt.Sprintf("this forwarder serves %s, not %q", f.c.Host, host))
		return
	}
	if f.c.Allow != nil {
		if err := f.c.Allow(r); err != nil {
			f.refuse(w, r, http.StatusForbidden, err.Error())
			return
		}
	}
	v, err := f.c.Secret()
	if err == nil {
		err = ValidSecret(v)
	}
	if err != nil {
		// The error names the source, never the value.
		f.refuse(w, r, http.StatusBadGateway, "secret unavailable: "+err.Error())
		return
	}
	f.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqKey{}, reqInfo{value: f.c.Prefix + v, src: r.RemoteAddr})))
}

// rewrite aims the request at the upstream and sets the header. The
// session's own values under that name, in any case, go first, from the
// trailers too, so the upstream sees exactly one: ours. ReverseProxy has
// already dropped hop-by-hop and X-Forwarded-* headers, and adds none.
func (f *Forwarder) rewrite(pr *httputil.ProxyRequest) {
	pr.Out.URL.Scheme = "https"
	pr.Out.URL.Host = f.authority()
	pr.Out.Host = f.authority()
	delFold(pr.Out.Header, f.c.Header)
	delFold(pr.Out.Trailer, f.c.Header)
	info, _ := pr.In.Context().Value(reqKey{}).(reqInfo)
	pr.Out.Header.Set(f.c.Header, info.value)
}

// response keeps the secret out of what the session gets back, should the
// upstream echo the header. It can't help with an upstream that puts it in
// a body.
func (f *Forwarder) response(resp *http.Response) error {
	delFold(resp.Header, f.c.Header)
	delFold(resp.Trailer, f.c.Header)
	f.log(resp.Request, resp.StatusCode, "")
	return nil
}

func (f *Forwarder) fail(w http.ResponseWriter, r *http.Request, err error) {
	f.refuse(w, r, http.StatusBadGateway, "upstream: "+err.Error())
}

func (f *Forwarder) refuse(w http.ResponseWriter, r *http.Request, code int, msg string) {
	f.log(r, code, msg)
	http.Error(w, "island http route: "+msg, code)
}

// log writes one line: time, the session's address, method, path without
// the query (it may carry tokens), status. Never a header.
func (f *Forwarder) log(r *http.Request, code int, msg string) {
	src := r.RemoteAddr
	if info, ok := r.Context().Value(reqKey{}).(reqInfo); ok {
		src = info.src
	}
	if src == "" {
		src = "-"
	}
	line := fmt.Sprintf("%s httpfwd %s %s %s %s %d", time.Now().UTC().Format(time.RFC3339Nano), f.authority(), src, r.Method, r.URL.Path, code)
	if msg != "" {
		line += " " + strconv.Quote(msg)
	}
	f.mu.Lock()
	fmt.Fprintln(f.c.Log, line)
	f.mu.Unlock()
}

// Probe makes a verified TLS connection to the upstream and closes it:
// what check's second leg, and seatbelt's CONNECT, use to prove the
// upstream is there and is Host.
func (f *Forwarder) Probe(ctx context.Context) error {
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: f.upstreamTLS()}
	c, err := d.DialContext(ctx, "tcp", f.c.Upstream)
	if err != nil {
		return fmt.Errorf("%s at %s: %w", f.c.Host, f.c.Upstream, err)
	}
	return c.Close()
}

// Close drops idle upstream connections.
func (f *Forwarder) Close() { f.tr.CloseIdleConnections() }

// ServerTLS is the session side's TLS config: the route's leaf certificate,
// HTTP/2 and HTTP/1.1.
func ServerTLS(leaf tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
}

// Server is the http.Server a forwarder runs behind ServeTLS.
func (f *Forwarder) Server(leaf tls.Certificate) *http.Server {
	return &http.Server{Handler: f, TLSConfig: ServerTLS(leaf), ReadHeaderTimeout: 30 * time.Second}
}

func requestHost(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

func delFold(h http.Header, name string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}

// forbidden are headers the forwarder must not set: hop-by-hop ones, which
// ReverseProxy strips, and ones that frame or route the request.
var forbidden = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true,
	"proxy-connection": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"host": true, "content-length": true, "forwarded": true, "x-forwarded-for": true,
}

// ValidHeader checks a header name to inject.
func ValidHeader(name string) error {
	if name == "" {
		return errors.New("no header named")
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return fmt.Errorf("header %q: not a valid header name", name)
		}
	}
	if forbidden[strings.ToLower(name)] {
		return fmt.Errorf("header %q: island won't inject a header that frames or routes the request", name)
	}
	return nil
}

// ValidValue checks text that goes into a header value.
func ValidValue(v string) error {
	for _, c := range v {
		if c < 0x20 && c != '\t' || c == 0x7f {
			return errors.New("contains a control character")
		}
	}
	return nil
}

// MinSecret is the shortest secret accepted. Check looks for the secret
// verbatim where the session could read it, which means nothing for a
// value this short, and no real credential is.
const MinSecret = 8

// ValidSecret checks a secret read from its source.
func ValidSecret(v string) error {
	if len(v) < MinSecret {
		return fmt.Errorf("shorter than %d bytes", MinSecret)
	}
	if err := ValidValue(v); err != nil {
		return err
	}
	return nil
}

// FileSecret reads the secret from path on every call, trimmed of
// surrounding whitespace, so a trailing newline doesn't matter.
func FileSecret(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
}
