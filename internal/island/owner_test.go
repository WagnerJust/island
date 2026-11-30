package island

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// shared writes an owner (pi-iot, with a Dockerfile) and a borrower
// (research, without one, naming the owner's image) under a fresh root.
func shared(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	write(t, filepath.Join(root, "pi-iot", ConfigFile), `{"command":["pi"]}`)
	write(t, filepath.Join(root, "pi-iot", Dockerfile), "FROM scratch\n")
	write(t, filepath.Join(root, "research", ConfigFile), `{"image":"island-pi-iot","command":["pi","-p"],"isolation":"container"}`)
	return root
}

func TestLoadBorrower(t *testing.T) {
	shared(t)
	s, err := Load("research")
	if err != nil {
		t.Fatal(err)
	}
	if s.Image != "island-pi-iot" || s.HasDockerfile() {
		t.Errorf("borrower: %+v", s)
	}
	owners, err := s.Owners()
	if err != nil || len(owners) != 1 || owners[0].Name != "pi-iot" {
		t.Errorf("owners: %+v %v", owners, err)
	}
	o, _ := Load("pi-iot")
	if bs, err := o.Borrowers(); err != nil || strings.Join(bs, ",") != "research" {
		t.Errorf("borrowers: %q %v", bs, err)
	}
	if os, _ := o.Owners(); len(os) != 0 {
		t.Errorf("an owner isn't its own other owner: %+v", os)
	}
}

func TestOwnersAbsentAndAmbiguous(t *testing.T) {
	root := shared(t)
	write(t, filepath.Join(root, "own", ConfigFile), `{"image":"someone/else:1","command":["x"]}`)
	s, _ := Load("own")
	if os, err := s.Owners(); err != nil || len(os) != 0 {
		t.Errorf("an image no island builds: %+v %v", os, err)
	}

	// A tag-less name is :latest, and Docker Hub's prefixes name the same image.
	write(t, filepath.Join(root, "latest", ConfigFile), `{"image":"docker.io/library/island-pi-iot:latest","command":["x"]}`)
	if s, err := Load("latest"); err != nil {
		t.Fatal(err)
	} else if os, _ := s.Owners(); len(os) != 1 {
		t.Errorf("normalized name: %+v", os)
	}

	write(t, filepath.Join(root, "twin", ConfigFile), `{"image":"island-pi-iot","command":["pi"]}`)
	write(t, filepath.Join(root, "twin", Dockerfile), "FROM scratch\n")
	r, _ := Load("research")
	owners, _ := r.Owners()
	if len(owners) != 2 {
		t.Fatalf("two candidates: %+v", owners)
	}
	if got := r.imageBy(owners); !strings.Contains(got, "pi-iot and twin") || !strings.Contains(got, "replacing") {
		t.Errorf("ambiguous owner: %s", got)
	}
	if _, err := r.BorrowedBuild(nil, owners, false, ""); err == nil || !strings.Contains(err.Error(), "pi-iot and twin both build it") {
		t.Errorf("build with two owners: %v", err)
	}
}

func TestBorrowedBuild(t *testing.T) {
	shared(t)
	s, _ := Load("research")
	owners, _ := s.Owners()

	msg, err := s.BorrowedBuild(nil, owners, true, "")
	if err != nil || !strings.Contains(msg, "which island pi-iot builds") || !strings.Contains(msg, "island build pi-iot") {
		t.Errorf("present: %q %v", msg, err)
	}
	if _, err := s.BorrowedBuild(nil, owners, false, " --isolation vm"); err == nil || !strings.Contains(err.Error(), "run: island build pi-iot --isolation vm") {
		t.Errorf("missing: %v", err)
	}
	if _, err := s.BorrowedBuild([]string{"--no-cache"}, owners, true, ""); err == nil || !strings.Contains(err.Error(), "nothing to build with --no-cache") {
		t.Errorf("build args on a borrower: %v", err)
	}
	if msg, err := s.BorrowedBuild(nil, nil, true, ""); err != nil || !strings.Contains(msg, "no island here builds") {
		t.Errorf("no owner, present: %q %v", msg, err)
	}
	if _, err := s.BorrowedBuild(nil, nil, false, ""); err == nil || !strings.Contains(err.Error(), "build or pull it yourself") {
		t.Errorf("no owner, missing: %v", err)
	}

	write(t, filepath.Join(s.Dir, "skills", "x", "SKILL.md"), "x")
	if _, err := s.BorrowedBuild(nil, owners, true, ""); err == nil || !strings.Contains(err.Error(), "island add pi-iot SOURCE") {
		t.Errorf("a borrower with skills/: %v", err)
	}
}

type fakeStore struct {
	have    map[string]bool
	derived bool
}

func (f fakeStore) HasImage(ref string) bool { return f.have[ref] }
func (f fakeStore) SessionImage(s *Island) string {
	if f.derived {
		return "island-vm/" + s.Name
	}
	return s.Image
}
func (f fakeStore) BuildFlag() string {
	if f.derived {
		return " --isolation vm"
	}
	return ""
}

