// Package island loads island definitions and turns them into docker
// invocations.
//
// An island is a directory holding an island.json and a Dockerfile. The
// directory is also the image's build context, so anything the image needs —
// a Ghidra install, a Linux build of a tool — is copied in next to them.
package island

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"text/template"
)

// ConfigFile is the name of an island's definition inside its directory.
const ConfigFile = "island.json"

// Route is one upstream the island may reach. Inside the island the host
// resolves to a forwarder that passes the connection through unchanged, so a
// client uses the same URL it would use on the host and TLS still verifies.
//
// Upstream, when set, is what the forwarder dials instead of Host: a name or
// address, or "host:port" to dial another port than Port too. Use it when
// Host does not resolve to an address reachable from a container, as when the
// island runs on the machine Host names, or to give the session a fixed name
// for a server that may move.
//
// Fetches states that the upstream can itself fetch arbitrary URLs (a search
// or fetch service, a proxy), which makes the route a way out of the
// boundary. Only the owner knows; check warns about every such route.
type Route struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Upstream string `json:"upstream,omitempty"`
	Fetches  bool   `json:"fetches,omitempty"`
	// Type is "tcp" (the default: pass-through) or "http", whose forwarder
	// terminates TLS to set Inject's header (ADR 0008, httproute.go).
	Type   string  `json:"type,omitempty"`
	Inject *Inject `json:"inject,omitempty"`
}

// Mount is a bind mount. Src may start with ~ (the host home directory) or be
// relative, in which case it is relative to the island directory. Dst defaults
// to Src, so configs that store absolute paths — PI's extension symlinks, its
// skill list — resolve inside the island exactly as they do outside it.
// A mount is read-only unless RW is set (mountmode.go); RO is accepted from
// definitions written when mounts were writable by default.
type Mount struct {
	Src string `json:"src"`
	Dst string `json:"dst,omitempty"`
	RO  bool   `json:"ro,omitempty"`
	RW  bool   `json:"rw,omitempty"`
}

// Config is the contents of island.json.
type Config struct {
	Description string            `json:"description,omitempty"`
	Image       string            `json:"image,omitempty"`
	Command     []string          `json:"command"`
	Shell       []string          `json:"shell,omitempty"`
	Cwd         string            `json:"cwd,omitempty"` // "rw" (default), "ro" or "none"
	Routes      []Route           `json:"routes"`
	Mounts      []Mount           `json:"mounts"`
	Env         map[string]string `json:"env,omitempty"`
	PassEnv     []string          `json:"passEnv,omitempty"`
	Memory      string            `json:"memory,omitempty"`
	CPUs        string            `json:"cpus,omitempty"`
	// Isolation is "container" (the host's kernel, namespaces and cgroups),
	// "vm" (a micro-VM per session, with its own kernel) or "seatbelt" (a
	// native macOS process under a Seatbelt profile). The default is the
	// strongest one Isolations holds.
	// $ISLAND_ISOLATION and --isolation override it for one invocation.
	Isolation string `json:"isolation,omitempty"`
	// Isolations is what the definition supports. Default container and vm:
	// a Dockerfile-based definition can't run under seatbelt.
	Isolations []string `json:"isolations,omitempty"`
}

// DefaultIsolations is what a definition supports when it doesn't say.
var DefaultIsolations = []string{"container", "vm"}

// Island is a loaded definition.
type Island struct {
	Name string
	Dir  string
	// Engine runs the isolation: "docker", "apple-container", "seatbelt".
	// LoadWith sets it to DefaultEngine(Isolation); empty, in an Island
	// built by hand, means the same.
	Engine string
	// IsolationFrom names what chose Isolation, such as "--isolation".
	IsolationFrom string
	// Target is the machine target.json says the island was rendered for,
	// or nil: this machine (ADR 0011).
	Target *Target
	Config

	// foreign lists how Target differs from this machine; empty when the
	// island is for this one.
	foreign []string

	// refreshing marks a refresher's up, which leaves stale forwarders to
	// the next real up (refresh_docker.go).
	refreshing bool
}

// Root is where named islands live: $ISLAND_HOME, else ~/.config/island.
func Root() (string, error) {
	if d := os.Getenv("ISLAND_HOME"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "island"), nil
}

