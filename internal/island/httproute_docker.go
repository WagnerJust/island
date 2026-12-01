package island

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
)

// HTTP routes on docker (ADR 0008).
//
// The forwarder is ForwarderImage, already pinned and pulled, running the
// httpfwd program instead of socat. The program is embedded in this binary
// for linux on this machine's architecture, written to the state dir, and
// mounted read-only, so no image is built. Also mounted read-only, from the
// state dir: the route's leaf certificate and key, the secret's copy, and
// the host's root certificates. The secret is a file, not an environment
// variable, so `docker inspect` of the forwarder doesn't show it. The
// forwarder runs as the host user, so a 0600 file is readable to it.

// In the forwarder container.
const (
	httpFwdBin    = "/run/island/httpfwd"
	httpFwdLeaf   = "/run/island/leaf.crt"
	httpFwdKey    = "/run/island/leaf.key"
	httpFwdSecret = "/run/island/secret"
	httpFwdRoots  = "/run/island/roots.pem"
)

// httpFwdVersion changes when the forwarder's container arguments change
// shape, so Up replaces forwarders made by an older binary.
const httpFwdVersion = "1"

// httpForwarder is everything one http route's forwarder container is made
// from.
type httpForwarder struct {
	Name, Network string
	Route         Route
	Up            string // ip:port, resolved on the host
	Files         HTTPRouteFiles
	Bin, BinHash  string // the program on the host
	Roots         string // the roots file on the host
	User          string // uid:gid
	// Image is what the forwarder runs from: forwarderRef(), or
	// ForwarderImage when unset.
	Image string
}

func (f httpForwarder) image() string {
	if f.Image != "" {
		return f.Image
	}
	return ForwarderImage
}

