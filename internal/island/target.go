package island

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// TargetFile records, in an island's directory, the machine `island new
// --for` rendered it for (ADR 0011). An island without one is for the
// machine it is on, as every island was before the file existed.
const TargetFile = "target.json"

// Target is one machine's facts as `island machine` prints them: what a
// template renders into an image, and where the island's directory goes.
// It is read once, at `new`; island never contacts the machine it names.
type Target struct {
	OS   string `json:"os"`   // Go's GOOS: linux or darwin
	Arch string `json:"arch"` // Go's GOARCH: amd64 or arm64
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	User string `json:"user"`
	Home string `json:"home"`
	// Root is that machine's island root (Root() there, $ISLAND_HOME
	// honoured): the island's directory there is Root/<name>.
	Root string `json:"root"`
}

// TargetOSes are the systems a target may name.
var TargetOSes = []string{"darwin", "linux"}

// A user name and the paths are rendered into Dockerfile shell commands, some
// inside double quotes, so they are held to characters that mean nothing to a
// shell or to the Dockerfile parser. A file from another machine must not be
// able to add a build step.
var (
	targetUser = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)
	targetPath = regexp.MustCompile(`^/[A-Za-z0-9_.+@/-]*$`)
)

// ThisMachine is this machine as a Target: the process's uid and gid, $HOME,
// and Root() made absolute. Those are what `import` compares an export with,
// so they are what a target must match.
func ThisMachine() (Target, error) {
	u, err := user.Current()
	if err != nil {
		return Target{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Target{}, err
	}
	root, err := Root()
	if err != nil {
		return Target{}, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return Target{}, err
	}
	return Target{OS: runtime.GOOS, Arch: runtime.GOARCH, UID: os.Getuid(), GID: os.Getgid(),
		User: u.Username, Home: home, Root: root}, nil
}

// ParseTarget decodes and validates a target file. Unknown keys are an
// error, as in island.json.
func ParseTarget(b []byte) (*Target, error) {
	var t Target
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// ReadTarget reads a target file from path.
func ReadTarget(path string) (*Target, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	t, err := ParseTarget(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// Validate says what is wrong with a target, all of it at once.
func (t Target) Validate() error {
	var bad []string
	if !contains(TargetOSes, t.OS) {
		bad = append(bad, fmt.Sprintf("os %q (want %s)", t.OS, strings.Join(TargetOSes, " or ")))
	}
	if !contains(Arches, t.Arch) {
		bad = append(bad, fmt.Sprintf("arch %q (want %s)", t.Arch, strings.Join(Arches, " or ")))
	}
	if t.UID < 0 {
		bad = append(bad, fmt.Sprintf("uid %d", t.UID))
	}
	if t.GID < 0 {
		bad = append(bad, fmt.Sprintf("gid %d", t.GID))
	}
	if !targetUser.MatchString(t.User) {
		bad = append(bad, fmt.Sprintf("user %q (letters, digits, _ . -, starting with a letter or _)", t.User))
	}
	for _, p := range []struct{ name, v string }{{"home", t.Home}, {"root", t.Root}} {
		if !targetPath.MatchString(p.v) || filepath.Clean(p.v) != p.v {
			bad = append(bad, fmt.Sprintf("%s %q (an absolute, clean path of letters, digits and _ . + @ / -)", p.name, p.v))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("not a machine description from `island machine`: bad %s", strings.Join(bad, ", "))
	}
	return nil
}

// Dir is where an island named name lives on the target.
func (t Target) Dir(name string) string { return filepath.Join(t.Root, name) }

// Platform is the image platform for the target: Linux on its architecture,
// which is what every engine's images are, on a Mac too.
func (t Target) Platform() string { return "linux/" + t.Arch }

// String is the short form for messages: linux/amd64, uid 1000, gid 1000,
// home /home/you.
func (t Target) String() string {
	return fmt.Sprintf("%s/%s, uid %d, gid %d, home %s", t.OS, t.Arch, t.UID, t.GID, t.Home)
}

// Differences lists every way the target differs from here for an island
// named name, in the words Manifest.Fits uses; none means it is this machine.
func (t Target) Differences(here Target, name string) []string {
	var diff []string
	add := func(what string, there, here any) {
		if there != here {
			diff = append(diff, fmt.Sprintf("%s %v (here: %v)", what, there, here))
		}
	}
	add("os", t.OS, here.OS)
	add("architecture", t.Arch, here.Arch)
	add("uid", t.UID, here.UID)
	add("gid", t.GID, here.GID)
	add("home", t.Home, here.Home)
	add("island directory", t.Dir(name), here.Dir(name))
	return diff
}

// loadTarget reads the island's target.json, nil when there is none.
func loadTarget(dir string) (*Target, error) {
	p := filepath.Join(dir, TargetFile)
	t, err := ReadTarget(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return t, err
}

// writeTarget stores t as dir's target.json.
func writeTarget(dir string, t Target) error {
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, TargetFile), append(b, '\n'), 0o644)
}

// Foreign reports whether the island was rendered for another machine:
// its images can be built and exported here, never run.
func (s *Island) Foreign() bool { return len(s.foreign) > 0 }

// ForeignError is the refusal for a command that needs the island to run
// here, or nil when it is for this machine.
func (s *Island) ForeignError(cmd string) error {
	if !s.Foreign() {
		return nil
	}
	return fmt.Errorf("%s: island %s is rendered for another machine (%s), so it can only be built and exported here "+
		"(island build %s; island export %s), then imported and run there",
		cmd, s.Name, strings.Join(s.foreign, ", "), s.Name, s.Name)
}

// ForeignDifferences is what makes the island foreign; empty when it isn't.
func (s *Island) ForeignDifferences() []string { return append([]string{}, s.foreign...) }

// WantArch is the architecture the island's images are for: its target's,
// else this machine's.
func (s *Island) WantArch() string {
	if s.Target != nil {
		return s.Target.Arch
	}
	return runtime.GOARCH
}

// BuildArgs is extra for building a foreign island's image: --platform
// linux/<target arch> added unless extra names a platform, which must then
// agree. It also returns the architecture the build is for, which tools
// are staged for. An island for this machine builds as it always did.
func (s *Island) BuildArgs(extra []string) ([]string, string, error) {
	if !s.Foreign() {
		arch, err := BuildArch(extra, runtime.GOARCH)
		return extra, arch, err
	}
	want := s.Target.Arch
	arch, err := BuildArch(extra, "")
	if err != nil {
		return nil, "", err
	}
	switch arch {
	case "":
		return append([]string{"--platform", s.Target.Platform()}, extra...), want, nil
	case want:
		return extra, want, nil
	}
	return nil, "", fmt.Errorf("--platform names %s, but island %s is for %s (target.json): drop the flag, or render it for another machine",
		arch, s.Name, s.Target.Platform())
}

// TargetMachine is what an export of the island fits: its target, else this
// machine, with the island's directory where it is.
func (s *Island) TargetMachine() (Machine, error) {
	if t := s.Target; t != nil {
		return Machine{Arch: t.Arch, UID: t.UID, GID: t.GID, Home: t.Home, Dir: t.Dir(s.Name)}, nil
	}
	here, err := ThisMachine()
	if err != nil {
		return Machine{}, err
	}
	return Machine{Arch: here.Arch, UID: here.UID, GID: here.GID, Home: here.Home, Dir: s.Dir}, nil
}
