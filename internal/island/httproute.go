package island

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
)

// HTTP routes (ADR 0008).
//
// A route with "type": "http" gets a forwarder that terminates TLS with a
// certificate from that route host's own CA, sets one header to a secret
// read on the host, and makes its own verified TLS connection to the
// upstream. The secret never enters the session: it isn't in the session's
// env, mounts or image, and check looks for it there. The CA key never
// leaves the host. Every other route is pass-through, unchanged.
//
// Where things live, under StateDir()/http (0700):
//
//	<host>-<hash>/ca.crt, ca.key       the route host's CA; the key never leaves this dir
//	<host>-<hash>/leaf.crt, leaf.key   the forwarder's certificate, mounted into it
//	<host>-<hash>-<port>.secret        the secret's copy the forwarder reads (0600)
//	ca-bundle.crt                      every http route's CA, which sessions trust
//	roots.pem, httpfwd-<hash>          docker only: the host's roots, and the forwarder program

// Route types.
const (
	RouteTCP  = "tcp"
	RouteHTTP = "http"
)

// Inject is an http route's header and where on the host its value comes
// from: a host environment variable or a host file, never a literal.
type Inject struct {
	// Header is set on every request, replacing any the session sent.
	Header string `json:"header"`
	// Prefix goes before the secret, as in "Bearer ".
	Prefix string `json:"prefix,omitempty"`
	// Env names a variable in the environment of the island command on
	// the host (up, run, shell, check).
	Env string `json:"env,omitempty"`
	// File is a host file holding the secret; ~ is the home directory.
	File string `json:"file,omitempty"`
}

// IsHTTP reports whether r terminates TLS to inject a header.
func (r Route) IsHTTP() bool { return r.Type == RouteHTTP }

// SessionCA is where a container session finds the http routes' CA bundle.
const SessionCA = "/etc/island/http-ca.crt"

// CAEnv are set in every session of an island with an http route, to the
// bundle's path. NODE_EXTRA_CA_CERTS adds to Node's roots; nothing else
// does that portably, so other clients need their own setting (ADR 0008).
var CAEnv = []string{"NODE_EXTRA_CA_CERTS", "ISLAND_HTTP_CA"}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateHTTPRoutes checks route types and every http route's inject.
func (s *Island) validateHTTPRoutes() error {
	has := false
	for _, r := range s.Routes {
		where := fmt.Sprintf("%s: route %s:%d", ConfigFile, r.Host, r.Port)
		switch r.Type {
		case "", RouteTCP:
			if r.Inject != nil {
				return fmt.Errorf("%s: inject needs \"type\": \"http\"; a tcp route passes bytes through and can't add a header", where)
			}
			continue
		case RouteHTTP:
		default:
			return fmt.Errorf("%s: type must be tcp or http, not %q", where, r.Type)
		}
		has = true
		in := r.Inject
		if in == nil {
			return fmt.Errorf("%s: an http route needs inject: {\"header\": ..., and \"env\" or \"file\"}", where)
		}
		if err := httpfwd.ValidHeader(in.Header); err != nil {
			return fmt.Errorf("%s: inject: %w", where, err)
		}
		if err := httpfwd.ValidValue(in.Prefix); err != nil {
			return fmt.Errorf("%s: inject.prefix %w", where, err)
		}
		switch {
		case (in.Env == "") == (in.File == ""):
			return fmt.Errorf("%s: inject needs exactly one of env (a host variable) or file (a host path)", where)
		case in.Env != "":
			if !envName.MatchString(in.Env) {
				return fmt.Errorf("%s: inject.env %q is not a variable name", where, in.Env)
			}
			if contains(s.PassEnv, in.Env) {
				return fmt.Errorf("%s: inject.env %s is also in passEnv, which would hand the session the secret", where, in.Env)
			}
		default:
			if in.File != "~" && !strings.HasPrefix(in.File, "~/") && !filepath.IsAbs(in.File) {
				return fmt.Errorf("%s: inject.file %q must be absolute or start with ~/", where, in.File)
			}
		}
	}
	if !has {
		return nil
	}
	for _, k := range CAEnv {
		if _, ok := s.Env[k]; ok || contains(s.PassEnv, k) {
			return fmt.Errorf("%s: %s is set by island in an island with an http route; remove it from env and passEnv", ConfigFile, k)
		}
	}
	return nil
}

// RefuseHTTPRoutes is how a backend without http routes refuses one,
// rather than passing its connection through without the header.
func RefuseHTTPRoutes(s *Island, backend string) error {
	for _, r := range s.Routes {
		if r.IsHTTP() {
			return fmt.Errorf("route %s:%d is an http route, which %s doesn't implement (ADR 0008); "+
				"use isolation container or seatbelt, or make it a plain route", r.Host, r.Port, backend)
		}
	}
	return nil
}