// spec is what makes a forwarder correct, apart from its program: a running
// forwarder whose spec label matches is never recreated.
func (f httpForwarder) spec() string {
	leaf, _ := os.ReadFile(f.Files.Leaf)
	h := sha256.New()
	for _, v := range []string{httpFwdVersion, ForwarderImage, f.Network, f.Up, strconv.Itoa(f.Route.Port), strings.ToLower(f.Route.Host),
		f.Route.Inject.Header, f.Route.Inject.Prefix, httpfwd.Fingerprint(leaf), f.Files.Leaf, f.Files.LeafKey, f.Files.Secret, f.Roots, f.User} {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// flags are the program's arguments, for serving or, with -probe, check.
func (f httpForwarder) flags() []string {
	return []string{"-host", f.Route.Host, "-port", strconv.Itoa(f.Route.Port), "-upstream", f.Up,
		"-header", f.Route.Inject.Header, "-prefix", f.Route.Inject.Prefix,
		"-secret", httpFwdSecret, "-cert", httpFwdLeaf, "-key", httpFwdKey, "-roots", httpFwdRoots}
}

func httpROMount(src, dst string) string { return "type=bind,src=" + src + ",dst=" + dst + ",readonly" }

// runArgs is the forwarder's `docker run`. Like a socat forwarder it is on
// the island network under the route's host name, and gets the bridge
// after; unlike one, it runs as the host user with a read-only root, and
// binds the route's port without a capability.
func (f httpForwarder) runArgs(s *Island) []string {
	args := []string{"run", "-d", "--name", f.Name,
		"--network", f.Network, "--network-alias", f.Route.Host,
		"--label", "island=" + s.Name, "--label", "island.role=forwarder", "--label", "island.state=" + s.stateLabel(), "--label", "island.upstream=" + f.Up,
		"--label", "island.fwdlog=" + ForwarderLogVersion, "--label", "island.route=" + net.JoinHostPort(f.Route.Host, strconv.Itoa(f.Route.Port)),
		"--label", "island.route.type=" + RouteHTTP, "--label", "island.http=" + f.spec(), "--label", "island.httpfwd=" + f.BinHash,
		"--restart", restartPolicyNo, "--cap-drop=ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--user", f.User, "--sysctl", "net.ipv4.ip_unprivileged_port_start=0",
		"--log-driver", "local", "--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--mount", httpROMount(f.Bin, httpFwdBin), "--mount", httpROMount(f.Files.Leaf, httpFwdLeaf), "--mount", httpROMount(f.Files.LeafKey, httpFwdKey),
		"--mount", httpROMount(f.Files.Secret, httpFwdSecret), "--mount", httpROMount(f.Roots, httpFwdRoots),
		"--entrypoint", httpFwdBin, f.image()}
	return append(args, f.flags()...)
}

// httpForwarders prepares every http route's files and describes its
// forwarder. nw is the island network.
func (s *Island) httpForwarders(nw string) ([]httpForwarder, error) {
	routes := s.HTTPRoutes()
	if len(routes) == 0 {
		return nil, nil
	}
	b, hash, err := httpfwd.Binary(runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	dir, err := s.httpDir()
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, "httpfwd-"+hash)
	if fi, err := os.Stat(bin); err != nil || fi.Size() != int64(len(b)) {
		if err := writeAtomic(bin, b, 0o755); err != nil {
			return nil, err
		}
	}
	roots, err := HostRoots()
	if err != nil {
		return nil, err
	}
	rootsPath := filepath.Join(dir, "roots.pem")
	if err := writeInPlace(rootsPath, roots, 0o644); err != nil {
		return nil, err
	}
	var out []httpForwarder
	for _, r := range routes {
		up, err := Upstream(r)
		if err != nil {
			return nil, err
		}
		// The address is part of the spec, so keep the one a running
		// forwarder already dials while the name still answers with it. A
		// name with several addresses (most APIs) would otherwise change the
		// spec, and recreate the forwarder under its sessions, on every up.
		cur, _ := docker("inspect", "--format", `{{index .Config.Labels "island.upstream"}} {{.State.Running}}`, s.forwarderName(r))
		up = keptUpstream(strings.Fields(cur), up, func(a string) bool { return UpstreamAnswered(a, r) })
		files, err := s.PrepareHTTPRoute(r, time.Now())
		if err != nil {
			return nil, err
		}
		out = append(out, httpForwarder{Name: s.forwarderName(r), Network: nw, Route: r, Up: up, Files: *files,
			Bin: bin, BinHash: hash, Roots: rootsPath, User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())})
	}
	if _, err := s.WriteHTTPBundle(); err != nil {
		return nil, err
	}
	return out, nil
}

// upHTTPForwarders is Up for the http routes, which Up's own loop skips. A
// running forwarder with the right spec is left alone; one running an older
// program is replaced only while no session runs, as socat forwarders that
// predate logging are.
func (s *Island) upHTTPForwarders(nw string, sessions []string, want map[string]bool) error {
	fs, err := s.httpForwarders(nw)
	if err != nil {
		return err
	}
	for _, f := range fs {
		want[f.Name] = true
		cur, _ := docker("inspect", "--format", `{{index .Config.Labels "island.http"}} {{.State.Running}} {{index .Config.Labels "island.httpfwd"}}`, f.Name)
		c := strings.Fields(cur)
		current := len(c) == 3 && c[0] == f.spec() && c[1] == "true"
		switch {
		case current && c[2] == f.BinHash:
			s.keptForwarder(f.Name)
			continue
		case current && len(sessions) > 0:
			fmt.Fprintf(os.Stderr, "island: warning: forwarder %s runs an older httpfwd; kept, because sessions are running (%s). "+
				"The next up with no sessions replaces it.\n", f.Name, strings.Join(sessions, ", "))
			s.keptForwarder(f.Name)
			continue
		}
		s.removeForwarder(f.Name, f.Route)
		f.Image = forwarderRef()
		if _, err := docker(f.runArgs(s)...); err != nil {
			return err
		}
		if _, err := docker("network", "connect", "bridge", f.Name); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "  route  %s:%d -> %s (http: TLS terminated, sets %s)\n", f.Route.Host, f.Route.Port, f.Up, f.Route.Inject.Header)
	}
	return nil
}

