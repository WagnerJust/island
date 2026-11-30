package island

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// One image, several definitions (ADR 0012). The definition whose
// Dockerfile builds an image is its owner. A definition with no Dockerfile
// whose "image" names it is a borrower: it differs from the owner only in
// what island.json and its own files say (command, env, mounts, routes),
// and runs what the owner built. An image no island here builds has no
// owner; it is used as it is.

// Dockerfile is the file that makes a definition an image's owner.
const Dockerfile = "Dockerfile"

// HasDockerfile reports whether the definition builds an image of its own.
func (s *Island) HasDockerfile() bool {
	_, err := os.Stat(filepath.Join(s.Dir, Dockerfile))
	return err == nil
}

// Owner is an island under Root whose Dockerfile builds an image.
type Owner struct {
	Name, Dir string
	// Target is its target.json, nil for this machine.
	Target *Target
}

// peer is what Owners and Borrowers read of another definition: only what
// they need, leniently, so one broken definition doesn't stop another
// from loading.
type peer struct {
	name, dir, image string
	dockerfile       bool
	seatbeltOnly     bool
}

func readPeers() ([]peer, error) {
	root, err := Root()
	if err != nil {
		return nil, err
	}
	names, err := List()
	if err != nil {
		return nil, err
	}
	var out []peer
	for _, n := range names {
		dir := filepath.Join(root, n)
		b, err := os.ReadFile(filepath.Join(dir, ConfigFile))
		if err != nil {
			continue
		}
		var c struct {
			Image      string   `json:"image"`
			Isolations []string `json:"isolations"`
		}
		if json.Unmarshal(b, &c) != nil {
			continue
		}
		p := peer{name: strings.ToLower(n), dir: dir, image: c.Image,
			seatbeltOnly: len(c.Isolations) > 0 && !contains(c.Isolations, "container") && !contains(c.Isolations, "vm")}
		if p.image == "" {
			// As LoadWith names it: by its target, when it has one.
			t, _ := loadTarget(dir)
			p.image = DefaultImage(p.name, t)
		}
		_, err = os.Stat(filepath.Join(dir, Dockerfile))
		p.dockerfile = err == nil
		out = append(out, p)
	}
	return out, nil
}

// sameImage compares image references as docker resolves a local name:
// no tag is :latest, and Docker Hub's library prefix is the same name.
func sameImage(a, b string) bool { return normalImage(a) == normalImage(b) }

func normalImage(r string) string {
	r = strings.TrimPrefix(strings.TrimPrefix(r, "docker.io/"), "library/")
	if i := strings.LastIndex(r, "/"); !strings.Contains(r[i+1:], ":") && !strings.Contains(r, "@") {
		r += ":latest"
	}
	return r
}

// Owners are the islands under Root, other than s, that build s's image.
// More than one is a mistake: each build replaces the other's image.
func (s *Island) Owners() ([]Owner, error) {
	ps, err := readPeers()
	if err != nil {
		return nil, err
	}
	var out []Owner
	for _, p := range ps {
		if !p.dockerfile || !sameImage(p.image, s.Image) || sameDir(p.dir, s.Dir) {
			continue
		}
		t, _ := loadTarget(p.dir)
		out = append(out, Owner{Name: p.name, Dir: p.dir, Target: t})
	}
	return out, nil
}

// Borrowers are the islands under Root, other than s, with no
// Dockerfile, that run s's image.
func (s *Island) Borrowers() ([]string, error) {
	ps, err := readPeers()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ps {
		if !p.dockerfile && !p.seatbeltOnly && sameImage(p.image, s.Image) && !sameDir(p.dir, s.Dir) {
			out = append(out, p.name)
		}
	}
	return out, nil
}

func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func ownerNames(owners []Owner) []string {
	var out []string
	for _, o := range owners {
		out = append(out, o.Name)
	}
	return out
}

// imageBy says who builds s's image, for check and build: "this island",
// "island X", or that no island here does.
func (s *Island) imageBy(owners []Owner) string {
	var names []string
	if s.HasDockerfile() {
		names = append(names, s.Name)
	}
	names = append(names, ownerNames(owners)...)
	switch {
	case len(names) == 0:
		return "not built by any island here"
	case len(names) == 1 && s.HasDockerfile():
		return "built by this island"
	case len(names) == 1:
		return "built by island " + names[0]
	}
	return "built by islands " + strings.Join(names, " and ") + ", each build replacing the other's: give each its own image"
}

