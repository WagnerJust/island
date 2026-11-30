package httpfwd

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const host = "api.test"

// pki is one CA and a leaf it signed.
type pki struct {
	caPEM []byte
	pool  *x509.CertPool
	leaf  tls.Certificate
}

func newPKI(t *testing.T, caHost, leafHost string) pki {
	t.Helper()
	now := time.Now()
	ca, caKey, err := NewCA(caHost, now)
	if err != nil {
		t.Fatal(err)
	}
	cert, key, err := IssueLeaf(ca, caKey, leafHost, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return pki{caPEM: ca, pool: pool, leaf: leaf}
}

// upstream is a TLS server presenting p's leaf that records what it got.
type upstream struct {
	*httptest.Server
	calls atomic.Int32
	last  atomic.Pointer[http.Request]
}

func newUpstream(t *testing.T, p pki, h2 bool, handler func(w http.ResponseWriter, r *http.Request)) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.calls.Add(1)
		u.last.Store(r)
		if handler != nil {
			handler(w, r)
			return
		}
		io.WriteString(w, "upstream ok")
	}))
	u.TLS = &tls.Config{Certificates: []tls.Certificate{p.leaf}}
	u.EnableHTTP2 = h2
	u.StartTLS()
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) addr() string { return u.Listener.Addr().String() }

// session is the forwarder behind its own TLS, and a client that trusts
// the session CA and dials it whatever the URL says, as a session reaching
// the forwarder by the route's alias does.
type session struct {
	srv    *httptest.Server
	client *http.Client
	fwd    *Forwarder
}

func newSession(t *testing.T, c Config, h2 bool) *session {
	t.Helper()
	sp := newPKI(t, host, host)
	f, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(f)
	srv.TLS = ServerTLS(sp.leaf)
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Cleanup(f.Close)
	addr := srv.Listener.Addr().String()
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: sp.pool},
		ForceAttemptHTTP2: h2,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &session{srv: srv, client: &http.Client{Transport: tr}, fwd: f}
}

func secret(v string) func() (string, error) { return func() (string, error) { return v, nil } }

func config(up string, roots *x509.CertPool) Config {
	return Config{Host: host, Port: 443, Upstream: up, Header: "X-Api-Key", Secret: secret("sk-real-secret"), Roots: roots}
}

func get(t *testing.T, s *session, mod func(*http.Request)) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", "https://"+host+"/v1/messages?key=q", nil)
	if mod != nil {
		mod(req)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestHeaderReplacesTheSessions(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		up := newPKI(t, host, host)
		u := newUpstream(t, up, h2, nil)
		s := newSession(t, config(u.addr(), up.pool), h2)
		resp, body := get(t, s, func(r *http.Request) {
			// Two spellings of the same header, as a session might send to
			// get its own value past the forwarder.
			r.Header["X-Api-Key"] = []string{"session-one", "session-two"}
			r.Header["x-api-key"] = []string{"session-three"}
			r.Header.Set("Authorization", "Bearer session")
		})
		if resp.StatusCode != 200 || body != "upstream ok" {
			t.Fatalf("h2=%v: %d %q", h2, resp.StatusCode, body)
		}
		got := u.last.Load()
		var vals []string
		for k, v := range got.Header {
			if strings.EqualFold(k, "x-api-key") {
				vals = append(vals, v...)
			}
		}
		if len(vals) != 1 || vals[0] != "sk-real-secret" {
			t.Errorf("h2=%v: upstream got x-api-key %q, want exactly the secret", h2, vals)
		}
		if got.Header.Get("Authorization") != "Bearer session" {
			t.Errorf("h2=%v: other headers should pass unchanged, Authorization = %q", h2, got.Header.Get("Authorization"))
		}
		if got.Host != host {
			t.Errorf("h2=%v: upstream saw Host %q", h2, got.Host)
		}
		if got.URL.Path != "/v1/messages" || got.URL.RawQuery != "key=q" {
			t.Errorf("h2=%v: path %q query %q", h2, got.URL.Path, got.URL.RawQuery)
		}
		if v := got.Header.Get("X-Forwarded-For"); v != "" {
			t.Errorf("h2=%v: X-Forwarded-For %q added", h2, v)
		}
		if h2 && got.ProtoMajor != 2 {
			t.Errorf("upstream leg was HTTP/%d, want 2", got.ProtoMajor)
		}
	}
}

