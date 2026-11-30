package island

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// notHereArch is an architecture that isn't this machine's.
func notHereArch() string {
	if runtime.GOARCH == "amd64" {
		return "arm64"
	}
	return "amd64"
}

// bench is a target unlike any machine the tests run on: another
// architecture, user and home.
func bench() Target {
	return Target{OS: "linux", Arch: notHereArch(), UID: 1000, GID: 1000, User: "you", Home: "/home/you", Root: "/home/you/.config/island"}
}

func targetJSON(t *testing.T, tg Target) []byte {
	t.Helper()
	b, err := json.Marshal(tg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseTarget(t *testing.T) {
	good := bench()
	got, err := ParseTarget(targetJSON(t, good))
	if err != nil || *got != good {
		t.Fatalf("good target: %+v %v", got, err)
	}
	for name, body := range map[string]string{
		"unknown os":       `{"os":"windows","arch":"amd64","uid":1,"gid":1,"user":"u","home":"/h","root":"/r"}`,
		"unknown arch":     `{"os":"linux","arch":"386","uid":1,"gid":1,"user":"u","home":"/h","root":"/r"}`,
		"relative home":    `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u","home":"h","root":"/r"}`,
		"unclean root":     `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u","home":"/h","root":"/r/../x"}`,
		"empty user":       `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"","home":"/h","root":"/r"}`,
		"shell in user":    `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u;rm","home":"/h","root":"/r"}`,
		"quote in home":    `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u","home":"/h\"x","root":"/r"}`,
		"newline in root":  `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u","home":"/h","root":"/r\nRUN x"}`,
		"negative uid":     `{"os":"linux","arch":"amd64","uid":-1,"gid":1,"user":"u","home":"/h","root":"/r"}`,
		"uid as a string":  `{"os":"linux","arch":"amd64","uid":"1000","gid":1,"user":"u","home":"/h","root":"/r"}`,
		"fractional gid":   `{"os":"linux","arch":"amd64","uid":1,"gid":1.5,"user":"u","home":"/h","root":"/r"}`,
		"unknown key":      `{"os":"linux","arch":"amd64","uid":1,"gid":1,"user":"u","home":"/h","root":"/r","shell":"/bin/sh"}`,
		"missing everyone": `{}`,
	} {
		if _, err := ParseTarget([]byte(body)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// Every problem at once, so one round trip fixes the file.
	_, err = ParseTarget([]byte(`{"os":"bsd","arch":"mips","uid":0,"gid":0,"user":"u","home":"/h","root":"/r"}`))
	if err == nil || !strings.Contains(err.Error(), "os") || !strings.Contains(err.Error(), "arch") {
		t.Errorf("both os and arch named: %v", err)
	}
}

func TestThisMachineIsValidAndItself(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	here, err := ThisMachine()
	if err != nil {
		t.Fatal(err)
	}
	if err := here.Validate(); err != nil {
		// A home outside the safe character set can't be a target; that
		// is the test machine's problem, not a failure here.
		t.Skipf("this machine can't be described as a target: %v", err)
	}
	if d := here.Differences(here, "box"); len(d) != 0 {
		t.Errorf("this machine differs from itself: %v", d)
	}
	if here.OS != runtime.GOOS || here.Arch != runtime.GOARCH || here.UID != os.Getuid() || here.GID != os.Getgid() {
		t.Errorf("ThisMachine: %+v", here)
	}
}

func TestNewForRendersTheTarget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	tg := bench()
	dir, err := NewFor(rootTemplates(t), "pi-t", "pi", &tg)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(home, "pi-t") {
		t.Errorf("the directory is still made here: %s", dir)
	}
	df, _ := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	for _, want := range []string{
		`useradd -u 1000 -g 1000 -d "/home/you" -m -s /bin/bash you`,
		"USER 1000:1000", "ENV HOME=/home/you",
		`d="/home/you/.config/island/pi-t/agent"`,
	} {
		if !strings.Contains(string(df), want) {
			t.Errorf("Dockerfile lacks %q", want)
		}
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, ConfigFile))
	if !strings.Contains(string(cfg), `"/home/you/.config/island/pi-t/agent"`) || strings.Contains(string(cfg), home) {
		t.Errorf("island.json should name the directory there, not here:\n%s", cfg)
	}
	got, err := ReadTarget(filepath.Join(dir, TargetFile))
	if err != nil || *got != tg {
		t.Errorf("target.json: %+v %v", got, err)
	}

	// Without a target nothing changes: no target.json.
	plain, err := New(rootTemplates(t), "plain", "pi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plain, TargetFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("New without a target wrote %s: %v", TargetFile, err)
	}
	if s, err := Load(plain); err != nil || s.Target != nil || s.Foreign() {
		t.Errorf("plain island: %+v %v", s, err)
	}

	// An invalid target renders nothing.
	bad := tg
	bad.User = "you; rm -rf /"
	if _, err := NewFor(rootTemplates(t), "bad", "pi", &bad); err == nil {
		t.Error("invalid target: want an error")
	}
	if _, err := os.Stat(filepath.Join(home, "bad")); !errors.Is(err, os.ErrNotExist) {
		t.Error("invalid target left a directory")
	}
}

// writeTargetBox writes a minimal island named box with target tg.
func writeTargetBox(t *testing.T, tg Target, body string) {
	t.Helper()
	root := os.Getenv("ISLAND_HOME")
	write(t, filepath.Join(root, "box", ConfigFile), body)
	if err := writeTarget(filepath.Join(root, "box"), tg); err != nil {
		t.Fatal(err)
	}
}

func TestForeign(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_ISOLATION", "")
	here, err := ThisMachine()
	if err != nil {
		t.Fatal(err)
	}
	if here.Validate() != nil {
		t.Skip("this machine can't be described as a target")
	}
	body := `{"command":["x"]}`

	writeTargetBox(t, here, body)
	s, err := Load("box")
	if err != nil {
		t.Fatal(err)
	}
	if s.Target == nil || s.Foreign() || s.ForeignError("run") != nil {
		t.Errorf("a target that is this machine isn't foreign: %v", s.ForeignDifferences())
	}

	for what, change := range map[string]func(*Target){
		"gid":              func(tg *Target) { tg.GID++ },
		"uid":              func(tg *Target) { tg.UID++ },
		"home":             func(tg *Target) { tg.Home = "/home/elsewhere" },
		"architecture":     func(tg *Target) { tg.Arch = notHereArch() },
		"island directory": func(tg *Target) { tg.Root = "/srv/island" },
	} {
		tg := here
		change(&tg)
		writeTargetBox(t, tg, body)
		s, err := Load("box")
		if err != nil {
			t.Fatal(err)
		}
		err = s.ForeignError("check")
		if !s.Foreign() || err == nil || !strings.Contains(err.Error(), what) || !strings.Contains(err.Error(), "another machine") {
			t.Errorf("%s differs: %v", what, err)
		}
	}
}

func TestForeignEngineIsTheTargets(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_ISOLATION", "")
	writeTargetBox(t, bench(), `{"command":["x"]}`)
	s, err := Load("box")
	if err != nil {
		t.Fatal(err)
	}
	// A Linux target's vm runs from a docker image, on a Mac too.
	if s.Isolation != "vm" || s.Engine != "docker" {
		t.Errorf("linux target: isolation %s engine %s", s.Isolation, s.Engine)
	}
	mac := bench()
	mac.OS, mac.Home, mac.Root = "darwin", "/Users/you", "/Users/you/.config/island"
	writeTargetBox(t, mac, `{"command":["x"]}`)
	if s, err := Load("box"); err != nil || s.Engine != "apple-container" {
		t.Errorf("darwin target: %v %v", s, err)
	}
	if EngineFor("linux", "vm") != "docker" || EngineFor("darwin", "vm") != "apple-container" || EngineFor("linux", "container") != "docker" {
		t.Error("EngineFor")
	}
}

func TestBuildArgs(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_ISOLATION", "")
	tg := bench()
	writeTargetBox(t, tg, `{"command":["x"]}`)
	s, err := Load("box")
	if err != nil {
		t.Fatal(err)
	}
	want := "linux/" + tg.Arch
	extra, arch, err := s.BuildArgs([]string{"--no-cache"})
	if err != nil || arch != tg.Arch || !reflect.DeepEqual(extra, []string{"--platform", want, "--no-cache"}) {
		t.Errorf("foreign: %q %s %v", extra, arch, err)
	}
	if extra, arch, err := s.BuildArgs([]string{"--platform=" + want}); err != nil || arch != tg.Arch || len(extra) != 1 {
		t.Errorf("agreeing --platform: %q %s %v", extra, arch, err)
	}
	if _, _, err := s.BuildArgs([]string{"--platform", "linux/" + runtime.GOARCH}); err == nil || !strings.Contains(err.Error(), "target.json") {
		t.Errorf("conflicting --platform: %v", err)
	}

	// For this machine, exactly as before.
	plain := &Island{Name: "p"}
	if extra, arch, err := plain.BuildArgs([]string{"--no-cache"}); err != nil || arch != runtime.GOARCH || !reflect.DeepEqual(extra, []string{"--no-cache"}) {
		t.Errorf("not foreign: %q %s %v", extra, arch, err)
	}
}

func TestTargetMachine(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_ISOLATION", "")
	tg := bench()
	writeTargetBox(t, tg, `{"command":["x"]}`)
	s, err := Load("box")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.TargetMachine()
	want := Machine{Arch: tg.Arch, UID: 1000, GID: 1000, Home: "/home/you", Dir: "/home/you/.config/island/box"}
	if err != nil || m != want {
		t.Errorf("from target.json: %+v %v", m, err)
	}
	// An export of it fits the target and nothing else.
	man := Manifest{Format: ExportFormat, Arch: m.Arch, UID: m.UID, GID: m.GID, Home: m.Home, Dir: m.Dir}
	if err := man.Fits(want); err != nil {
		t.Errorf("fits its target: %v", err)
	}
	here, _ := ThisMachine()
	if err := man.Fits(Machine{Arch: here.Arch, UID: here.UID, GID: here.GID, Home: here.Home, Dir: here.Dir("box")}); err == nil {
		t.Error("an export for the target fits the builder")
	}

	plain := &Island{Name: "p", Dir: "/somewhere/p"}
	if m, err := plain.TargetMachine(); err != nil || m.Arch != runtime.GOARCH || m.UID != os.Getuid() || m.Dir != "/somewhere/p" {
		t.Errorf("no target: %+v %v", m, err)
	}
}

// fakeMover records Tag calls.
type fakeMover struct{ tags [][2]string }

func (f *fakeMover) Images(*Island) ([]string, map[string]string, error) { return nil, nil, nil }
func (f *fakeMover) SaveImages([]string, string, string) error           { return nil }
func (f *fakeMover) LoadImages(string, string) error                     { return nil }
func (f *fakeMover) Tag(src, dst string) error {
	f.tags = append(f.tags, [2]string{src, dst})
	return nil
}

func TestRetagRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, ConfigFile), `{"command":["x"]}`)
	images := filepath.Join(t.TempDir(), "images.tar")
	write(t, images, "image bytes")
	fwd, side := HelperName(ForwarderTag, "amd64"), HelperName(SidecarImage, "amd64")
	m := Manifest{Name: "box", Isolation: "vm", Engine: "docker", Arch: "amd64", UID: 1000, GID: 1000,
		Home: "/home/you", Dir: "/home/you/.config/island/box", Images: []string{"island-box", fwd, side},
		Retag: map[string]string{fwd: ForwarderTag, side: SidecarImage}}
	var b bytes.Buffer
	if err := WriteExport(&b, m, src, images); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	got, err := ReadExport(bytes.NewReader(b.Bytes()), func(Manifest) (string, string, error) {
		return filepath.Join(out, "box"), filepath.Join(out, "images.tar"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Format != 2 || !reflect.DeepEqual(got.Retag, m.Retag) {
		t.Errorf("format %d, retag %v", got.Format, got.Retag)
	}
	mv := &fakeMover{}
	if err := ApplyRetag(mv, got); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{side, SidecarImage}, {fwd, ForwarderTag}}
	if fwd < side {
		want = [][2]string{{fwd, ForwarderTag}, {side, SidecarImage}}
	}
	if !reflect.DeepEqual(mv.tags, want) {
		t.Errorf("tags: %v", mv.tags)
	}

	// Without a retag the export stays format 1, which older builds read.
	m.Retag, m.Images = nil, []string{"island-box", ForwarderTag, SidecarImage}
	b.Reset()
	if err := WriteExport(&b, m, src, images); err != nil {
		t.Fatal(err)
	}
	out2 := t.TempDir()
	got, err = ReadExport(bytes.NewReader(b.Bytes()), func(Manifest) (string, string, error) {
		return filepath.Join(out2, "box"), filepath.Join(out2, "images.tar"), nil
	})
	if err != nil || got.Format != 1 {
		t.Errorf("no retag: format %d %v", got.Format, err)
	}
}

func TestRetagRefusals(t *testing.T) {
	base := Manifest{Format: 2, Arch: "amd64", UID: 1, GID: 1, Home: "/h", Dir: "/h/box", Images: []string{"island-box", "x-amd64"}}
	here := Machine{Arch: "amd64", UID: 1, GID: 1, Home: "/h", Dir: "/h/box"}
	for name, retag := range map[string]map[string]string{
		"not carried":     {"missing": ForwarderTag},
		"renames other":   {"x-amd64": "alpine:latest"},
		"renames the box": {"x-amd64": "island-box"},
		"names itself":    {"island-box": "island-box"},
	} {
		m := base
		m.Retag = retag
		if err := m.Fits(here); err == nil {
			t.Errorf("%s: Fits accepted it", name)
		}
		if err := ApplyRetag(&fakeMover{}, m); err == nil {
			t.Errorf("%s: ApplyRetag accepted it", name)
		}
	}
	m := base
	m.Format, m.Retag = 1, map[string]string{"x-amd64": ForwarderTag}
	if err := m.Fits(here); err == nil {
		t.Error("format 1 with a retag: want refusal")
	}
}

// fakeOps records the order of engine operations.
type fakeOps struct {
	have  map[string]bool
	arch  map[string]string
	calls []string
}

func (f *fakeOps) ops() helperOps {
	return helperOps{
		forwarderRef: func() string {
			f.calls = append(f.calls, "own-forwarder")
			f.have[ForwarderTag] = true
			return ForwarderTag
		},
		have: func(ref string) bool { return f.have[ref] },
		pull: func(ref, platform string) error {
			f.calls = append(f.calls, "pull "+ref+" "+platform)
			f.have[ref] = true
			f.arch[ref] = strings.TrimPrefix(platform, "linux/")
			return nil
		},
		build: func(tag, platform, df string) error {
			f.calls = append(f.calls, "build "+tag+" "+platform)
			f.have[tag], f.arch[tag] = true, strings.TrimPrefix(platform, "linux/")
			return nil
		},
		tag: func(src, dst string) error {
			f.calls = append(f.calls, "tag "+src+" "+dst)
			f.have[dst], f.arch[dst] = true, f.arch[src]
			return nil
		},
		arch: func(ref, want string) (string, error) { return f.arch[ref], nil },
	}
}

func TestHelperImages(t *testing.T) {
	f := &fakeOps{have: map[string]bool{}, arch: map[string]string{}}
	refs, retag, err := helperImages(f.ops(), "amd64", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if r == ForwarderTag || r == SidecarImage {
			t.Errorf("a foreign-arch helper took the canonical name %s", r)
		}
	}
	if len(retag) != 2 || retag[refs[0]] != ForwarderTag || retag[refs[1]] != SidecarImage {
		t.Errorf("retag: %v (refs %v)", retag, refs)
	}
	if f.calls[0] != "own-forwarder" {
		t.Errorf("this machine's forwarder tag must exist before any pull: %v", f.calls)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "pull "+ForwarderImage+" linux/amd64") {
		t.Errorf("calls: %v", f.calls)
	}

	// The pinned reference has no variant for that platform: refuse.
	f = &fakeOps{have: map[string]bool{}, arch: map[string]string{}}
	o := f.ops()
	o.pull = func(ref, platform string) error { f.have[ref], f.arch[ref] = true, "arm64"; return nil }
	if _, _, err := helperImages(o, "amd64", "arm64"); err == nil || !strings.Contains(err.Error(), "no linux/amd64 variant") {
		t.Errorf("single-arch reference: %v", err)
	}

	// This machine's architecture: the canonical names, and no retag.
	f = &fakeOps{have: map[string]bool{}, arch: map[string]string{}}
	refs, retag, err = helperImages(f.ops(), "arm64", "arm64")
	if err != nil || !reflect.DeepEqual(refs, []string{ForwarderTag, SidecarImage}) || retag != nil {
		t.Errorf("same arch: %v %v %v", refs, retag, err)
	}
	if HelperName(ForwarderTag, "amd64") == ForwarderTag || HelperName(SidecarImage, "arm64") == SidecarImage {
		t.Error("HelperName returned the canonical name")
	}
}

// rootTemplates is the repository's templates/ as New reads them.
func rootTemplates(t *testing.T) fs.FS {
	t.Helper()
	return os.DirFS(filepath.Join("..", ".."))
}
