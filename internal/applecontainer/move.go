package applecontainer

import (
	"fmt"
	"sync"

	"github.com/WagnerJust/island/internal/island"
)

var fwd struct {
	once sync.Once
	ref  string
}

// forwarderRef is island.ForwarderRef for container's image store, worked
// out once per process.
func forwarderRef() string {
	fwd.once.Do(func() {
		fwd.ref = island.ForwarderRef(
			func(ref string) bool { _, err := inspectImage(ref); return err == nil },
			func(ref string) error { _, err := cli("image", "pull", ref); return err },
			func(src, dst string) error { _, err := cli("image", "tag", src, dst); return err },
		)
	})
	return fwd.ref
}

// Images, SaveImages, LoadImages and Tag make the backend a
// island.ImageMover. A session runs from the derived image, which names its
// base by a local tag, so that tag travels too. Its images are always this
// Mac's architecture (build refuses another), so nothing is retagged.
func (backend) Images(s *island.Island) ([]string, map[string]string, error) {
	refs, err := images(s)
	return refs, nil, err
}

func images(s *island.Island) ([]string, error) {
	notBuilt := fmt.Errorf("image %s not built (run: island build %s --isolation vm)", Image(s), s.Name)
	derived, err := inspectImage(Image(s))
	if err != nil {
		return nil, notBuilt
	}
	cfg, _, err := derived.variant()
	if err != nil {
		return nil, err
	}
	refs := []string{Image(s)}
	if base := cfg.Labels[labelBase]; base != "" {
		if _, err := inspectImage(base); err != nil {
			return nil, fmt.Errorf("%s is built on %s, which is gone: rebuild (island build %s --isolation vm)", Image(s), base, s.Name)
		}
		refs = append(refs, base)
	}
	if _, err := inspectImage(s.Image); err == nil {
		refs = append(refs, s.Image)
	}
	f := forwarderRef()
	if f != island.ForwarderTag {
		return nil, fmt.Errorf("couldn't tag %s as %s, and only a tag is sure to survive the move: is the image pulled?", island.ForwarderImage, island.ForwarderTag)
	}
	return append(refs, f), nil
}

// arch is unused: container builds and holds this machine's platform only,
// and an island for another architecture is refused at build.
func (backend) SaveImages(refs []string, file, arch string) error {
	_, err := cli(append([]string{"image", "save", "-o", file}, refs...)...)
	return err
}

func (backend) LoadImages(file, arch string) error {
	_, err := cli("image", "load", "-i", file)
	return err
}

func (backend) Tag(src, dst string) error {
	_, err := cli("image", "tag", src, dst)
	return err
}
