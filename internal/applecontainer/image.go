package applecontainer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// Image is the image a session runs: the definition's image with nftables,
// setpriv and islandInit added. The base image is built as s.Image, as on
// docker; the derived one lives under its own repository so it can't collide
// with another island's default image name. It is named for the island's
// ImageKey, so an island rendered for another Mac has its own.
func Image(s *island.Island) string { return "island-vm/" + s.ImageKey() }

const (
	labelBase = "island.vm.base"
	labelInit = "island.vm.init"
	initPath  = "/usr/local/sbin/island-init"
)

// build builds the definition's image into container's image store, then
// the derived session image FROM it.
//
// The derived build names its base by a local tag, not a digest: container's
// builder resolves a digest reference against the registry, never the local
// store. A tag that somehow resolved remotely instead would bring other
// layers, so the derived image must start with exactly the base's layers.
func build(s *island.Island, extra []string) error {
	// Apple's `container` builds here for this Mac's architecture only: the
	// derived image's seccomp filter and init are this machine's (ADR 0011).
	if s.Foreign() && s.Target.Arch != runtime.GOARCH {
		return fmt.Errorf("island %s is for %s/%s, and Apple's container builds vm images for this Mac's architecture (%s) only: build it on a Mac of that architecture",
			s.Name, s.Target.OS, s.Target.Arch, runtime.GOARCH)
	}
	arch, err := island.BuildArch(extra, runtime.GOARCH)
	if err != nil {
		return err
	}
	if s.Target != nil && arch != s.Target.Arch {
		return fmt.Errorf("--platform names %s, but island %s is for %s/%s (target.json)", arch, s.Name, s.Target.OS, s.Target.Arch)
	}
	labels, err := s.ImageLabelArgs()
	if err != nil {
		return err
	}
	if s.HasDockerfile() {
		addDF, cleanup, err := island.PrepareBuild(s.Dir, arch)
		if err != nil {
			return err
		}
		defer cleanup()
		if err := cliStream(baseBuildArgs(s, addDF, append(append([]string{}, labels...), extra...))...); err != nil {
			return err
		}
	} else if err := borrowBase(s, extra, func(ref string) bool { _, err := inspectImage(ref); return err == nil }); err != nil {
		return err
	}
	base, err := inspectImage(s.Image)
	if err != nil {
		return err
	}
	cfg, baseLayers, err := base.variant()
	if err != nil {
		return err
	}
	ref := baseTag(s, base.Configuration.Descriptor.Digest)
	if _, err := cli("image", "tag", s.Image, ref); err != nil {
		return err
	}
	df, err := derivedDockerfile(ref, cfg)
	if err != nil {
		return fmt.Errorf("%s: %w", s.Image, err)
	}
	ctx, err := os.MkdirTemp("", "island-vm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ctx)
	if err := os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ctx, "island-init"), []byte(islandInit), 0o755); err != nil {
		return err
	}
	filter, err := SessionFilter(runtime.GOARCH)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ctx, "session.bpf"), filter, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "island: deriving %s from %s (%s): firewall and privilege drop\n", Image(s), s.Image, ref)
	// The derived image states the base's labels again rather than trust
	// container's builder to inherit them.
	if err := cliStream(append(append([]string{"build", "-t", Image(s)}, labels...), ctx)...); err != nil {
		return err
	}
	derived, err := inspectImage(Image(s))
	if err != nil {
		return err
	}
	dcfg, layers, err := derived.variant()
	if err != nil {
		return err
	}
	if !hasPrefix(layers, baseLayers) {
		cli("image", "rm", Image(s))
		return fmt.Errorf("%s isn't built on the %s just built (its layers differ); removed it", Image(s), s.Image)
	}
	pruneBases(s, ref, dcfg.Labels[labelBase])
	return nil
}

// baseBuildArgs is the `container build` of a definition's own image, with
// the Dockerfile that adds its tools (addDF, "" for none).
func baseBuildArgs(s *island.Island, addDF string, extra []string) []string {
	args := []string{"build", "-t", s.Image}
	if addDF != "" {
		args = append(args, "-f", addDF)
	}
	return append(append(args, extra...), s.Dir)
}

// borrowBase is build's first step for a definition with no Dockerfile,
// in place of building the base: the image its owner built must already
// be in container's store, and the derive then starts from it. The
// borrower's base tag and prune are its own (baseTag, pruneBases), so
// neither touches the owner's, nor the owner's the borrower's.
func borrowBase(s *island.Island, extra []string, have func(ref string) bool) error {
	owners, err := s.Owners()
	if err != nil {
		return err
	}
	msg, err := s.BorrowedBuild(extra, owners, have(s.Image), buildFlag)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "island: "+msg)
	return nil
}