// httpSessionArgs are what a session of an island with http routes adds:
// the CA bundle, read-only, and CAEnv pointing at it. It refuses a session
// that could read a secret or a key.
func (s *Island) httpSessionArgs(mounts []ResolvedMount, cwd string) ([]string, error) {
	if len(s.HTTPRoutes()) == 0 {
		return nil, nil
	}
	if err := s.HTTPExposure(mounts, cwd); err != nil {
		return nil, err
	}
	// Never let docker create a missing mount source.
	bundle, err := s.HTTPBundle()
	if err != nil {
		return nil, err
	}
	args := []string{"--mount", httpROMount(bundle, SessionCA)}
	for _, k := range CAEnv {
		args = append(args, "-e", k+"="+SessionCA)
	}
	return args, nil
}

// httpProbes marks http routes' probes: listed as such, and their second
// leg is the forwarder's own verified TLS connection to the upstream rather
// than socat's TCP connect.
func (s *Island) httpProbes(ps []Probe) []Probe {
	byName := map[string]Route{}
	for _, r := range s.HTTPRoutes() {
		byName[s.forwarderName(r)] = r
	}
	for i, p := range ps {
		r, ok := byName[p.Forwarder]
		if !ok || p.Forwarder == "" {
			continue
		}
		f := httpForwarder{Route: r, Up: p.Upstream}
		ps[i].Why = "http route: TLS terminated, sets " + r.Inject.Header
		ps[i].Leg = append([]string{httpFwdBin, "-probe"}, f.flags()...)
	}
	return ps
}

// leg is the command a route probe runs in its forwarder: does the
// forwarder reach the upstream.
func (p Probe) leg() []string {
	if len(p.Leg) > 0 {
		return p.Leg
	}
	return []string{"socat", "-T3", "/dev/null", "TCP:" + p.Upstream + ",connect-timeout=3"}
}

// checkHTTPSecrets is check's control for each http route: the secret must
// be nowhere a session can read it. It looks, on the host, in the session's
// env as the definition sets it, in the session image's config and build
// history, and in the forwarder's whole `docker inspect`; and it refuses a
// secret file or the state dir under a mount or the island directory. The
// working directory varies by session, so Run checks that one. It prints
// one line per route and returns how many failed.
func (s *Island) checkHTTPSecrets() int {
	bad := 0
	for _, r := range s.HTTPRoutes() {
		label := "secret for " + net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
		ok, why := s.httpSecretHidden(r)
		mark, verb := "ok  ", "hidden"
		if !ok {
			mark, verb = "FAIL", "readable"
			bad++
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, label, verb, why)
	}
	return bad
}

func (s *Island) httpSecretHidden(r Route) (bool, string) {
	v, err := ReadSecret(r)
	if err != nil {
		return false, err.Error()
	}
	mounts, err := s.ResolveMounts()
	if err != nil {
		return false, err.Error()
	}
	if err := s.HTTPExposure(mounts, ""); err != nil {
		return false, err.Error()
	}
	places := s.SessionEnvPlaces()
	img, err := docker("image", "inspect", s.Image)
	if err != nil {
		return false, "can't inspect the session image: " + err.Error()
	}
	places["the session image's config"] = img
	if hist, err := docker("history", "--no-trunc", "--format", "{{.CreatedBy}}", s.Image); err == nil {
		places["the session image's build history"] = hist
	}
	fwd, err := docker("inspect", s.forwarderName(r))
	if err != nil {
		return false, "can't inspect the forwarder: " + err.Error()
	}
	places["the forwarder's docker inspect"] = fwd
	if leaks := SecretLeaks(v, places); len(leaks) > 0 {
		return false, "found in " + strings.Join(leaks, ", ")
	}
	return true, "not in the session's env, image or mounts, nor the forwarder's config; the forwarder reads it from a file"
}

// keptUpstream is the address an http forwarder should dial: the one its
// running forwarder has (cur is its upstream label and running state) when
// that is still among the route's answers, else the fresh answer.
func keptUpstream(cur []string, fresh string, answered func(string) bool) string {
	if len(cur) == 2 && cur[1] == "true" && cur[0] != fresh && answered(cur[0]) {
		return cur[0]
	}
	return fresh
}
