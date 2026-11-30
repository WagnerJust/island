package island

import (
	"bytes"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// imageRef is docker's grammar for a repository path (lowercase components
// joined by '/', each of [a-z0-9] runs separated by '.', '_', '__' or '-'s).
var imageRef = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)

func TestDefaultImage(t *testing.T) {
	a := bench()
	b := bench()
	b.GID = 100
	na, nb := DefaultImage("box", &a), DefaultImage("box", &b)
	if na == nb {
		t.Errorf("two targets differing in gid share %s", na)
	}
	if !strings.HasPrefix(na, "island-box-"+a.Arch+"-1000-1000-") || !strings.HasPrefix(nb, "island-box-"+a.Arch+"-1000-100-") {
		t.Errorf("names: %s %s", na, nb)
	}
	// Derived from target.json alone: the same on the builder and on the
	// target, where Root is the target's own.
	again := bench()
	if DefaultImage("box", &again) != na {
		t.Error("the same target should give the same name")
	}
	if got := DefaultImage("box", nil); got != "island-box" {
		t.Errorf("no target: %s", got)
	}
	for _, n := range []string{na, nb, DefaultImage("pi-iot_2", &a)} {
		if !imageRef.MatchString(n) || len(n) > 128 {
			t.Errorf("%q isn't a valid image reference", n)
		}
	}
}

func TestDefaultImageWhenLoaded(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_ISOLATION", "")
	tg := bench()
	writeTargetBox(t, tg, `{"command":["x"]}`)
	s, err := Load("box")
	if err != nil {
		t.Fatal(err)
	}
	if s.Image != DefaultImage("box", &tg) || s.ImageKey() != strings.TrimPrefix(s.Image, "island-") {
		t.Errorf("with a target: image %s, key %s", s.Image, s.ImageKey())
	}
	// An explicit image is used as written, target or not.
	writeTargetBox(t, tg, `{"command":["x"],"image":"example/mine:1"}`)
	if s, err = Load("box"); err != nil || s.Image != "example/mine:1" {
		t.Errorf("explicit image: %v %v", s, err)
	}
	plain := &Island{Name: "p"}
	if plain.ImageKey() != "p" {
		t.Errorf("no target: key %s", plain.ImageKey())
	}
}

func TestIdentityDigest(t *testing.T) {
	base := bench().Identity("box")
	for what, change := range map[string]func(*ImageIdentity){
		"os":   func(id *ImageIdentity) { id.OS = "darwin" },
		"arch": func(id *ImageIdentity) { id.Arch = "riscv64" },
		"uid":  func(id *ImageIdentity) { id.UID++ },
		"gid":  func(id *ImageIdentity) { id.GID++ },
		"user": func(id *ImageIdentity) { id.User = "other" },
		"home": func(id *ImageIdentity) { id.Home = "/home/other" },
		"dir":  func(id *ImageIdentity) { id.Dir = "/srv/island/box" },
	} {
		id := base
		change(&id)
		if id.Digest() == base.Digest() || id.Tag() == base.Tag() {
			t.Errorf("%s doesn't change the digest or the tag", what)
		}
	}
	if base.Digest() != bench().Identity("box").Digest() {
		t.Error("the digest isn't deterministic")
	}
	if base.Dir != "/home/you/.config/island/box" {
		t.Errorf("dir: %s", base.Dir)
	}
}

// ownDir is an island directory with a Dockerfile: an island there owns its
// image, so its identity is its own.
func ownDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	write(t, filepath.Join(dir, Dockerfile), "FROM scratch\n")
	return dir
}

