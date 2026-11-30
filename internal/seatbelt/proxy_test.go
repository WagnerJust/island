package seatbelt

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// upstream is a local HTTP server standing in for a route's real host. The
// proxy is handed its address directly: island.Upstream refuses loopback,
// which is right for forwarders and irrelevant to what is tested here.
func upstream(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "upstream saw host=%s path=%s", r.Host, r.URL.Path)
	}))
	t.Cleanup(srv.Close)
	return srv, strings.TrimPrefix(srv.URL, "http://")
}

func testProxy(t *testing.T, table map[string]string) *Proxy {
	t.Helper()
	p, err := listen(table, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func client(p *Proxy) *http.Client {
	u, _ := url.Parse("http://" + p.Addr)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}, Timeout: 5 * time.Second}
}

func TestProxyForwardsAbsoluteURIOnlyForRoutes(t *testing.T) {
	// A proxy in the host environment must not be used for the upstream leg.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	_, up := upstream(t)
	p := testProxy(t, map[string]string{"model.test:80": up})
	c := client(p)

	resp, err := c.Get("http://Model.Test/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "upstream saw host=Model.Test path=/v1/models" {
		t.Fatalf("route: %d %q", resp.StatusCode, body)
	}

	for _, u := range []string{"http://example.com/", "http://model.test:8080/", "http://" + up + "/"} {
		resp, err := c.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", u, resp.StatusCode)
		}
	}
	if got := p.Refused(); len(got) != 3 {
		t.Errorf("Refused() = %v, want 3 entries", got)
	}
}

// connect opens a CONNECT tunnel by hand and returns the status line and
// the connection.
func connect(t *testing.T, p *Proxy, target string) (string, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", p.Addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	status, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	for { // headers
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	return strings.TrimSpace(status), c, br
}

func TestProxyTunnelsOnlyRoutes(t *testing.T) {
	_, up := upstream(t)
	p := testProxy(t, map[string]string{"model.test:443": up})

	status, c, br := connect(t, p, "model.test:443")
	if !strings.Contains(status, " 200 ") {
		t.Fatalf("route: %q", status)
	}
	fmt.Fprintf(c, "GET /through HTTP/1.1\r\nHost: model.test\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "upstream saw host=model.test path=/through" {
		t.Fatalf("tunnel body %q", body)
	}

	for _, target := range []string{"example.com:443", "model.test:444", up} {
		if status, _, _ := connect(t, p, target); !strings.Contains(status, " 403 ") {
			t.Errorf("%s: %q, want 403", target, status)
		}
	}
}

func TestProxyConnectAnswersOnlyOnceUpstreamIsUp(t *testing.T) {
	// A port nothing listens on: the route exists, its upstream is dead.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	ln.Close()
	p := testProxy(t, map[string]string{"model.test:443": dead})
	if status, _, _ := connect(t, p, "model.test:443"); !strings.Contains(status, " 502 ") {
		t.Fatalf("dead upstream: %q, want 502", status)
	}
}

func TestTarget(t *testing.T) {
	for in, want := range map[string]string{
		"Host.Example:80": "host.example:80",
		"host.example.":   "host.example:80",
		"[::1]:443":       "[::1]:443",
		"10.0.0.1":        "10.0.0.1:80",
	} {
		if got, ok := target(in, "80"); !ok || got != want {
			t.Errorf("target(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if _, ok := target("host:http", "80"); ok {
		t.Error("a named port should not be a route key")
	}
}
