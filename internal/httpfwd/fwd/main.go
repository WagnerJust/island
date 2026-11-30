// Command fwd is the forwarder of an http route (ADR 0008). It runs as
// process 1 of a forwarder container, built for linux by
// `go generate ./internal/httpfwd` and embedded in the island binary,
// which mounts it read-only into the container with everything it reads:
// the route's leaf certificate and key, the secret, and the host's root
// certificates. It is never given the CA key, and never resolves a name.
//
// With -probe it makes one verified TLS connection to the upstream and
// exits: check's second leg for an http route.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
)

func main() {
	var (
		host     = flag.String("host", "", "the route's host")
		port     = flag.Int("port", 443, "the route's port, on both legs")
		upstream = flag.String("upstream", "", "ip:port to dial, resolved on the host")
		header   = flag.String("header", "", "the header to set")
		prefix   = flag.String("prefix", "", "text before the secret in the header's value")
		secret   = flag.String("secret", "", "file holding the secret")
		cert     = flag.String("cert", "", "the route's leaf certificate")
		key      = flag.String("key", "", "the leaf's key")
		roots    = flag.String("roots", "", "root certificates that verify the upstream")
		probe    = flag.Bool("probe", false, "dial the upstream once, verified, and exit")
	)
	flag.Parse()
	if err := run(*host, *port, *upstream, *header, *prefix, *secret, *cert, *key, *roots, *probe); err != nil {
		fmt.Fprintln(os.Stderr, "httpfwd:", err)
		os.Exit(1)
	}
}

func run(host string, port int, upstream, header, prefix, secret, cert, key, roots string, probe bool) error {
	pem, err := os.ReadFile(roots)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		// Never the image's or nothing: a forwarder that verifies against
		// an empty pool would fail every request, and one that fell back to
		// anything else would verify against roots nobody chose.
		return errors.New(roots + " holds no certificates")
	}
	f, err := httpfwd.New(httpfwd.Config{Host: host, Port: port, Upstream: upstream, Header: header, Prefix: prefix,
		Secret: httpfwd.FileSecret(secret), Roots: pool, Log: os.Stdout})
	if err != nil {
		return err
	}
	if probe {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := f.Probe(ctx); err != nil {
			return err
		}
		fmt.Printf("upstream %s at %s: TLS verified\n", host, upstream)
		return nil
	}
	// Fail at start, not on the first request, if the secret isn't there.
	v, err := httpfwd.FileSecret(secret)()
	if err == nil {
		err = httpfwd.ValidSecret(v)
	}
	if err != nil {
		return fmt.Errorf("secret: %w", err)
	}
	leaf, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	fmt.Printf("httpfwd: serving %s:%d, setting %s, upstream %s\n", host, port, header, upstream)
	err = f.Server(leaf).ServeTLS(ln, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