func TestImageLabelArgs(t *testing.T) {
	tg := bench()
	s := &Island{Name: "box", Dir: ownDir(t, "box"), Target: &tg}
	args, err := s.ImageLabelArgs()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	id := tg.Identity("box")
	for _, want := range []string{
		"--label island.target=" + id.Digest(),
		"--label island.target.arch=" + tg.Arch,
		"--label island.target.uid=1000",
		"--label island.target.gid=1000",
		"--label island.target.home=/home/you",
		"--label island.target.dir=/home/you/.config/island/box",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	// No target: this machine, with the island's directory where it is.
	plain := &Island{Name: "p", Dir: ownDir(t, "p")}
	if args, err := plain.ImageLabelArgs(); err != nil || !strings.Contains(strings.Join(args, " "), "island.target.dir="+plain.Dir) {
		t.Errorf("no target: %v %v", args, err)
	}
}

func TestVerifyImageLabels(t *testing.T) {
	want := bench().Identity("box")
	if err := VerifyImageLabels(want.Labels(), want); err != nil {
		t.Errorf("its own labels: %v", err)
	}
	if err := VerifyImageLabels(nil, want); !errors.Is(err, ErrUnlabelled) {
		t.Errorf("no labels: %v", err)
	}
	other := want
	other.GID = 100
	err := VerifyImageLabels(other.Labels(), want)
	if err == nil || errors.Is(err, ErrUnlabelled) || !strings.Contains(err.Error(), "gid 100 (expected 1000)") {
		t.Errorf("another gid: %v", err)
	}
	// Only the digest decides: readable labels that agree don't make up for it.
	forged := want.Labels()
	forged[LabelTarget] = other.Digest()
	if err := VerifyImageLabels(forged, want); err == nil || !strings.Contains(err.Error(), LabelTarget+" label is") {
		t.Errorf("digest differs, fields agree: %v", err)
	}
}

// labelMover is a fakeMover whose image has labels.
type labelMover struct {
	fakeMover
	labels map[string]string
}

func (m *labelMover) ImageLabels(*Island) (map[string]string, error) { return m.labels, nil }

func TestVerifyExport(t *testing.T) {
	tg := bench()
	foreign := &Island{Name: "box", Dir: ownDir(t, "box"), Target: &tg, Config: Config{Image: DefaultImage("box", &tg)}}
	if err := foreign.VerifyExport(&labelMover{labels: tg.Identity("box").Labels()}); err != nil {
		t.Errorf("built for its target: %v", err)
	}
	// The predicted bug: the tag was built for another gid.
	other := tg
	other.GID = 100
	err := foreign.VerifyExport(&labelMover{labels: other.Identity("box").Labels()})
	if err == nil || !strings.Contains(err.Error(), "gid 100 (expected 1000)") || !strings.Contains(err.Error(), "island build box") {
		t.Errorf("another machine's image: %v", err)
	}
	err = foreign.VerifyExport(&labelMover{})
	if err == nil || !strings.Contains(err.Error(), "no island.target label") || !strings.Contains(err.Error(), "island build box") {
		t.Errorf("unlabelled, with a target.json: %v", err)
	}
	// Without a target.json an unlabelled image is allowed, a mislabelled
	// one still isn't.
	plain := &Island{Name: "p", Dir: ownDir(t, "p"), Config: Config{Image: "island-p"}}
	if err := plain.VerifyExport(&labelMover{}); err != nil {
		t.Errorf("unlabelled, no target.json: %v", err)
	}
	if err := plain.VerifyExport(&labelMover{labels: other.Identity("p").Labels()}); err == nil {
		t.Error("no target.json, image labelled for another machine: want a refusal")
	}
	// A mover that can't read labels (none so far) isn't refused.
	if err := foreign.VerifyExport(&fakeMover{}); err != nil {
		t.Errorf("no labeler: %v", err)
	}
}

func TestPrintImageCheck(t *testing.T) {
	tg := bench()
	s := &Island{Name: "box", Dir: ownDir(t, "box"), Target: &tg, Config: Config{Image: DefaultImage("box", &tg)}}
	for _, c := range []struct {
		labels map[string]string
		err    error
		bad    int
		want   string
	}{
		{tg.Identity("box").Labels(), nil, 0, "ok    image built for this machine"},
		{nil, nil, 0, "unknown   (can't be verified"},
		{map[string]string{LabelTarget: "sha256:00"}, nil, 1, "no        (island-box-"},
		{nil, errors.New("no such image"), 1, "FAIL"},
	} {
		var b bytes.Buffer
		if bad := s.PrintImageCheck(&b, c.labels, c.err); bad != c.bad || !strings.Contains(b.String(), c.want) {
			t.Errorf("labels %v, err %v: %d %q", c.labels, c.err, bad, b.String())
		}
	}
}

// A borrower's image was built for its owner: the owner's directory, and
// the owner's target. With no single owner there is nothing to verify.
func TestBorrowerImageIdentity(t *testing.T) {
	root := shared(t)
	b, err := Load("research")
	if err != nil {
		t.Fatal(err)
	}
	o, err := Load("pi-iot")
	if err != nil {
		t.Fatal(err)
	}
	want, err := o.ImageIdentity()
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.ImageIdentity()
	if err != nil || got != want || got.Dir != filepath.Join(root, "pi-iot") {
		t.Fatalf("borrower identity %+v %v, want the owner's %+v", got, err, want)
	}
	if err := b.VerifyExport(&labelMover{labels: want.Labels()}); err != nil {
		t.Errorf("a borrower's export of its owner's image: %v", err)
	}
	var out bytes.Buffer
	if bad := b.PrintImageCheck(&out, want.Labels(), nil); bad != 0 || !strings.Contains(out.String(), "ok ") {
		t.Errorf("check: %d %s", bad, out.String())
	}

	// No owner here: allowed, and said to be unverifiable.
	write(t, filepath.Join(root, "lone", ConfigFile), `{"image":"somebody/else:1","command":["x"],"isolation":"container"}`)
	l, err := Load("lone")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ImageIdentity(); !errors.Is(err, ErrUnknownIdentity) {
		t.Errorf("no owner: %v", err)
	}
	if err := l.VerifyExport(&labelMover{labels: want.Labels()}); err != nil {
		t.Errorf("no owner, export: %v", err)
	}
	out.Reset()
	if bad := l.PrintImageCheck(&out, nil, nil); bad != 0 || !strings.Contains(out.String(), "can't be verified") {
		t.Errorf("no owner, check: %d %s", bad, out.String())
	}
	if args, err := l.ImageLabelArgs(); err != nil || len(args) != 0 {
		t.Errorf("no owner, labels: %v %v", args, err)
	}
}