// HTTPRoutes are the island's http routes.
func (s *Island) HTTPRoutes() []Route {
	var out []Route
	for _, r := range s.Routes {
		if r.IsHTTP() {
			out = append(out, r)
		}
	}
	return out
}

// ReadSecret reads an http route's secret from its source on the host.
func ReadSecret(r Route) (string, error) {
	if r.Inject == nil {
		return "", fmt.Errorf("route %s:%d has no inject", r.Host, r.Port)
	}
	var v, src string
	if r.Inject.Env != "" {
		src = "$" + r.Inject.Env
		val, ok := os.LookupEnv(r.Inject.Env)
		if !ok {
			return "", fmt.Errorf("http route %s:%d: %s isn't set here; it must be set wherever island brings the route up", r.Host, r.Port, src)
		}
		v = val
	} else {
		p, err := secretFile(r)
		if err != nil {
			return "", err
		}
		src = p
		if v, err = httpfwd.FileSecret(p)(); err != nil {
			return "", fmt.Errorf("http route %s:%d: %w", r.Host, r.Port, err)
		}
	}
	v = strings.TrimSpace(v)
	if err := httpfwd.ValidSecret(v); err != nil {
		return "", fmt.Errorf("http route %s:%d: the secret in %s is %w", r.Host, r.Port, src, err)
	}
	return v, nil
}

// secretFile is a file inject's path, expanded; "" for env.
func secretFile(r Route) (string, error) {
	if r.Inject == nil || r.Inject.File == "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return expand(r.Inject.File, home), nil
}

// httpDir is StateDir()/http, created 0700.
func (s *Island) httpDir() (string, error) {
	dir, err := s.StateDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "http")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o700)
}

// hostSlug names a route host's files: readable, and unique, since two
// hosts can flatten to the same characters.
func hostSlug(host string) string {
	h := sha256.Sum256([]byte(strings.ToLower(host)))
	return strings.Trim(unsafeChars.ReplaceAllString(strings.ToLower(host), "-"), "-") + "-" + hex.EncodeToString(h[:4])
}

// HTTPRouteFiles are one http route's files on the host.
type HTTPRouteFiles struct {
	CACert, CAKey string
	Leaf, LeafKey string
	// Secret is the copy the forwarder reads, rewritten in place by every
	// PrepareHTTPRoute, so a rotated secret reaches a running forwarder.
	Secret string
}

// PrepareHTTPRoute makes or reuses the route host's CA and leaf, and
// copies the secret from its source. A leaf is kept until it is close to
// expiry, so a correct forwarder stays correct.
func (s *Island) PrepareHTTPRoute(r Route, now time.Time) (*HTTPRouteFiles, error) {
	v, err := ReadSecret(r)
	if err != nil {
		return nil, err
	}
	dir, err := s.httpDir()
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(strings.TrimSuffix(r.Host, "."))
	hd := filepath.Join(dir, hostSlug(host))
	if err := os.MkdirAll(hd, 0o700); err != nil {
		return nil, err
	}
	f := &HTTPRouteFiles{
		CACert: filepath.Join(hd, "ca.crt"), CAKey: filepath.Join(hd, "ca.key"),
		Leaf: filepath.Join(hd, "leaf.crt"), LeafKey: filepath.Join(hd, "leaf.key"),
		Secret: filepath.Join(dir, fmt.Sprintf("%s-%d.secret", hostSlug(host), r.Port)),
	}
	caPEM, err1 := os.ReadFile(f.CACert)
	caKey, err2 := os.ReadFile(f.CAKey)
	if err1 != nil || err2 != nil {
		if caPEM, caKey, err = httpfwd.NewCA(host, now); err != nil {
			return nil, err
		}
		// The key first: a cert with no key would be reused forever.
		if err := writeAtomic(f.CAKey, caKey, 0o600); err != nil {
			return nil, err
		}
		if err := writeAtomic(f.CACert, caPEM, 0o644); err != nil {
			return nil, err
		}
		os.Remove(f.Leaf)
	}
	leaf, err := os.ReadFile(f.Leaf)
	_, kerr := os.Stat(f.LeafKey)
	if err != nil || kerr != nil || httpfwd.LeafValid(leaf, caPEM, host, now) != nil {
		cert, key, err := httpfwd.IssueLeaf(caPEM, caKey, host, now)
		if err != nil {
			return nil, err
		}
		if err := writeAtomic(f.LeafKey, key, 0o600); err != nil {
			return nil, err
		}
		if err := writeAtomic(f.Leaf, cert, 0o644); err != nil {
			return nil, err
		}
	}
	if err := writeInPlace(f.Secret, []byte(v+"\n"), 0o600); err != nil {
		return nil, err
	}
	return f, nil
}

