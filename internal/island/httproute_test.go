package island

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WagnerJust/island/internal/httpfwd"
)

const httpTestSecret = "sk-test-0123456789"

func loadHTTPBody(t *testing.T, body string) (*Island, error) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	t.Setenv("ISLAND_ISOLATION", "")
	write(t, filepath.Join(root, "box", ConfigFile), body)
	return LoadWith("box", LoadOptions{})
}

func TestHTTPRouteValidation(t *testing.T) {
	ok := []string{
		`{"command":["x"],"routes":[{"host":"api.test","port":443}]}`,
		`{"command":["x"],"routes":[{"host":"api.test","port":443,"type":"tcp"}]}`,
		`{"command":["x"],"routes":[{"host":"api.test","port":443,"type":"http","inject":{"header":"x-api-key","env":"API_KEY"}}]}`,
		`{"command":["x"],"routes":[{"host":"api.test","port":443,"type":"http","inject":{"header":"Authorization","prefix":"Bearer ","file":"~/.secrets/api"}}]}`,
		// A dummy under the same name is how a client that insists on a key
		// gets one; the forwarder replaces the header it sends.
		`{"command":["x"],"env":{"API_KEY":"dummy"},"routes":[{"host":"api.test","port":443,"type":"http","inject":{"header":"x-api-key","env":"API_KEY"}}]}`,
	}
	for _, b := range ok {
		if _, err := loadHTTPBody(t, b); err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
	bad := map[string]string{
		"unknown type":   `{"command":["x"],"routes":[{"host":"a","port":1,"type":"udp"}]}`,
		"inject on tcp":  `{"command":["x"],"routes":[{"host":"a","port":1,"inject":{"header":"x","env":"K"}}]}`,
		"http no inject": `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http"}]}`,
		"literal value":  `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","value":"sk-123456789"}}]}`,
		"env and file":   `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","env":"K","file":"/k"}}]}`,
		"neither":        `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x"}}]}`,
		"no header":      `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"env":"K"}}]}`,
		"host header":    `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"Host","env":"K"}}]}`,
		"bad env name":   `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","env":"A-B"}}]}`,
		"relative file":  `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","file":"secret"}}]}`,
		"prefix newline": `{"command":["x"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","prefix":"a\nb","env":"K"}}]}`,
		"passEnv secret": `{"command":["x"],"passEnv":["K"],"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","env":"K"}}]}`,
		"sets node ca":   `{"command":["x"],"env":{"NODE_EXTRA_CA_CERTS":"/x"},"routes":[{"host":"a","port":1,"type":"http","inject":{"header":"x","env":"K"}}]}`,
	}
	for name, b := range bad {
		if _, err := loadHTTPBody(t, b); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRefuseHTTPRoutes(t *testing.T) {
	s := &Island{Config: Config{Routes: []Route{{Host: "a", Port: 80}}}}
	if err := RefuseHTTPRoutes(s, "x"); err != nil {
		t.Error(err)
	}
	s.Routes = append(s.Routes, Route{Host: "b", Port: 443, Type: RouteHTTP})
	if err := RefuseHTTPRoutes(s, "vm/apple-container"); err == nil || !strings.Contains(err.Error(), "b:443") {
		t.Errorf("got %v", err)
	}
}

// httpBox is a loaded-looking island with one http route whose secret is
// in a file, and a state dir of its own.
func httpBox(t *testing.T) (*Island, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	secret := filepath.Join(home, ".secrets", "api")
	write(t, secret, httpTestSecret+"\n")
	dir := filepath.Join(home, "box")
	os.MkdirAll(dir, 0o755)
	return &Island{Name: "box", Dir: dir, Engine: "docker", Config: Config{Isolation: "container", Image: "island-box",
		Routes: []Route{
			{Host: "plain.test", Port: 80},
			{Host: "API.test", Port: 443, Type: RouteHTTP, Inject: &Inject{Header: "x-api-key", File: "~/.secrets/api"}},
		}}}, secret
}

func TestReadSecret(t *testing.T) {
	s, secret := httpBox(t)
	r := s.HTTPRoutes()[0]
	if v, err := ReadSecret(r); err != nil || v != httpTestSecret {
		t.Fatalf("file: %q %v", v, err)
	}
	write(t, secret, "short")
	if _, err := ReadSecret(r); err == nil {
		t.Error("short secret accepted")
	}
	r.Inject = &Inject{Header: "x", Env: "ISLAND_TEST_SECRET"}
	t.Setenv("ISLAND_TEST_SECRET", "")
	os.Unsetenv("ISLAND_TEST_SECRET")
	if _, err := ReadSecret(r); err == nil || !strings.Contains(err.Error(), "isn't set") {
		t.Errorf("unset env: %v", err)
	}
	t.Setenv("ISLAND_TEST_SECRET", httpTestSecret)
	if v, err := ReadSecret(r); err != nil || v != httpTestSecret {
		t.Errorf("env: %q %v", v, err)
	}
}

func TestPrepareHTTPRoute(t *testing.T) {
	s, secret := httpBox(t)
	r := s.HTTPRoutes()[0]
	now := time.Now()
	f, err := s.PrepareHTTPRoute(r, now)
	if err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{f.CAKey: 0o600, f.LeafKey: 0o600, f.Secret: 0o600, f.CACert: 0o644, f.Leaf: 0o644} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %o, want %o", filepath.Base(p), fi.Mode().Perm(), mode)
		}
	}
	if fi, _ := os.Stat(filepath.Dir(f.Secret)); fi.Mode().Perm() != 0o700 {
		t.Errorf("http dir mode %o", fi.Mode().Perm())
	}
	ca, _ := os.ReadFile(f.CACert)
	leaf, _ := os.ReadFile(f.Leaf)
	if err := httpfwd.LeafValid(leaf, ca, "api.test", now); err != nil {
		t.Fatal(err)
	}
	secretInode := httpInode(t, f.Secret)

	// Again: the same CA and leaf, so a forwarder made from them stays
	// correct; and a rotated secret lands in the same file.
	write(t, secret, "sk-rotated-987654321")
	g, err := s.PrepareHTTPRoute(r, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ca2, _ := os.ReadFile(g.CACert)
	leaf2, _ := os.ReadFile(g.Leaf)
	if string(ca2) != string(ca) || string(leaf2) != string(leaf) {
		t.Error("CA or leaf replaced on a second prepare")
	}
	if b, _ := os.ReadFile(g.Secret); strings.TrimSpace(string(b)) != "sk-rotated-987654321" {
		t.Errorf("secret copy %q", b)
	}
	if httpInode(t, g.Secret) != secretInode {
		t.Error("secret copy replaced rather than rewritten: a forwarder's bind mount would keep the old one")
	}

	// Near expiry the leaf is renewed, under the same CA.
	h, err := s.PrepareHTTPRoute(r, now.Add(380*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	leaf3, _ := os.ReadFile(h.Leaf)
	if string(leaf3) == string(leaf) {
		t.Error("leaf not renewed near expiry")
	}
	if ca3, _ := os.ReadFile(h.CACert); string(ca3) != string(ca) {
		t.Error("CA changed on leaf renewal")
	}
}

func httpInode(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return httpStatIno(fi)
}

func TestWriteHTTPBundle(t *testing.T) {
	s, _ := httpBox(t)
	if _, err := s.HTTPBundle(); err == nil {
		t.Error("bundle before up")
	}
	if _, err := s.WriteHTTPBundle(); err == nil {
		t.Error("bundle written with no CA")
	}
	t.Setenv("OTHER_SECRET", httpTestSecret)
	s.Routes = append(s.Routes,
		Route{Host: "api.test", Port: 8443, Type: RouteHTTP, Inject: &Inject{Header: "x-api-key", Env: "OTHER_SECRET"}},
		Route{Host: "two.test", Port: 443, Type: RouteHTTP, Inject: &Inject{Header: "x-api-key", Env: "OTHER_SECRET"}})
	for _, r := range s.HTTPRoutes() {
		if _, err := s.PrepareHTTPRoute(r, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.WriteHTTPBundle()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if n := strings.Count(string(b), "BEGIN CERTIFICATE"); n != 2 {
		t.Errorf("bundle has %d certificates, want one per host", n)
	}
	if strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("bundle holds a key")
	}
	if got, err := s.HTTPBundle(); err != nil || got != p {
		t.Errorf("HTTPBundle = %q, %v", got, err)
	}
}

func TestHTTPExposure(t *testing.T) {
	s, secret := httpBox(t)
	home := os.Getenv("HOME")
	state, _ := s.StateDir()
	os.MkdirAll(filepath.Join(state, "http"), 0o700)
	project := filepath.Join(home, "project")
	os.MkdirAll(project, 0o755)
	if err := s.HTTPExposure([]ResolvedMount{{Src: project, Dst: project}}, project); err != nil {
		t.Errorf("unrelated mount: %v", err)
	}
	for name, c := range map[string]struct {
		mounts []ResolvedMount
		cwd    string
	}{
		"secret's directory mounted": {[]ResolvedMount{{Src: filepath.Dir(secret), Dst: "/x"}}, ""},
		"home mounted":               {[]ResolvedMount{{Src: home, Dst: home, RO: true}}, ""},
		"state dir mounted":          {[]ResolvedMount{{Src: filepath.Join(home, "state"), Dst: "/s"}}, ""},
		"one file of the state dir":  {[]ResolvedMount{{Src: filepath.Join(state, "http", "ca-bundle.crt"), Dst: "/s"}}, ""},
		"cwd holds the secret":       {nil, filepath.Dir(secret)},
		"the secret is the mount":    {[]ResolvedMount{{Src: secret, Dst: "/k"}}, ""},
	} {
		if err := s.HTTPExposure(c.mounts, c.cwd); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A secret inside the island directory could be built into the image,
	// and travels with the definition wherever it is copied.
	inDir := filepath.Join(s.Dir, "secret")
	write(t, inDir, httpTestSecret)
	s.Routes[1].Inject.File = inDir
	if err := s.HTTPExposure(nil, ""); err == nil {
		t.Error("secret in the island dir: no error")
	}
}

func TestSecretLeaks(t *testing.T) {
	places := map[string]string{
		"env K":       httpTestSecret,
		"image":       `{"Env":["A=b"]}`,
		"inspect":     `{"Args":["-secret","/run/island/secret"]}`,
		"embedded":    "x=" + httpTestSecret + ";",
		"json escape": `"sk-<` + "tail" + `"`,
	}
	got := SecretLeaks(httpTestSecret, places)
	if !slices.Equal(got, []string{"embedded", "env K"}) {
		t.Errorf("got %v", got)
	}
	if got := SecretLeaks("sk-<tail", places); !slices.Equal(got, []string{"json escape"}) {
		t.Errorf("escaped: got %v", got)
	}
	if got := SecretLeaks("abc", places); len(got) == 0 {
		t.Error("a secret too short to look for passed as hidden")
	}
}

func testHTTPForwarder(t *testing.T) (*Island, httpForwarder) {
	s, _ := httpBox(t)
	r := s.HTTPRoutes()[0]
	files, err := s.PrepareHTTPRoute(r, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return s, httpForwarder{Name: s.forwarderName(r), Network: s.Network(), Route: r, Up: "100.64.0.9:443", Files: *files,
		Bin: "/state/httpfwd-abc", BinHash: "abc", Roots: "/state/roots.pem", User: "501:20"}
}

func TestHTTPForwarderArgs(t *testing.T) {
	s, f := testHTTPForwarder(t)
	args := f.runArgs(s)
	line := strings.Join(args, " ")
	if strings.Contains(line, httpTestSecret) {
		t.Fatal("forwarder args hold the secret")
	}
	for _, want := range []string{
		"--network island-box --network-alias API.test",
		"--label island.role=forwarder",
		"--label island.route.type=http",
		"--label island.upstream=100.64.0.9:443",
		"--cap-drop=ALL", "--read-only", "--user 501:20", "no-new-privileges",
		"--mount type=bind,src=" + f.Files.Secret + ",dst=" + httpFwdSecret + ",readonly",
		"--mount type=bind,src=" + f.Files.LeafKey + ",dst=" + httpFwdKey + ",readonly",
		"--entrypoint " + httpFwdBin + " " + ForwarderImage,
		"-upstream 100.64.0.9:443", "-header x-api-key",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in\n%s", want, line)
		}
	}
	if strings.Contains(line, f.Files.CAKey) || strings.Contains(line, "ca.key") {
		t.Error("the CA key reaches the forwarder")
	}
	if strings.Contains(line, "-e ") || strings.Contains(line, "--env") {
		t.Error("forwarder gets environment variables")
	}
	for i, a := range args {
		if a == "--mount" && !strings.HasSuffix(args[i+1], ",readonly") {
			t.Errorf("mount %s is writable", args[i+1])
		}
	}
}

func TestHTTPForwarderSpec(t *testing.T) {
	_, f := testHTTPForwarder(t)
	a := f.spec()
	if f.spec() != a {
		t.Fatal("spec isn't stable")
	}
	// The program's hash isn't part of the spec: a new program alone is
	// replaced only while no session runs.
	g := f
	g.BinHash, g.Bin = "def", "/state/httpfwd-def"
	if g.spec() == a && g.Bin == f.Bin {
		t.Fatal("unreachable")
	}
	g.Bin = f.Bin
	if g.spec() != a {
		t.Error("BinHash changes the spec")
	}
	for name, mod := range map[string]func(*httpForwarder){
		"upstream": func(h *httpForwarder) { h.Up = "100.64.0.10:443" },
		"header":   func(h *httpForwarder) { r := *h.Route.Inject; r.Header = "authorization"; h.Route.Inject = &r },
		"prefix":   func(h *httpForwarder) { r := *h.Route.Inject; r.Prefix = "Bearer "; h.Route.Inject = &r },
		"user":     func(h *httpForwarder) { h.User = "0:0" },
	} {
		h := f
		mod(&h)
		if h.spec() == a {
			t.Errorf("%s change keeps the spec", name)
		}
	}
}

func TestHTTPSessionArgs(t *testing.T) {
	s, _ := httpBox(t)
	if _, err := s.httpSessionArgs(nil, ""); err == nil || !strings.Contains(err.Error(), "island up") {
		t.Errorf("before up: %v", err)
	}
	for _, r := range s.HTTPRoutes() {
		s.PrepareHTTPRoute(r, time.Now())
	}
	bundle, err := s.WriteHTTPBundle()
	if err != nil {
		t.Fatal(err)
	}
	args, err := s.httpSessionArgs(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--mount", "type=bind,src=" + bundle + ",dst=" + SessionCA + ",readonly",
		"-e", "NODE_EXTRA_CA_CERTS=" + SessionCA, "-e", "ISLAND_HTTP_CA=" + SessionCA}
	if !slices.Equal(args, want) {
		t.Errorf("got %q", args)
	}
	home := os.Getenv("HOME")
	if _, err := s.httpSessionArgs([]ResolvedMount{{Src: home, Dst: home}}, ""); err == nil {
		t.Error("home mounted: session allowed")
	}
	plain := &Island{Config: Config{Routes: []Route{{Host: "a", Port: 1}}}}
	if args, err := plain.httpSessionArgs(nil, ""); err != nil || args != nil {
		t.Errorf("no http routes: %q %v", args, err)
	}
}

func TestHTTPProbes(t *testing.T) {
	s, _ := httpBox(t)
	s.Routes[0].Upstream, s.Routes[1].Upstream = "10.0.0.1", "10.0.0.2"
	ps := s.Probes()
	var plain, http *Probe
	for i := range ps {
		switch ps[i].Forwarder {
		case s.forwarderName(s.Routes[0]):
			plain = &ps[i]
		case s.forwarderName(s.Routes[1]):
			http = &ps[i]
		}
	}
	if plain == nil || http == nil {
		t.Fatalf("probes %+v", ps)
	}
	if plain.Why != "route" || plain.Leg != nil || plain.leg()[0] != "socat" {
		t.Errorf("plain route probe changed: %+v", plain)
	}
	if !strings.HasPrefix(http.Why, "http route") {
		t.Errorf("http probe why %q", http.Why)
	}
	leg := strings.Join(http.leg(), " ")
	if !strings.HasPrefix(leg, httpFwdBin+" -probe ") || !strings.Contains(leg, "-upstream 10.0.0.2:443") {
		t.Errorf("http leg %q", leg)
	}
}

func httpStatIno(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

func TestKeptUpstream(t *testing.T) {
	yes, no := func(string) bool { return true }, func(string) bool { return false }
	for _, c := range []struct {
		name     string
		cur      []string
		answered func(string) bool
		want     string
	}{
		{"no forwarder", nil, yes, "2.2.2.2:443"},
		{"stopped forwarder", []string{"1.1.1.1:443", "false"}, yes, "2.2.2.2:443"},
		{"running, still answered: kept", []string{"1.1.1.1:443", "true"}, yes, "1.1.1.1:443"},
		{"running, no longer answered: moved", []string{"1.1.1.1:443", "true"}, no, "2.2.2.2:443"},
		{"running, same address", []string{"2.2.2.2:443", "true"}, no, "2.2.2.2:443"},
	} {
		if got := keptUpstream(c.cur, "2.2.2.2:443", c.answered); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
