package seatbelt

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
	"github.com/WagnerJust/island/internal/island"
)

const httpAPIHost = "api.test"

func httpCerts(t *testing.T, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	ca, key, err := httpfwd.NewCA(host, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, k, err := httpfwd.IssueLeaf(ca, key, host, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := tls.X509KeyPair(c, k)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return leaf, pool
}

// httpProxy is a proxy with one http route, api.test:443, to a TLS
// upstream that reports the header it got; and a client that trusts the
// session CA and goes through the proxy, as a session does.
func httpProxy(t *testing.T, upstreamLeaf tls.Certificate, upstreamRoots *x509.CertPool) (*Proxy, *http.Client, *int) {
	t.Helper()
	calls := 0
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, "key="+strings.Join(r.Header.Values("X-Api-Key"), ","))
	}))
	up.TLS = &tls.Config{Certificates: []tls.Certificate{upstreamLeaf}}
	up.StartTLS()
	t.Cleanup(up.Close)
	addr := up.Listener.Addr().String()

	key := routeKey(httpAPIHost, 443)
	p := testProxy(t, map[string]string{key: addr})
	markHTTP(p, []island.Route{{Host: httpAPIHost, Port: 443, Type: island.RouteHTTP}})
	f, err := httpfwd.New(httpfwd.Config{Host: httpAPIHost, Port: 443, Upstream: addr, Header: "X-Api-Key",
		Secret: func() (string, error) { return "sk-seatbelt-secret", nil }, Roots: upstreamRoots})
	if err != nil {
		t.Fatal(err)
	}
	sessLeaf, sessRoots := httpCerts(t, httpAPIHost)
	p.addHTTP(key, f, sessLeaf)
	u, _ := url.Parse("http://" + p.Addr)
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: sessRoots}}}
	return p, c, &calls
}

func TestHTTPRouteThroughTheProxy(t *testing.T) {
	leaf, roots := httpCerts(t, httpAPIHost)
	_, c, calls := httpProxy(t, leaf, roots)
	for i := 0; i < 2; i++ { // the second reuses the terminated connection
		req, _ := http.NewRequest("GET", "https://"+httpAPIHost+"/v1/models", nil)
		req.Header.Set("X-Api-Key", "session-value")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != "key=sk-seatbelt-secret" {
			t.Fatalf("%d %q", resp.StatusCode, b)
		}
	}
	if *calls != 2 {
		t.Errorf("upstream called %d times", *calls)
	}
}

func TestHTTPRouteRefusesAnUnverifiedUpstream(t *testing.T) {
	leaf, _ := httpCerts(t, httpAPIHost)
	_, otherRoots := httpCerts(t, httpAPIHost)
	p, _, calls := httpProxy(t, leaf, otherRoots)
	status, _, _ := connect(t, p, httpAPIHost+":443")
	if !strings.Contains(status, "502") {
		t.Errorf("CONNECT to an http route with an unverified upstream: %q", status)
	}
	if *calls != 0 {
		t.Error("upstream reached")
	}
}

func TestHTTPRouteNotSetUpIsRefusedNotTunnelled(t *testing.T) {
	_, up := upstream(t)
	key := routeKey(httpAPIHost, 443)
	p := testProxy(t, map[string]string{key: up, "plain.test:80": up})
	markHTTP(p, []island.Route{{Host: httpAPIHost, Port: 443, Type: island.RouteHTTP}, {Host: "plain.test", Port: 80}})
	if status, _, _ := connect(t, p, httpAPIHost+":443"); !strings.Contains(status, "502") {
		t.Errorf("http route with no forwarder: %q, want 502 rather than a raw tunnel", status)
	}
	// Plain routes still tunnel.
	if status, _, _ := connect(t, p, "plain.test:80"); !strings.Contains(status, "200") {
		t.Errorf("plain route: %q", status)
	}
}

func TestHTTPRouteRefusesPlainHTTP(t *testing.T) {
	leaf, roots := httpCerts(t, httpAPIHost)
	p, _, calls := httpProxy(t, leaf, roots)
	resp, err := client(p).Get("http://" + httpAPIHost + ":443/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || *calls != 0 {
		t.Errorf("status %d, upstream calls %d", resp.StatusCode, *calls)
	}
}

func TestEnableHTTPRefusesEnvSecret(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &island.Island{Name: "x", Engine: "seatbelt", Config: island.Config{Routes: []island.Route{
		{Host: httpAPIHost, Port: 443, Type: island.RouteHTTP, Inject: &island.Inject{Header: "x-api-key", Env: "K"}}}}}
	p := testProxy(t, map[string]string{routeKey(httpAPIHost, 443): "10.0.0.1:443"})
	if _, err := p.enableHTTP(s, &layout{}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "inject.file") {
		t.Errorf("got %v", err)
	}
}

func TestEnableHTTPRefusesAReadableSecret(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", home+"/state")
	secret := home + "/secret"
	if err := writeSecretFile(secret, "sk-seatbelt-secret"); err != nil {
		t.Fatal(err)
	}
	s := &island.Island{Name: "x", Engine: "seatbelt", Config: island.Config{Routes: []island.Route{
		{Host: httpAPIHost, Port: 443, Type: island.RouteHTTP, Inject: &island.Inject{Header: "x-api-key", File: secret}}}}}
	p := testProxy(t, map[string]string{routeKey(httpAPIHost, 443): "10.0.0.1:443"})
	// Home denied, but mounted read-only: the secret is readable.
	l := &layout{deny: []string{home}, read: []string{home}}
	if _, err := p.enableHTTP(s, l, t.TempDir()); err == nil || !strings.Contains(err.Error(), "could read") {
		t.Errorf("readable secret: %v", err)
	}
	l = &layout{deny: []string{home}}
	dir := t.TempDir()
	env, err := p.enableHTTP(s, l, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 2 || env[0] != "NODE_EXTRA_CA_CERTS="+dir+"/http-ca.crt" {
		t.Errorf("env %q", env)
	}
}

func writeSecretFile(p, v string) error { return os.WriteFile(p, []byte(v), 0o600) }