// BuildHint is how to build s's image, for an error that it is missing:
// "island build <owner>" with flag after it, or what to do when no
// island here builds it.
func (s *Island) BuildHint(owners []Owner, flag string) string {
	switch {
	case s.HasDockerfile():
		return "run: island build " + s.Name + flag
	case len(owners) == 1:
		return "run: island build " + owners[0].Name + flag
	case len(owners) > 1:
		return "islands " + strings.Join(ownerNames(owners), " and ") + " both build it: build the one you mean (island build NAME" + flag + ")"
	}
	return "no island here builds it (island " + s.Name + " has no Dockerfile): build or pull it yourself, or name another image"
}

// NotBuilt is the error for s's image missing from an engine's store.
func (s *Island) NotBuilt(image, flag string) error {
	owners, _ := s.Owners()
	return fmt.Errorf("image %s not built (%s)", image, s.BuildHint(owners, flag))
}

// BorrowedBuild is `build` for a definition with no Dockerfile: there is
// nothing to build, so it says what the definition runs and who builds
// it. present is whether the image is in the engine's store, and flag is
// added to the build commands it suggests (" --isolation vm"). A missing
// image is an error naming the owner; a present one is success.
func (s *Island) BorrowedBuild(extra []string, owners []Owner, present bool, flag string) (string, error) {
	if len(extra) > 0 {
		return "", fmt.Errorf("build: island %s has no Dockerfile, so there is nothing to build with %s", s.Name, strings.Join(extra, " "))
	}
	if err := s.noOwnTools(owners); err != nil {
		return "", err
	}
	if !present {
		return "", fmt.Errorf("build: island %s has no Dockerfile: it runs image %s, which isn't built (%s)", s.Name, s.Image, s.BuildHint(owners, flag))
	}
	switch len(owners) {
	case 0:
		return fmt.Sprintf("island %s has no Dockerfile: it runs image %s, which no island here builds; it is used as it is", s.Name, s.Image), nil
	case 1:
		return fmt.Sprintf("island %s has no Dockerfile: it runs image %s, which island %s builds. Nothing to build here; "+
			"to rebuild the image, for every island that runs it: island build %s%s", s.Name, s.Image, owners[0].Name, owners[0].Name, flag), nil
	}
	return fmt.Sprintf("island %s has no Dockerfile: it runs image %s, which is %s", s.Name, s.Image, s.imageBy(owners)), nil
}

// noOwnTools refuses a borrower that has tools.json or skills/: they go
// into an image at build, and a borrower builds none.
func (s *Island) noOwnTools(owners []Owner) error {
	t, err := LoadTools(s.Dir)
	if err != nil {
		return err
	}
	if len(t.Tools) == 0 && len(Skills(s.Dir)) == 0 {
		return nil
	}
	where := "the image's own build"
	if len(owners) == 1 {
		where = "island " + owners[0].Name + " (island add " + owners[0].Name + " SOURCE)"
	}
	return fmt.Errorf("island %s has tools.json or skills/, but no Dockerfile: tools and skills are built into the image, so add them to %s and rebuild that", s.Name, where)
}

// BorrowerRefusal is add's and tools' refusal for a definition with no
// Dockerfile in dir, naming the owner when it has one, or nil when dir has
// a Dockerfile.
func BorrowerRefusal(dir, cmd string) error {
	if _, err := os.Stat(filepath.Join(dir, Dockerfile)); err == nil {
		return nil
	}
	plain := fmt.Errorf("%s has no Dockerfile (make an island with island new %s)", dir, filepath.Base(dir))
	s, err := Load(dir)
	if err != nil {
		return plain
	}
	owners, err := s.Owners()
	if err != nil {
		return plain
	}
	switch len(owners) {
	case 0:
		return fmt.Errorf("%s: island %s has no Dockerfile and runs image %s, which no island here builds: tools are built into an image, so add them where that image is built", cmd, s.Name, s.Image)
	case 1:
		o := owners[0].Name
		if cmd == "tools" {
			return fmt.Errorf("tools: island %s has no Dockerfile: it runs image %s, which island %s builds, with %s's tools (island tools %s)", s.Name, s.Image, o, o, o)
		}
		return fmt.Errorf("add: island %s has no Dockerfile: it runs image %s, which island %s builds, and tools are built into the image. "+
			"Add it there (island add %s SOURCE, then island build %s); every island that runs the image gets it", s.Name, s.Image, o, o, o)
	}
	return fmt.Errorf("%s: island %s has no Dockerfile, and its image %s is %s", cmd, s.Name, s.Image, s.imageBy(owners))
}