// WriteHTTPBundle writes every http route host's CA certificate into one
// bundle for sessions to trust, and returns its path. In place, so a
// session's bind mount of it sees a route added later; such a route still
// needs the session's client restarted to read it.
func (s *Island) WriteHTTPBundle() (string, error) {
	dir, err := s.httpDir()
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	var hosts []string
	for _, r := range s.HTTPRoutes() {
		h := strings.ToLower(strings.TrimSuffix(r.Host, "."))
		if !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	var b bytes.Buffer
	for _, h := range hosts {
		c, err := os.ReadFile(filepath.Join(dir, hostSlug(h), "ca.crt"))
		if err != nil {
			return "", fmt.Errorf("http route %s has no CA yet (run: island up %s)", h, s.Name)
		}
		b.Write(c)
	}
	p := filepath.Join(dir, "ca-bundle.crt")
	return p, writeInPlace(p, b.Bytes(), 0o644)
}

// HTTPBundle is the bundle's path, if WriteHTTPBundle has written it.
func (s *Island) HTTPBundle() (string, error) {
	dir, err := s.StateDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "http", "ca-bundle.crt")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("the http routes' CA bundle isn't there (run: island up %s)", s.Name)
	}
	return p, nil
}

// HTTPExposure refuses a session layout from which the session could read
// a secret or a key: a secret source file, or the http state dir, inside a
// mount, the working directory or the island directory (the image's build
// context), or a mount inside
// them. cwd is "" when the session has none.
func (s *Island) HTTPExposure(mounts []ResolvedMount, cwd string) error {
	routes := s.HTTPRoutes()
	if len(routes) == 0 {
		return nil
	}
	state, err := s.StateDir()
	if err != nil {
		return err
	}
	type secret struct{ what, path string }
	guarded := []secret{{"the http routes' keys and secrets", filepath.Join(state, "http")}}
	for _, r := range routes {
		if p, err := secretFile(r); err != nil {
			return err
		} else if p != "" {
			guarded = append(guarded, secret{fmt.Sprintf("the secret of %s:%d", r.Host, r.Port), p})
		}
	}
	type exposed struct{ what, path string }
	var reach []exposed
	for _, m := range mounts {
		reach = append(reach, exposed{"mount " + m.Src, m.Src})
	}
	if cwd != "" {
		reach = append(reach, exposed{"the working directory " + cwd, cwd})
	}
	reach = append(reach, exposed{"the island directory " + s.Dir, s.Dir})
	for _, g := range guarded {
		gp := realPath(g.path)
		for _, e := range reach {
			ep := realPath(e.path)
			if within(gp, ep) || within(ep, gp) {
				return fmt.Errorf("%s (%s) would be readable in the session through %s; keep it outside every mount", g.what, g.path, e.what)
			}
		}
	}
	return nil
}

// SecretLeaks names the places whose text holds the secret, verbatim or
// as JSON escapes it.
func SecretLeaks(secret string, places map[string]string) []string {
	if len(secret) < httpfwd.MinSecret {
		return []string{"(secret too short to look for)"}
	}
	q, _ := json.Marshal(secret)
	escaped := strings.Trim(string(q), `"`)
	var out []string
	for name, text := range places {
		if strings.Contains(text, secret) || strings.Contains(text, escaped) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// SessionEnvPlaces are the session's environment as the definition sets
// it, for SecretLeaks: env values, and passEnv values as the host has them.
func (s *Island) SessionEnvPlaces() map[string]string {
	places := map[string]string{}
	for k, v := range s.Env {
		places["env "+k] = v
	}
	for _, k := range s.PassEnv {
		if v, ok := os.LookupEnv(k); ok {
			places["passEnv "+k] = v
		}
	}
	return places
}

// hostRoots are where hosts keep their root certificates as one file:
// macOS and Alpine, Debian and NixOS, Fedora, openSUSE.
var hostRoots = []string{"/etc/ssl/cert.pem", "/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem"}

// HostRoots reads this host's root certificates, which verify an http
// route's upstream in a forwarder container.
func HostRoots() ([]byte, error) {
	for _, p := range hostRoots {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if x509.NewCertPool().AppendCertsFromPEM(b) {
			return b, nil
		}
	}
	return nil, fmt.Errorf("no root certificates found on this host (looked in %s)", strings.Join(hostRoots, ", "))
}

// writeInPlace writes data to p unless it already holds it, through the
// same inode, so a bind mount of p sees the change.
func writeInPlace(p string, data []byte, mode fs.FileMode) error {
	if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, data) {
		return os.Chmod(p, mode)
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(p, mode)
}

// writeAtomic replaces p with data, so a reader never sees half a key.
func writeAtomic(p string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+"-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