// Resolve maps a command-line reference to an island directory. A reference
// containing a slash, or ".", is a path, so a definition kept in a repo works
// without being installed under Root; anything else is a name under Root.
func Resolve(ref string) (string, error) {
	if ref == "." || strings.ContainsRune(ref, '/') {
		return filepath.Abs(ref)
	}
	if !validName(ref) {
		return "", fmt.Errorf("invalid island name %q (use letters, digits, - and _)", ref)
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ref), nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// LoadOptions are the per-invocation inputs to LoadWith.
type LoadOptions struct {
	// Isolation is --isolation. $ISLAND_ISOLATION still wins over it.
	Isolation string
}

// Load reads and validates an island definition.
func Load(ref string) (*Island, error) { return LoadWith(ref, LoadOptions{}) }

// LoadWith reads and validates an island definition and resolves its
// isolation and engine.
func LoadWith(ref string, o LoadOptions) (*Island, error) {
	dir, err := Resolve(ref)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, ConfigFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no island at %s (create one with: island new %s)", dir, ref)
	}
	if err != nil {
		return nil, err
	}
	s := &Island{Name: strings.ToLower(filepath.Base(dir)), Dir: dir}
	if !validName(s.Name) {
		return nil, fmt.Errorf("island directory name %q must be lowercase letters, digits, - and _", filepath.Base(dir))
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s.Config); err != nil {
		if strings.Contains(err.Error(), `unknown field "hosts"`) {
			return nil, fmt.Errorf("%s: \"hosts\" (per-machine overrides) is no longer read: a definition is per machine, so move what it set on this machine into the definition itself", filepath.Join(dir, ConfigFile))
		}
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ConfigFile), err)
	}
	if len(s.Command) == 0 {
		return nil, fmt.Errorf("%s: command is empty", ConfigFile)
	}
	if len(s.Shell) == 0 {
		s.Shell = []string{"bash"}
	}
	switch s.Cwd {
	case "":
		s.Cwd = "rw"
	case "rw", "ro", "none":
	default:
		return nil, fmt.Errorf("%s: cwd must be rw, ro or none, not %q", ConfigFile, s.Cwd)
	}

	if s.Target, err = loadTarget(dir); err != nil {
		return nil, err
	}
	if s.Target != nil {
		here, err := ThisMachine()
		if err != nil {
			return nil, err
		}
		s.foreign = s.Target.Differences(here, s.Name)
	}
	if s.Image == "" {
		s.Image = DefaultImage(s.Name, s.Target)
	}
	if err := s.resolveIsolation(o.Isolation); err != nil {
		return nil, err
	}
	for _, r := range s.Routes {
		if r.Host == "" || r.Port < 1 || r.Port > 65535 {
			return nil, fmt.Errorf("%s: bad route %+v", ConfigFile, r)
		}
		if err := r.validUpstream(); err != nil {
			return nil, fmt.Errorf("%s: %w", ConfigFile, err)
		}
	}
	if err := s.validateHTTPRoutes(); err != nil {
		return nil, err
	}
	if err := s.validateCwdVar(); err != nil {
		return nil, err
	}
	if err := s.checkOwnerTarget(); err != nil {
		return nil, err
	}
	return s, nil
}

// resolveIsolation picks the isolation and its engine.
//
// Isolation resolves in this order: $ISLAND_ISOLATION, flag, the
// definition's own, then the strongest isolation the definition supports
// (vm unless its "isolations" leaves that out). The result must be one the definition
// supports. The engine is the one the isolation uses on the island's target
// (EngineFor), which for an island with no target is DefaultEngine's; a
// backend this build or machine lacks is Backend's to report.
func (s *Island) resolveIsolation(flag string) error {
	for _, iso := range s.Isolations {
		if !knownIsolation(iso) {
			return fmt.Errorf("%s: isolations: unknown isolation %q (have: %s)", ConfigFile, iso, strings.Join(Isolations, ", "))
		}
	}
	if len(s.Isolations) == 0 {
		s.Isolations = append([]string{}, DefaultIsolations...)
	}
	from := ""
	for _, c := range []struct{ v, from string }{
		{os.Getenv("ISLAND_ISOLATION"), "$ISLAND_ISOLATION"},
		{flag, "--isolation"},
		{s.Isolation, ConfigFile + " isolation"},
		{strongest(s.Isolations), "the built-in default"},
	} {
		if c.v != "" {
			s.Isolation, from = c.v, c.from
			break
		}
	}
	if !knownIsolation(s.Isolation) {
		return fmt.Errorf("isolation must be container, vm or seatbelt, not %q (from %s)", s.Isolation, from)
	}
	if !contains(s.Isolations, s.Isolation) {
		return fmt.Errorf("isolation %q (from %s): island %s supports %s",
			s.Isolation, from, s.Name, strings.Join(s.Isolations, ", "))
	}
	goos := runtime.GOOS
	if s.Target != nil {
		goos = s.Target.OS
	}
	s.Engine, s.IsolationFrom = EngineFor(goos, s.Isolation), from
	return nil
}

