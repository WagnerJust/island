package island

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// An image is rendered for one machine: the template put that machine's
// user, uid, gid, home and the island's directory there into it, and it was
// built for that machine's architecture. Two islands with one name, for
// two machines, must not share an image name, and an image must say what it
// was built for so a swapped tag is caught (ADR 0011, addendum 2026-11-22).

// ImageIdentity is everything that makes an island's image one machine's.
// Field order is the digest's encoding: change it and every label changes.
type ImageIdentity struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	User string `json:"user"`
	Home string `json:"home"`
	// Dir is the island's directory on that machine.
	Dir string `json:"dir"`
}

// LabelTarget holds ImageIdentity.Digest on every image `island build`
// makes. The readable labels beside it (LabelTarget + ".arch" and so on)
// are there to explain a mismatch, and are never compared.
const LabelTarget = "island.target"

// Identity is what an image of the island named name is, built for t.
func (t Target) Identity(name string) ImageIdentity {
	return ImageIdentity{OS: t.OS, Arch: t.Arch, UID: t.UID, GID: t.GID, User: t.User, Home: t.Home, Dir: t.Dir(name)}
}

// ErrUnknownIdentity is ImageIdentity's answer for an island with no
// Dockerfile whose image no single island here builds: there is nothing to
// compare the image's labels with.
var ErrUnknownIdentity = errors.New("no one island here builds its image")

// ImageIdentity is what the island's image must have been built for: its
// target.json, else this machine with the island's directory where it is.
// The same source as TargetMachine, so for an island that owns its image
// the label and an export's manifest describe one machine.
func (s *Island) ImageIdentity() (ImageIdentity, error) {
	// A borrower runs its owner's image, so the image was built for the
	// owner's identity, the owner's directory included. With no owner here,
	// or several, nothing says what the image was built for.
	if !s.HasDockerfile() {
		owners, err := s.Owners()
		if err != nil {
			return ImageIdentity{}, err
		}
		if len(owners) != 1 {
			return ImageIdentity{}, ErrUnknownIdentity
		}
		o := owners[0]
		if o.Target != nil {
			return o.Target.Identity(o.Name), nil
		}
		here, err := ThisMachine()
		if err != nil {
			return ImageIdentity{}, err
		}
		id := here.Identity(o.Name)
		if id.Dir, err = filepath.Abs(o.Dir); err != nil {
			return ImageIdentity{}, err
		}
		return id, nil
	}
	if s.Target != nil {
		return s.Target.Identity(s.Name), nil
	}
	here, err := ThisMachine()
	if err != nil {
		return ImageIdentity{}, err
	}
	id := here.Identity(s.Name)
	// Absolute, so a relative $ISLAND_HOME labels the same from any
	// working directory.
	if id.Dir, err = filepath.Abs(s.Dir); err != nil {
		return ImageIdentity{}, err
	}
	return id, nil
}

// Digest is the identity as one value: sha256 of its JSON.
func (id ImageIdentity) Digest() string {
	b, _ := json.Marshal(id)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Tag is the identity's short form for an image name: readable where it can
// be, then the digest's first 8 hex digits for the rest (os, user, home,
// directory). Lowercase letters, digits and '-' only.
func (id ImageIdentity) Tag() string {
	return fmt.Sprintf("%s-%d-%d-%s", id.Arch, id.UID, id.GID, strings.TrimPrefix(id.Digest(), "sha256:")[:8])
}

// String is the identity for messages.
func (id ImageIdentity) String() string {
	return fmt.Sprintf("%s/%s, uid %d, gid %d, user %s, home %s, directory %s", id.OS, id.Arch, id.UID, id.GID, id.User, id.Home, id.Dir)
}

// fields are the readable labels, in message order.
func (id ImageIdentity) fields() [][2]string {
	return [][2]string{{"os", id.OS}, {"arch", id.Arch}, {"uid", strconv.Itoa(id.UID)}, {"gid", strconv.Itoa(id.GID)},
		{"user", id.User}, {"home", id.Home}, {"dir", id.Dir}}
}

// Labels are the labels `build` puts on the image: the digest and the
// readable fields.
func (id ImageIdentity) Labels() map[string]string {
	l := map[string]string{LabelTarget: id.Digest()}
	for _, f := range id.fields() {
		l[LabelTarget+"."+f[0]] = f[1]
	}
	return l
}

// LabelArgs are Labels as build arguments, in a fixed order.
func (id ImageIdentity) LabelArgs() []string {
	l := id.Labels()
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		args = append(args, "--label", k+"="+l[k])
	}
	return args
}

// ImageLabelArgs are the --label arguments a build of the island's image
// passes, docker's and Apple container's alike.
func (s *Island) ImageLabelArgs() ([]string, error) {
	id, err := s.ImageIdentity()
	if errors.Is(err, ErrUnknownIdentity) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return id.LabelArgs(), nil
}

// DefaultImage is the image name of an island that names none: island-<name>
// for an island with no target.json, as it always was, and
// island-<name>-<tag> for one rendered for a machine. Both ends derive the
// same name: target.json travels in the island's directory.
func DefaultImage(name string, t *Target) string {
	if t == nil {
		return "island-" + name
	}
	return "island-" + name + "-" + t.Identity(name).Tag()
}