func TestPrintImage(t *testing.T) {
	shared(t)
	r, _ := Load("research")
	o, _ := Load("pi-iot")
	var b bytes.Buffer

	if err := PrintImage(&b, r, fakeStore{have: map[string]bool{"island-pi-iot": true}}); err != nil {
		t.Fatal(err)
	}
	if b.String() != "  image  island-pi-iot (built by island pi-iot)\n" {
		t.Errorf("borrower:\n%s", b.String())
	}
	b.Reset()
	PrintImage(&b, o, fakeStore{have: map[string]bool{"island-pi-iot": true}})
	if !strings.Contains(b.String(), "(built by this island)") {
		t.Errorf("owner:\n%s", b.String())
	}

	b.Reset()
	err := PrintImage(&b, r, fakeStore{})
	if err == nil || err.Error() != "image island-pi-iot not built (run: island build pi-iot)" {
		t.Errorf("missing, docker: %v", err)
	}

	// Apple's container: sessions run a derived image the borrower builds.
	b.Reset()
	err = PrintImage(&b, r, fakeStore{derived: true, have: map[string]bool{"island-pi-iot": true}})
	if err == nil || err.Error() != "image island-vm/research not built (run: island build research --isolation vm)" {
		t.Errorf("derived missing: %v", err)
	}
	if !strings.Contains(b.String(), "sessions run island-vm/research, derived from it by island build research --isolation vm") {
		t.Errorf("derived line:\n%s", b.String())
	}
	err = PrintImage(&b, r, fakeStore{derived: true})
	if err == nil || !strings.Contains(err.Error(), "run: island build pi-iot --isolation vm, then island build research --isolation vm") {
		t.Errorf("both missing: %v", err)
	}
	if err := PrintImage(&b, r, fakeStore{derived: true, have: map[string]bool{"island-vm/research": true}}); err != nil {
		t.Errorf("derived present, base gone, still runs: %v", err)
	}

	write(t, filepath.Join(t.TempDir(), "x"), "")
	nb, _ := Load("research")
	nb.Image = "someone/else:1"
	if err := PrintImage(&b, nb, fakeStore{}); err == nil || !strings.Contains(err.Error(), "no island here builds it") {
		t.Errorf("no owner: %v", err)
	}
}

func TestBorrowerRefusal(t *testing.T) {
	root := shared(t)
	if err := BorrowerRefusal(filepath.Join(root, "pi-iot"), "add"); err != nil {
		t.Errorf("an owner takes tools: %v", err)
	}
	err := BorrowerRefusal(filepath.Join(root, "research"), "add")
	if err == nil || !strings.Contains(err.Error(), "island add pi-iot SOURCE, then island build pi-iot") {
		t.Errorf("add on a borrower: %v", err)
	}
	err = BorrowerRefusal(filepath.Join(root, "research"), "tools")
	if err == nil || !strings.Contains(err.Error(), "island tools pi-iot") {
		t.Errorf("tools on a borrower: %v", err)
	}
	if err := BorrowerRefusal(filepath.Join(root, "nothing"), "add"); err == nil || !strings.Contains(err.Error(), "has no Dockerfile") {
		t.Errorf("no island at all: %v", err)
	}
}

func TestBorrowerTargetMustMatchOwner(t *testing.T) {
	root := shared(t)
	here, err := ThisMachine()
	if err != nil {
		t.Fatal(err)
	}
	there := here
	there.UID, there.Home, there.Root = here.UID+1, "/home/you", "/home/you/.config/island"
	if err := writeTarget(filepath.Join(root, "pi-iot"), there); err != nil {
		t.Fatal(err)
	}
	// An owner rendered for another machine names its image for it, so a
	// borrower names that image.
	borrow := func(extra string) {
		write(t, filepath.Join(root, "research", ConfigFile),
			`{"image":"`+DefaultImage("pi-iot", &there)+`","command":["pi","-p"],"isolation":"container"`+extra+`}`)
	}
	borrow("")
	_, err = Load("research")
	if err == nil || !strings.Contains(err.Error(), "copy pi-iot's target.json") || !strings.Contains(err.Error(), "home /home/you") {
		t.Fatalf("borrower for this machine, owner for another: %v", err)
	}
	if err := writeTarget(filepath.Join(root, "research"), there); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("research"); err != nil {
		t.Errorf("same target: %v", err)
	}
	// Only what the image bakes in counts, not where each directory goes.
	there.Root = "/srv/island"
	writeTarget(filepath.Join(root, "research"), there)
	if _, err := Load("research"); err != nil {
		t.Errorf("another root: %v", err)
	}
}

func TestListNote(t *testing.T) {
	root := shared(t)
	write(t, filepath.Join(root, "alone", ConfigFile), `{"command":["x"]}`)
	write(t, filepath.Join(root, "alone", Dockerfile), "FROM scratch\n")
	write(t, filepath.Join(root, "mac", ConfigFile), `{"image":"island-pi-iot","command":["x"],"isolations":["seatbelt"]}`)
	for name, want := range map[string]string{
		"pi-iot":   "image island-pi-iot, also run by research",
		"research": "image island-pi-iot from pi-iot",
		"alone":    "",
		"mac":      "", // seatbelt runs no image
	} {
		if got := ListNote(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
