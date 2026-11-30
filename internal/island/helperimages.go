package island

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// HelperName is the local name for a helper image (the forwarder, the
// sidecar) built or pulled for another architecture: the canonical name
// with -<arch> on its tag. The builder's own canonical names keep pointing
// at its own architecture's images, so it can still run its own islands
// (ADR 0011).
func HelperName(canonical, arch string) string { return canonical + "-" + arch }

// helperOps is what helperImages needs from an engine.
type helperOps struct {
	// forwarderRef is ForwarderRef on the engine: it makes sure this
	// machine's own ForwarderTag exists, and is called before anything is
	// pulled for another platform.
	forwarderRef func() string
	have         func(ref string) bool
	pull         func(ref, platform string) error
	build        func(tag, platform, dockerfile string) error
	tag          func(src, dst string) error
	// arch is the architecture of ref's variant for want.
	arch func(ref, want string) (string, error)
}

// helperImages makes sure the forwarder and sidecar images exist for want,
// and returns their names, in that order, and the retag map an export
// records for them: saved name to canonical name. For this machine's own
// architecture (host) the names are the canonical ones and the map is empty.
func helperImages(ops helperOps, want, host string) ([]string, map[string]string, error) {
	// First, before any pull for another platform can change what the
	// pinned reference resolves to here.
	if fwd := ops.forwarderRef(); fwd != ForwarderTag {
		return nil, nil, fmt.Errorf("couldn't tag %s as %s, and only a tag survives the move: is the image pulled?", ForwarderImage, ForwarderTag)
	}
	if want == host {
		if !ops.have(SidecarImage) {
			fmt.Fprintf(os.Stderr, "island: building %s (once per host)\n", SidecarImage)
			if err := ops.build(SidecarImage, "", sidecarDockerfile); err != nil {
				return nil, nil, err
			}
		}
		return []string{ForwarderTag, SidecarImage}, nil, nil
	}
	platform := "linux/" + want
	fwd := HelperName(ForwarderTag, want)
	if !ops.have(fwd) {
		fmt.Fprintf(os.Stderr, "island: pulling %s for %s as %s\n", ForwarderImage, platform, fwd)
		if err := ops.pull(ForwarderImage, platform); err != nil {
			return nil, nil, err
		}
		if err := ops.tag(ForwarderImage, fwd); err != nil {
			return nil, nil, err
		}
	}
	side := HelperName(SidecarImage, want)
	if !ops.have(side) {
		fmt.Fprintf(os.Stderr, "island: building %s for %s\n", side, platform)
		if err := ops.build(side, platform, sidecarDockerfile); err != nil {
			return nil, nil, err
		}
	}
	// A reference that isn't a multi-arch index pulls the one platform it
	// has, whatever --platform asked for; say so rather than export it.
	for _, ref := range []string{fwd, side} {
		got, err := ops.arch(ref, want)
		if err != nil {
			return nil, nil, err
		}
		if got != want {
			return nil, nil, fmt.Errorf("%s is linux/%s, not %s: the image it came from has no %s variant", ref, got, platform, platform)
		}
	}
	return []string{fwd, side}, map[string]string{fwd: ForwarderTag, side: SidecarImage}, nil
}

// dockerHelperOps are helperOps on docker.
func dockerHelperOps() helperOps {
	return helperOps{
		forwarderRef: forwarderRef,
		have:         func(ref string) bool { _, err := docker("image", "inspect", ref); return err == nil },
		pull: func(ref, platform string) error {
			_, err := docker("pull", "-q", "--platform", platform, ref)
			return err
		},
		build: func(tag, platform, df string) error {
			args := []string{"build", "-q", "-t", tag}
			if platform != "" {
				args = append(args, "--platform", platform)
			}
			cmd := exec.Command("docker", append(args, "-")...)
			cmd.Stdin = strings.NewReader(df)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("building %s: %s", tag, strings.TrimSpace(string(out)))
			}
			return nil
		},
		tag:  func(src, dst string) error { _, err := docker("tag", src, dst); return err },
		arch: dockerImageArch,
	}
}

// dockerPlatform runs a docker command with --platform linux/<arch> placed
// after its subcommand words (pre), and without the flag on a docker too old
// to know it there. On the containerd image store one name can hold several
// platforms, so a command that doesn't say which gets the daemon's own, or
// all of them; on the older store an image has one platform and the flag
// only confirms it.
func dockerPlatform(arch string, pre []string, rest ...string) (string, error) {
	out, err := docker(append(append(append([]string{}, pre...), "--platform", "linux/"+arch), rest...)...)
	if err != nil && strings.Contains(err.Error(), "unknown flag") {
		return docker(append(append([]string{}, pre...), rest...)...)
	}
	return out, err
}

// dockerImageArch is the architecture of ref's variant for want, asked for
// by platform: an error when the image has no such variant locally, which a
// plain inspect of a multi-platform name wouldn't show.
func dockerImageArch(ref, want string) (string, error) {
	got, err := dockerPlatform(want, []string{"image", "inspect"}, "--format", "{{.Architecture}}", ref)
	if err != nil {
		return "", fmt.Errorf("%s has no linux/%s variant here: %w", ref, want, err)
	}
	return got, nil
}

// helperPrefixes are the canonical names a retag may give: an export is a
// file from somewhere else, and its retag map must not rename anything but
// island's own helper images.
var helperPrefixes = []string{"island-forwarder:", "island-sidecar:"}

// checkRetag refuses a retag map that names an image the export doesn't
// carry, or gives a name other than a helper image's.
func (m Manifest) checkRetag() error {
	for saved, canon := range m.Retag {
		if !contains(m.Images, saved) {
			return fmt.Errorf("export manifest: retag names %s, which it doesn't carry", saved)
		}
		ok := false
		for _, p := range helperPrefixes {
			ok = ok || strings.HasPrefix(canon, p)
		}
		if !ok || saved == canon {
			return fmt.Errorf("export manifest: retag %s as %s: only island's helper images are renamed", saved, canon)
		}
	}
	return nil
}

// ApplyRetag gives every saved helper image its canonical name, after the
// images are loaded.
func ApplyRetag(mv ImageMover, m Manifest) error {
	if err := m.checkRetag(); err != nil {
		return err
	}
	saved := make([]string, 0, len(m.Retag))
	for k := range m.Retag {
		saved = append(saved, k)
	}
	sort.Strings(saved)
	for _, k := range saved {
		if err := mv.Tag(k, m.Retag[k]); err != nil {
			return fmt.Errorf("naming %s as %s: %w", k, m.Retag[k], err)
		}
	}
	return nil
}