func TestPrefix(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, nil)
	c := config(u.addr(), up.pool)
	c.Header, c.Prefix = "Authorization", "Bearer "
	s := newSession(t, c, false)
	get(t, s, func(r *http.Request) { r.Header.Set("Authorization", "Bearer dummy") })
	if v := u.last.Load().Header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer sk-real-secret" {
		t.Errorf("Authorization = %q", v)
	}
}

func TestTrailerOfTheSameNameIsDropped(t *testing.T) {
	up := newPKI(t, host, host)
	var trailer http.Header
	u := newUpstream(t, up, false, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		trailer = r.Trailer.Clone()
	})
	s := newSession(t, config(u.addr(), up.pool), false)
	req, _ := http.NewRequest("POST", "https://"+host+"/", io.NopCloser(strings.NewReader("body")))
	req.ContentLength = -1
	req.Trailer = http.Header{"X-Api-Key": {"session"}}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if u.calls.Load() != 1 {
		t.Fatal("upstream not called")
	}
	if v := trailer.Get("X-Api-Key"); v != "" {
		t.Errorf("upstream got trailer X-Api-Key %q", v)
	}
}

// refused runs a request that must not reach the upstream.
func refused(t *testing.T, s *session, u *upstream, want int) string {
	t.Helper()
	resp, body := get(t, s, nil)
	if resp.StatusCode != want {
		t.Errorf("status %d, want %d (%s)", resp.StatusCode, want, body)
	}
	if n := u.calls.Load(); n != 0 {
		t.Errorf("upstream called %d times; the secret must not have left", n)
	}
	if strings.Contains(body, "sk-real-secret") {
		t.Errorf("response carries the secret: %q", body)
	}
	return body
}

func TestUpstreamFromAnotherCAIsRefused(t *testing.T) {
	trusted := newPKI(t, host, host)
	impostor := newPKI(t, host, host) // right name, wrong CA
	u := newUpstream(t, impostor, false, nil)
	s := newSession(t, config(u.addr(), trusted.pool), false)
	body := refused(t, s, u, http.StatusBadGateway)
	if !strings.Contains(body, "certificate") {
		t.Errorf("want a certificate error, got %q", body)
	}
	if err := s.fwd.Probe(context.Background()); err == nil {
		t.Error("Probe passed an upstream from another CA")
	}
}

func TestUpstreamCertForAnotherNameIsRefused(t *testing.T) {
	// The upstream's certificate is good, but for another host: the CA is
	// one that may sign for both.
	now := time.Now()
	ca, caKey, err := NewCA("test", now)
	if err != nil {
		t.Fatal(err)
	}
	cert, key, _ := IssueLeaf(ca, caKey, "other.test", now)
	leaf, _ := tls.X509KeyPair(cert, key)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	u := newUpstream(t, pki{caPEM: ca, pool: pool, leaf: leaf}, false, nil)
	s := newSession(t, config(u.addr(), pool), false)
	refused(t, s, u, http.StatusBadGateway)
	if err := s.fwd.Probe(context.Background()); err == nil {
		t.Error("Probe passed a certificate for other.test")
	}
}

func TestProbe(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, nil)
	f, err := New(config(u.addr(), up.pool))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPlaintextUpstreamIsRefused(t *testing.T) {
	// An upstream that speaks plain HTTP never gets the header.
	var calls atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer plain.Close()
	up := newPKI(t, host, host)
	s := newSession(t, config(plain.Listener.Addr().String(), up.pool), false)
	resp, _ := get(t, s, nil)
	if resp.StatusCode != http.StatusBadGateway || calls.Load() != 0 {
		t.Errorf("status %d, plain upstream called %d times", resp.StatusCode, calls.Load())
	}
}

