package island

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Backend runs islands under one isolation with one engine: containers
// through docker, micro-VMs through docker's krun runtime or Apple's
// `container`, or native macOS processes under Seatbelt.
//
// Every backend must keep ADR 0002's boundary: writes only to the working
// directory and the read-write mounts, network only to the routes, and a
// Check that proves both, with controls that must fail.
type Backend interface {
	// Build prepares whatever the island runs from (an image, a profile).
	Build(s *Island, extra []string) error
	// Up creates the network side: forwarders, proxies, networks. Idempotent,
	// and it must not cut the connections of sessions already running.
	Up(s *Island) error
	// Down removes what Up created, refusing while sessions run.
	Down(s *Island) error
	// Check proves the boundary: every route connects, every control fails.
	// It brings the island up first if it needs to.
	Check(s *Island) error
	// Args is the full command line Run would execute in cwd, program name
	// first, for `island args`.
	Args(s *Island, cmd []string, cwd string) ([]string, error)
	// Run runs cmd in the current directory. It may replace this process.
	Run(s *Island, cmd []string) error
}

// Isolations, weakest to strongest kernel boundary.
var Isolations = []string{"seatbelt", "container", "vm"}

var registry = map[string]Backend{}

// Register makes a backend available for isolation with engine. Backends in
// other packages call it from init; cmd/island imports them.
func Register(isolation, engine string, b Backend) {
	registry[isolation+"/"+engine] = b
}