// strongest is the default isolation: the strongest kernel boundary the
// definition supports, so a machine that can't provide it refuses and says
// so, where a weaker default would run without anyone having chosen it.
func strongest(supported []string) string {
	for i := len(Isolations) - 1; i >= 0; i-- {
		if contains(supported, Isolations[i]) {
			return Isolations[i]
		}
	}
	return ""
}

func knownIsolation(s string) bool {
	return contains(Isolations, s)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Network is the island's internal docker network.
func (s *Island) Network() string { return "island-" + s.Name }

// ResolvedMount is a Mount with both ends made absolute.
type ResolvedMount struct {
	Src, Dst string
	RO       bool
	// CwdRel is, for a mount whose dst is under CwdVar, the path under
	// the working directory; "" for every other mount.
	CwdRel string
}

// ResolveMounts expands every mount and checks its source exists. A missing
// source is an error rather than something to let docker handle, because
// docker answers it by creating an empty root-owned directory on the host.
//
// It knows no working directory, so a dst under CwdVar comes back under
// CwdLabel: right for what check prints and for the write scope, which
// are the sources. A session's command line uses SessionMounts.
func (s *Island) ResolveMounts() ([]ResolvedMount, error) { return s.resolveMounts("") }

// resolveMounts is ResolveMounts with CwdVar expanded to cwd, or shown as
// CwdLabel when cwd is "".
func (s *Island) resolveMounts(cwd string) ([]ResolvedMount, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var out []ResolvedMount
	for _, m := range s.Mounts {
		if err := m.validate(); err != nil {
			return nil, err
		}
		src := expand(m.Src, home)
		if !filepath.IsAbs(src) {
			if m.Dst == "" {
				return nil, fmt.Errorf("mount %q: a source relative to the island directory needs a dst", m.Src)
			}
			src = filepath.Join(s.Dir, src)
		}
		dst, rel := src, ""
		if r, uses, err := cwdRel(m.Dst); err != nil {
			return nil, fmt.Errorf("mount %q: dst %w", m.Src, err)
		} else if uses {
			rel, dst = r, filepath.Join(CwdLabel, r)
			if cwd != "" {
				dst = filepath.Join(cwd, r)
			}
		} else if m.Dst != "" {
			dst = expand(m.Dst, home)
			if !filepath.IsAbs(dst) {
				return nil, fmt.Errorf("mount %q: dst %q must be absolute, start with ~, or start with %s", m.Src, m.Dst, CwdVar)
			}
		}
		if _, err := os.Stat(src); err != nil {
			return nil, fmt.Errorf("mount source %s: %w", src, err)
		}
		out = append(out, ResolvedMount{Src: src, Dst: dst, RO: !m.Writable(), CwdRel: rel})
	}
	return out, nil
}

func expand(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// List returns the names of the islands under Root.
func List() ([]string, error) {
	root, err := Root()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(root, e.Name(), ConfigFile)); err == nil {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// TemplateVars are substituted into every template file. They exist so the
// image can carry a user whose uid and home match the host's: files the agent
// writes in a mounted repo are then owned by you, and absolute paths under
// your home mean the same thing on both sides.
//
// Dir is the island's own directory, for files that must sit at the same path
// inside and out, like an agent's config dir.
type TemplateVars struct {
	Name, User, Home, UID, GID, Dir string
}

// SymlinkSuffix marks a template file that becomes a symlink: its rendered
// content, trimmed, is the target, and the link is named without the suffix.
// Embedded file systems can't hold real symlinks.
const SymlinkSuffix = ".symlink"

// SetupFile is a template's note on what only the user can fill in before the
// first run, such as a model endpoint. `new` prints it; it stays in the
// island directory.
const SetupFile = "SETUP.md"

// Setup is the island directory's SETUP.md, trimmed, or "" without one.
func Setup(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, SetupFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Templates lists the template names in fsys, which holds templates/<name>/.
func Templates(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, "templates")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// TemplateDescription reads a template's description from its island.json.
func TemplateDescription(fsys fs.FS, name string) string {
	b, err := fs.ReadFile(fsys, filepath.ToSlash(filepath.Join("templates", name, ConfigFile)))
	if err != nil {
		return ""
	}
	var c struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(b, &c)
	return c.Description
}

// New writes template tmpl from fsys into the directory for ref, rendered
// for this machine. It refuses to touch an existing directory: an island is
// hand-edited after creation, and regenerating one over itself would
// silently discard those edits.
func New(fsys fs.FS, ref, tmpl string) (string, error) { return NewFor(fsys, ref, tmpl, nil) }

// NewFor is New rendered for target: its user, home, uid and gid, and Dir
// as the island's directory there, with the target stored as target.json.
// The directory itself is still made here, under ref. A nil target is New.
func NewFor(fsys fs.FS, ref, tmpl string, target *Target) (string, error) {
	dir, err := Resolve(ref)
	if err != nil {
		return "", err
	}
	if !validName(filepath.Base(dir)) {
		return "", fmt.Errorf("island directory name %q must be lowercase letters, digits, - and _", filepath.Base(dir))
	}
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("%s already exists", dir)
	}
	src := "templates/" + tmpl
	if _, err := fs.Stat(fsys, src); err != nil {
		names, _ := Templates(fsys)
		return "", fmt.Errorf("no template %q (have: %s)", tmpl, strings.Join(names, ", "))
	}
	var vars TemplateVars
	if target != nil {
		if err := target.Validate(); err != nil {
			return "", err
		}
		vars = TemplateVars{Name: filepath.Base(dir), User: target.User, Home: target.Home,
			UID: strconv.Itoa(target.UID), GID: strconv.Itoa(target.GID), Dir: target.Dir(filepath.Base(dir))}
	} else {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		vars = TemplateVars{Name: filepath.Base(dir), User: u.Username, Home: u.HomeDir, UID: u.Uid, GID: u.Gid, Dir: dir}
	}

	err = fs.WalkDir(fsys, src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, src), "/")
		out := filepath.Join(dir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		t, err := template.New(rel).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("template %s: %w", p, err)
		}
		if strings.HasSuffix(out, SymlinkSuffix) {
			var target strings.Builder
			if err := t.Execute(&target, vars); err != nil {
				return err
			}
			return os.Symlink(strings.TrimSpace(target.String()), strings.TrimSuffix(out, SymlinkSuffix))
		}
		f, err := os.Create(out)
		if err != nil {
			return err
		}
		defer f.Close()
		return t.Execute(f, vars)
	})
	if err == nil && target != nil {
		err = writeTarget(dir, *target)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// UnmountedLinks finds symlinks inside directory mounts, up to two levels
// deep, whose targets fall outside every mount and the working directory.
// Inside the island each of those is a dangling link. Tools tend to report
// that as missing configuration, not as a missing file, so the cause is easy
// to miss.
func UnmountedLinks(mounts []ResolvedMount, cwd string) []string {
	covered := func(p string) bool {
		p = filepath.Clean(p)
		if cwd != "" && within(p, cwd) {
			return true
		}
		for _, m := range mounts {
			if within(p, m.Dst) {
				return true
			}
		}
		return false
	}
	var out []string
	var scan func(src, dst string, depth int)
	scan = func(src, dst string, depth int) {
		entries, err := os.ReadDir(src)
		if err != nil {
			return
		}
		for _, e := range entries {
			hostPath, ctrPath := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
			if e.Type()&fs.ModeSymlink != 0 {
				target, err := os.Readlink(hostPath)
				if err != nil {
					continue
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(ctrPath), target)
				}
				if !covered(target) {
					out = append(out, ctrPath+" -> "+target)
				}
			} else if e.IsDir() && depth > 1 {
				scan(hostPath, ctrPath, depth-1)
			}
		}
	}
	for _, m := range mounts {
		if fi, err := os.Stat(m.Src); err == nil && fi.IsDir() {
			scan(m.Src, m.Dst, 2)
		}
	}
	return out
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