func TestOtherHostIsMisdirected(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, nil)
	s := newSession(t, config(u.addr(), up.pool), false)
	resp, _ := get(t, s, func(r *http.Request) { r.Host = "evil.test" })
	if resp.StatusCode != http.StatusMisdirectedRequest || u.calls.Load() != 0 {
		t.Errorf("status %d, upstream called %d times", resp.StatusCode, u.calls.Load())
	}
	// The same name with a port, or in another case, is the route.
	resp, _ = get(t, s, func(r *http.Request) { r.Host = "API.test:443" })
	if resp.StatusCode != 200 {
		t.Errorf("API.test:443: status %d", resp.StatusCode)
	}
}

func TestPlainHTTPFromTheSessionIsRefused(t *testing.T) {
	f, err := New(config("127.0.0.1:1", nil))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+host+"/", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status %d", rec.Code)
	}
}

func TestAllowRefusesBeforeTheSecretIsRead(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, nil)
	c := config(u.addr(), up.pool)
	var read atomic.Int32
	c.Secret = func() (string, error) { read.Add(1); return "sk-real-secret", nil }
	c.Allow = func(r *http.Request) error { return errors.New("GET not allowed") }
	s := newSession(t, c, false)
	refused(t, s, u, http.StatusForbidden)
	if read.Load() != 0 {
		t.Error("secret read for a refused request")
	}
}

func TestSecretProblems(t *testing.T) {
	for name, src := range map[string]func() (string, error){
		"error":   func() (string, error) { return "", errors.New("no file") },
		"short":   secret("abc"),
		"newline": secret("sk-real\r\nX-Evil: 1"),
	} {
		t.Run(name, func(t *testing.T) {
			up := newPKI(t, host, host)
			u := newUpstream(t, up, false, nil)
			c := config(u.addr(), up.pool)
			c.Secret = src
			s := newSession(t, c, false)
			refused(t, s, u, http.StatusBadGateway)
		})
	}
}

func TestEchoedHeaderIsStripped(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Api-Key", r.Header.Get("X-Api-Key"))
		w.Header().Set("x-API-key", "again")
	})
	s := newSession(t, config(u.addr(), up.pool), false)
	resp, _ := get(t, s, nil)
	for k := range resp.Header {
		if strings.EqualFold(k, "x-api-key") {
			t.Errorf("session got header %s back", k)
		}
	}
}

func TestLogHasNoSecretOrQuery(t *testing.T) {
	up := newPKI(t, host, host)
	u := newUpstream(t, up, false, nil)
	c := config(u.addr(), up.pool)
	var log bytes.Buffer
	c.Log = &log
	s := newSession(t, c, false)
	get(t, s, nil)
	got := log.String()
	if !strings.Contains(got, "GET /v1/messages 200") {
		t.Errorf("log %q", got)
	}
	if strings.Contains(got, "sk-real-secret") || strings.Contains(got, "key=q") {
		t.Errorf("log leaks: %q", got)
	}
	if !strings.Contains(got, "127.0.0.1:") {
		t.Errorf("log has no session address: %q", got)
	}
}

func TestNewValidates(t *testing.T) {
	ok := config("10.0.0.1:443", nil)
	if _, err := New(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"upstream is a name": func(c *Config) { c.Upstream = "api.test:443" },
		"upstream no port":   func(c *Config) { c.Upstream = "10.0.0.1" },
		"host header":        func(c *Config) { c.Header = "Host" },
		"hop-by-hop":         func(c *Config) { c.Header = "connection" },
		"bad name":           func(c *Config) { c.Header = "X Api" },
		"no header":          func(c *Config) { c.Header = "" },
		"prefix newline":     func(c *Config) { c.Prefix = "Bearer\n" },
		"no secret":          func(c *Config) { c.Secret = nil },
		"no host":            func(c *Config) { c.Host = "" },
		"bad port":           func(c *Config) { c.Port = 0 },
	} {
		c := ok
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFileSecret(t *testing.T) {
	p := t.TempDir() + "/s"
	src := FileSecret(p)
	if _, err := src(); err == nil {
		t.Error("missing file: no error")
	}
	for _, v := range []string{"first-secret\n", "second-secret"} {
		if err := writeFile(p, v); err != nil {
			t.Fatal(err)
		}
		got, err := src()
		if err != nil || got != strings.TrimSpace(v) {
			t.Errorf("got %q, %v", got, err)
		}
	}
}