// checkOwnerTarget is LoadWith's check that a borrower is rendered for the
// machine its owner's image is (ADR 0011): the user, home, uid, gid and
// architecture baked into the image are the owner's, and the borrower's
// absolute paths must mean the same there.
func (s *Island) checkOwnerTarget() error {
	if s.HasDockerfile() {
		return nil
	}
	owners, err := s.Owners()
	if err != nil || len(owners) == 0 {
		return nil
	}
	here, err := ThisMachine()
	if err != nil {
		return err
	}
	mine := effective(s.Target, here)
	for _, o := range owners {
		if d := imageIdentityDiff(effective(o.Target, here), mine); len(d) > 0 {
			return fmt.Errorf("island %s runs image %s, which island %s builds for another machine than %s is for (%s): "+
				"a borrower must be for its owner's machine, so copy %s's %s into %s, or remove it there",
				s.Name, s.Image, o.Name, s.Name, strings.Join(d, ", "), o.Name, TargetFile, s.Dir)
		}
	}
	return nil
}

func effective(t *Target, here Target) Target {
	if t != nil {
		return *t
	}
	return here
}

// imageIdentityDiff is how two targets differ in what an image bakes in.
// The island root isn't one: it places each definition's own directory.
func imageIdentityDiff(owner, borrower Target) []string {
	var d []string
	add := func(what string, o, b any) {
		if o != b {
			d = append(d, fmt.Sprintf("%s %v, not %v", what, o, b))
		}
	}
	add("os", owner.OS, borrower.OS)
	add("architecture", owner.Arch, borrower.Arch)
	add("uid", owner.UID, borrower.UID)
	add("gid", owner.GID, borrower.GID)
	add("user", owner.User, borrower.User)
	add("home", owner.Home, borrower.Home)
	return d
}

// ImageStore is a backend whose sessions run from an image in its engine's
// store. check names that image and who builds it before any probe.
type ImageStore interface {
	// HasImage reports whether ref is in the engine's store.
	HasImage(ref string) bool
	// SessionImage is the image a session of s runs: s.Image, or one the
	// backend derives from it at build.
	SessionImage(s *Island) string
	// BuildFlag is what `island build` needs to build for this engine,
	// such as " --isolation vm", or "".
	BuildFlag() string
}

// PrintImage writes check's image lines: the definition's image and who
// builds it, and the image sessions run when the backend derives one. A
// missing session image is an error with the command that builds it.
func PrintImage(w io.Writer, s *Island, st ImageStore) error {
	owners, err := s.Owners()
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "  image  %s (%s)\n", s.Image, s.imageBy(owners))
	flag := st.BuildFlag()
	sess := st.SessionImage(s)
	if sess == s.Image {
		if !st.HasImage(s.Image) {
			return fmt.Errorf("image %s not built (%s)", s.Image, s.BuildHint(owners, flag))
		}
		return nil
	}
	fmt.Fprintf(w, "  image  sessions run %s, derived from it by island build %s%s\n", sess, s.Name, flag)
	if st.HasImage(sess) {
		return nil
	}
	if !s.HasDockerfile() && !st.HasImage(s.Image) {
		return fmt.Errorf("image %s not built, nor %s it is derived from (%s, then island build %s%s)",
			sess, s.Image, s.BuildHint(owners, flag), s.Name, flag)
	}
	return fmt.Errorf("image %s not built (run: island build %s%s)", sess, s.Name, flag)
}

// ListNote is what `island list` adds after a name: the image it borrows
// and from whom, or the borrowers of the image it builds, which removing
// that image breaks. "" for an island that shares nothing.
func ListNote(name string) string {
	ps, err := readPeers()
	if err != nil {
		return ""
	}
	var me *peer
	for i := range ps {
		if ps[i].name == name {
			me = &ps[i]
		}
	}
	if me == nil || me.seatbeltOnly {
		return ""
	}
	var owners, borrowers []string
	for _, p := range ps {
		if p.name == me.name || !sameImage(p.image, me.image) {
			continue
		}
		if p.dockerfile {
			owners = append(owners, p.name)
		} else if !p.seatbeltOnly {
			borrowers = append(borrowers, p.name)
		}
	}
	sort.Strings(owners)
	sort.Strings(borrowers)
	switch {
	case !me.dockerfile && len(owners) == 0:
		return "image " + me.image + ", which no island here builds"
	case !me.dockerfile:
		return "image " + me.image + " from " + strings.Join(owners, ", ")
	case len(borrowers) > 0:
		return "image " + me.image + ", also run by " + strings.Join(borrowers, ", ")
	}
	return ""
}