// buildFlag is what `island build` needs to build into container's store
// rather than docker's.
const buildFlag = " --isolation vm"

// baseTag is a local tag for the base image, unique to its digest.
func baseTag(s *island.Island, digest string) string {
	d := strings.TrimPrefix(digest, "sha256:")
	if len(d) > 16 {
		d = d[:16]
	}
	return "island-vm-base/" + s.ImageKey() + ":" + d
}

func hasPrefix(layers, base []string) bool {
	if len(base) == 0 || len(layers) < len(base) {
		return false
	}
	for i := range base {
		if layers[i] != base[i] {
			return false
		}
	}
	return true
}

// derivedDockerfile adds the session's firewall, privilege drop and seccomp
// filter to base. It needs apt (nftables isn't in a Debian base image, and
// setpriv comes from util-linux, which must be 2.40 or later for its
// --seccomp-filter) and a non-root USER to drop to. The base entrypoint still
// runs, after islandInit, so the image behaves as it does under docker.
func derivedDockerfile(base string, cfg imageConfig) (string, error) {
	user := cfg.User
	if u := strings.SplitN(user, ":", 2)[0]; u == "" || u == "root" || u == "0" {
		return "", fmt.Errorf("the image runs as root (USER %q); isolation \"vm\" on Apple container drops to the image's user, "+
			"so the Dockerfile needs a non-root USER", user)
	}
	workdir := cfg.WorkingDir
	if workdir == "" {
		workdir = "/"
	}
	ep, err := json.Marshal(append([]string{initPath}, cfg.Entrypoint...))
	if err != nil {
		return "", err
	}
	q := func(v string) string { b, _ := json.Marshal(v); return string(b) }
	return fmt.Sprintf(`FROM %s
USER root
RUN if ! command -v apt-get >/dev/null 2>&1; then \
      echo 'island: isolation "vm" on Apple container needs a Debian (apt-based) image, to install nftables and setpriv' >&2; exit 1; \
    fi \
 && apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends nftables util-linux \
 && rm -rf /var/lib/apt/lists/* \
 && test -x /usr/sbin/nft && test -x /usr/bin/setpriv \
 && if ! /usr/bin/setpriv --help | grep -q -- --seccomp-filter; then \
      echo 'island: setpriv here has no --seccomp-filter (util-linux 2.40 or later, e.g. Debian trixie); the session needs it to block vsock' >&2; exit 1; \
    fi
COPY island-init %s
COPY session.bpf %s
ENV ISLAND_USER=%s ISLAND_WORKDIR=%s
LABEL %s=%s %s=%s
ENTRYPOINT %s
`, base, initPath, FilterPath, q(user), q(workdir), labelBase, q(base), labelInit, q(initVersion()), ep), nil
}

// sessionImage checks the derived image exists and carries this binary's
// islandInit, and returns it.
func sessionImage(s *island.Island) (string, error) {
	img, _, err := sessionImageConfig(s)
	return img, err
}

// sessionImageConfig is sessionImage with the image's config, from the same
// inspect, for check to read its labels.
func sessionImageConfig(s *island.Island) (string, imageConfig, error) {
	img := Image(s)
	im, err := inspectImage(img)
	if err != nil {
		return "", imageConfig{}, fmt.Errorf("image %s not built (run: island build %s%s)", img, s.Name, buildFlag)
	}
	cfg, err := im.linux()
	if err != nil {
		return "", imageConfig{}, err
	}
	if v := cfg.Labels[labelInit]; v != initVersion() {
		return "", imageConfig{}, fmt.Errorf("image %s was built with a different island-init (%q, this binary has %q); rebuild it: island build %s",
			img, v, initVersion(), s.Name)
	}
	return img, cfg, nil
}

// ImageLabels makes the backend an island.ImageLabeler: the labels of the
// derived image sessions run from.
func (backend) ImageLabels(s *island.Island) (map[string]string, error) {
	im, err := inspectImage(Image(s))
	if err != nil {
		return nil, fmt.Errorf("image %s not built (run: island build %s --isolation vm)", Image(s), s.Name)
	}
	cfg, _, err := im.variant()
	if err != nil {
		return nil, err
	}
	return cfg.Labels, nil
}