// ImageKey is what names derived from the island (Apple container's
// island-vm/<key>, the export file) are made from: the name, with the
// target's tag when it has a target.json, so two machines' islands of one
// name don't share those either.
func (s *Island) ImageKey() string {
	if s.Target == nil {
		return s.Name
	}
	return s.Name + "-" + s.Target.Identity(s.Name).Tag()
}

// ErrUnlabelled is VerifyImageLabels' error for an image with no
// island.target label: built before images were labelled, or pulled.
var ErrUnlabelled = errors.New("it has no " + LabelTarget + " label (built before island labelled images, or not built by island)")

// VerifyImageLabels says whether an image with labels was built for want:
// nil when its island.target label is want's digest, an error wrapping
// ErrUnlabelled when it has none, and otherwise an error naming what the
// image says it was built for. It reads nothing but its arguments, so it
// serves any island whose expected identity the caller knows.
func VerifyImageLabels(labels map[string]string, want ImageIdentity) error {
	got := labels[LabelTarget]
	if got == "" {
		return ErrUnlabelled
	}
	if got == want.Digest() {
		return nil
	}
	var diff []string
	for _, f := range want.fields() {
		if v, ok := labels[LabelTarget+"."+f[0]]; ok && v != f[1] {
			diff = append(diff, fmt.Sprintf("%s %s (expected %s)", f[0], v, f[1]))
		}
	}
	if len(diff) == 0 {
		return fmt.Errorf("it was built for another machine (its %s label is %s, expected %s)", LabelTarget, got, want.Digest())
	}
	return fmt.Errorf("it was built for another machine: %s", strings.Join(diff, ", "))
}

// ImageLabeler is an ImageMover that can read the labels of the image a
// island's sessions run from, for export to verify.
type ImageLabeler interface {
	ImageLabels(s *Island) (map[string]string, error)
}

// VerifyExport refuses to export an image that wasn't built for what the
// export's manifest will say: a tag another build of the same name moved.
// An unlabelled image is refused for an island with a target.json, which
// can't otherwise be told from its namesake, and allowed for one without.
func (s *Island) VerifyExport(mv ImageMover) error {
	l, ok := mv.(ImageLabeler)
	if !ok {
		return nil
	}
	labels, err := l.ImageLabels(s)
	if err != nil {
		return err
	}
	want, err := s.ImageIdentity()
	if errors.Is(err, ErrUnknownIdentity) {
		return nil
	}
	if err != nil {
		return err
	}
	err = VerifyImageLabels(labels, want)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnlabelled) && s.Target == nil:
		return nil
	case errors.Is(err, ErrUnlabelled):
		return fmt.Errorf("export: not exporting %s's image %s: %v, so nothing shows it was built for %s; rebuild it: island build %s",
			s.Name, s.Image, err, want, s.Name)
	}
	return fmt.Errorf("export: not exporting %s's image %s: %v; the export would describe %s. Rebuild it: island build %s",
		s.Name, s.Image, err, want, s.Name)
}

// PrintImageCheck prints check's line for the image's labels (inspectErr
// when they couldn't be read) and returns 1 when it is a failure. An
// unlabelled image is a warning: nothing shows what it was built for.
func (s *Island) PrintImageCheck(w io.Writer, labels map[string]string, inspectErr error) int {
	const label = "image built for this machine"
	line := func(mark, verb, why string) { fmt.Fprintf(w, "  %s  %-40s %-9s (%s)\n", mark, label, verb, why) }
	if inspectErr != nil {
		line("FAIL", "?", "can't read its labels: "+inspectErr.Error())
		return 1
	}
	want, err := s.ImageIdentity()
	if errors.Is(err, ErrUnknownIdentity) {
		line("warn", "unknown", "can't be verified: "+err.Error())
		return 0
	}
	if err != nil {
		line("FAIL", "?", err.Error())
		return 1
	}
	switch err := VerifyImageLabels(labels, want); {
	case err == nil:
		line("ok  ", "yes", LabelTarget+" matches: "+want.String())
		return 0
	case errors.Is(err, ErrUnlabelled):
		line("warn", "unknown", "can't be verified: "+err.Error()+"; rebuild to label it: island build "+s.Name)
		return 0
	default:
		line("FAIL", "no", s.Image+": "+err.Error()+"; rebuild it: island build "+s.Name)
		return 1
	}
}

// dockerImageLabels reads ref's labels, for its linux/<arch> variant.
func dockerImageLabels(ref, arch string) (map[string]string, error) {
	out, err := dockerPlatform(arch, []string{"image", "inspect"}, "--format", "{{json .Config.Labels}}", ref)
	if err != nil {
		return nil, err
	}
	var l map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &l); err != nil {
		return nil, fmt.Errorf("%s labels: %w", ref, err)
	}
	return l, nil
}

// ImageLabels makes dockerBackend an ImageLabeler.
func (dockerBackend) ImageLabels(s *Island) (map[string]string, error) {
	return dockerImageLabels(s.Image, s.WantArch())
}

// checkImage is docker check's image line: one inspect, of the image the
// sessions run.
func (s *Island) checkImage(w io.Writer) int {
	labels, err := dockerImageLabels(s.Image, s.WantArch())
	return s.PrintImageCheck(w, labels, err)
}