// Engines lists the registered isolation/engine pairs, for error messages.
func Engines() []string {
	var ks []string
	for k := range registry {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// DefaultEngine is the engine an isolation runs with: docker for containers
// everywhere, docker's krun runtime for VMs on Linux, Apple's `container` for
// VMs on macOS, and Seatbelt for seatbelt.
func DefaultEngine(isolation string) string { return EngineFor(runtime.GOOS, isolation) }

// EngineFor is the engine an isolation uses on a machine running goos. A
// island rendered for another machine (ADR 0011) is built for that
// machine's engine: on Linux `container` and `vm` both run from one docker
// image, so a Mac builds a Linux target's vm images with docker too.
func EngineFor(goos, isolation string) string {
	switch isolation {
	case "container":
		return "docker"
	case "vm":
		if goos == "darwin" {
			return "apple-container"
		}
		return "docker"
	case "seatbelt":
		return "seatbelt"
	}
	return ""
}

// Backend resolves the island's isolation and engine to a registered
// backend.
func (s *Island) Backend() (Backend, error) {
	engine := s.Engine
	if engine == "" {
		engine = DefaultEngine(s.Isolation)
	}
	b, ok := registry[s.Isolation+"/"+engine]
	if !ok && s.Foreign() {
		where := "a machine that has it"
		if engine == "apple-container" {
			where = "a Mac"
		}
		return nil, fmt.Errorf("island %s is for %s/%s, where isolation %s runs on %s, which this machine doesn't have: build and export it on %s",
			s.Name, s.Target.OS, s.Target.Arch, s.Isolation, engine, where)
	}
	if !ok {
		return nil, fmt.Errorf("isolation %q with engine %q isn't available in this build (have: %s)",
			s.Isolation, engine, strings.Join(Engines(), ", "))
	}
	return b, nil
}

// dockerBackend is the original design: an internal docker network, socat
// forwarders, and a session container. With isolation "vm" every container
// that stands in for a session also gets the krun runtime (vm.go).
type dockerBackend struct{}

func init() {
	Register("container", "docker", dockerBackend{})
	Register("vm", "docker", dockerBackend{})
}

func (dockerBackend) Build(s *Island, extra []string) error { return s.Build(extra) }
func (dockerBackend) Up(s *Island) error                    { return s.Up() }
func (dockerBackend) Down(s *Island) error                  { return s.Down() }

// Check holds a use of the forwarders for the check's length, like a
// session, and reaps them after unless a session uses them (ADR 0013). The
// refresher is there for a check that dies first (^C, a kill): it reaps
// once this process is gone.
func (dockerBackend) Check(s *Island) error {
	CheckDisk(DockerDisk(), StateDisk(s))
	return s.holdingForwarders(checkName(s), s.Check)
}

// holdingForwarders runs probe while holding a use of the forwarders as id,
// then reaps and says what the reap did.
func (s *Island) holdingForwarders(id string, probe func() error) error {
	claim, err := s.ClaimForwarders(id)
	if err != nil {
		return err
	}
	s.StartRefresher(id)
	err = probe()
	if why := claim.End(); why != "" && len(s.Routes) > 0 {
		fmt.Fprintf(os.Stderr, "  forwarders %s\n", why)
	}
	return err
}
func (dockerBackend) Args(s *Island, cmd []string, cwd string) ([]string, error) {
	a, err := s.RunArgs(cmd, true, cwd)
	if err != nil {
		return nil, err
	}
	return append([]string{"docker"}, a...), nil
}
func (dockerBackend) Run(s *Island, cmd []string) error { return s.Exec(cmd) }

// HasImage, SessionImage and BuildFlag make docker an ImageStore: a
// session runs the definition's image itself, under container and vm alike.
func (dockerBackend) HasImage(ref string) bool {
	_, err := docker("image", "inspect", ref)
	return err == nil
}
func (dockerBackend) SessionImage(s *Island) string { return s.Image }
func (dockerBackend) BuildFlag() string             { return "" }

// Session is one running session, as `island ps` lists it.
type Session struct {
	Island    string
	ID        string // the backend's handle: a container name, a pid
	Isolation string
	Engine    string
	Cwd       string
	Started   time.Time
}

// Observer is what a backend implements to show what its sessions are doing.
// It's optional: a backend without it shows as "not observable" in ps and
// logs, rather than as having nothing running.
type Observer interface {
	// Sessions lists this backend's running sessions, across every island.
	Sessions() ([]Session, error)
	// Logs writes the island's connection log since a time, oldest first,
	// one line per event in LogLine's format. Allowed connections always;
	// blocked attempts where the backend can see them, and it says so.
	Logs(s *Island, since time.Time, w io.Writer) error
}

// LogLine is the one format every backend's connection log uses:
//
//	2026-11-14T19:04:05Z  <session>  allow  homeserver:80  via 203.0.113.10:80
//	2026-11-14T19:04:09Z  <session>  block  1.1.1.1:443    no route
//
// session is "-" when the backend can't tell which session it was.
func LogLine(t time.Time, session, verdict, dest, detail string) string {
	if session == "" {
		session = "-"
	}
	return fmt.Sprintf("%s  %s  %s  %s  %s", t.UTC().Format(time.RFC3339), session, verdict, dest, detail)
}

// Backends lists each registered backend once, with the isolation/engine
// pairs it serves, for commands that look across all of them.
func Backends() map[Backend][]string {
	out := map[Backend][]string{}
	for _, k := range Engines() {
		out[registry[k]] = append(out[registry[k]], k)
	}
	return out
}

// Sessions implements Observer for docker: session containers carry labels
// for their island, isolation and working directory.
func (dockerBackend) Sessions() ([]Session, error) {
	out, err := docker("ps", "--filter", "label=island.role=session", "--format",
		`{{.Names}}	{{.Label "island"}}	{{.Label "island.isolation"}}	{{.Label "island.cwd"}}	{{.CreatedAt}}`)
	if err != nil || out == "" {
		return nil, err
	}
	var ss []Session
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 5 {
			continue
		}
		iso := f[2]
		if iso == "" {
			iso = "container" // sessions started before the label existed
		}
		started, _ := time.Parse("2006-01-02 15:04:05 -0700 MST", f[4])
		ss = append(ss, Session{Island: f[1], ID: f[0], Isolation: iso, Engine: "docker", Cwd: f[3], Started: started})
	}
	return ss, nil
}

// Logs implements Observer for docker: the forwarders' connections, from
// socat's own log (docker.go).
func (dockerBackend) Logs(s *Island, since time.Time, w io.Writer) error {
	return s.ConnLog(since, w)
}

// Stopper is what a backend implements to end one running session, as
// `island stop` and calling tools that remove sessions need. Killing the terminal or
// the client isn't enough everywhere: a krun session outlives its pane.
type Stopper interface {
	Stop(sess Session) error
}

// Stop ends a docker session container, giving it 10 seconds to exit.
func (dockerBackend) Stop(sess Session) error {
	_, err := docker("stop", "-t", "10", sess.ID)
	return err
}

// ImageMover is a backend whose islands run from images that can be
// written to a file and loaded from one, for `island export` and `import`:
// a machine that can't reach a registry gets them prebuilt. Seatbelt has no
// images and doesn't implement it.
type ImageMover interface {
	// Images are the references an island needs to check and run with no
	// registry: its own image and the engine's forwarder (and sidecar)
	// images, for the architecture the island is for. It fails when the
	// island isn't built. retag maps a saved name to the name the importer
	// must give it: helper images for another architecture are saved under
	// their own names so the builder's stay its own (ADR 0011). It is empty
	// when the island is for this machine's architecture.
	Images(s *Island) (refs []string, retag map[string]string, err error)
	// SaveImages writes the references' linux/<arch> variants, and no
	// other platform's, to one archive file.
	SaveImages(refs []string, file, arch string) error
	// LoadImages loads such an archive, references included.
	LoadImages(file, arch string) error
	// Tag gives the image src the name dst too.
	Tag(src, dst string) error
}

func (dockerBackend) Images(s *Island) ([]string, map[string]string, error) {
	if _, err := docker("image", "inspect", s.Image); err != nil {
		return nil, nil, s.NotBuilt(s.Image, "")
	}
	if got, err := dockerImageArch(s.Image, s.WantArch()); err != nil || got != s.WantArch() {
		if err != nil {
			got = "another platform"
		} else {
			got = "linux/" + got
		}
		owners, _ := s.Owners()
		return nil, nil, fmt.Errorf("image %s is %s, and island %s is for linux/%s: rebuild it (%s)",
			s.Image, got, s.Name, s.WantArch(), s.BuildHint(owners, ""))
	}
	refs, retag, err := helperImages(dockerHelperOps(), s.WantArch(), runtime.GOARCH)
	if err != nil {
		return nil, nil, err
	}
	return append([]string{s.Image}, refs...), retag, nil
}

func (dockerBackend) SaveImages(refs []string, file, arch string) error {
	_, err := dockerPlatform(arch, []string{"save"}, append([]string{"-o", file}, refs...)...)
	return err
}

func (dockerBackend) LoadImages(file, arch string) error {
	_, err := dockerPlatform(arch, []string{"load"}, "-q", "-i", file)
	return err
}

func (dockerBackend) Tag(src, dst string) error {
	_, err := docker("tag", src, dst)
	return err
}
