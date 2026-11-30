package island

import (
	"strings"
	"sync"
)

// ForwarderTag is a local name for ForwarderImage. A digest reference
// doesn't survive `docker save` and `docker load` (the loaded image has no
// repo digest, so the reference misses and the engine tries to pull), and a
// machine that imported its images may have no registry to pull from. A tag
// does survive, so forwarders and probes run from this one. Its name carries
// the digest: a new pin is a new tag.
var ForwarderTag = func() string {
	_, d, _ := strings.Cut(ForwarderImage, "@sha256:")
	if len(d) > 16 {
		d = d[:16]
	}
	return "island-forwarder:" + d
}()

// ForwarderRef is the image reference to run forwarders and probes from on
// an engine, given how to inspect, pull and tag there: ForwarderTag when it
// exists or can be made, else ForwarderImage itself, which is what every
// engine ran before the tag existed. So a failure here costs nothing: the
// engine pulls the pinned reference as it always did.
func ForwarderRef(have func(ref string) bool, pull func(ref string) error, tag func(src, dst string) error) string {
	if have(ForwarderTag) {
		return ForwarderTag
	}
	if !have(ForwarderImage) {
		pull(ForwarderImage)
	}
	if tag(ForwarderImage, ForwarderTag) == nil && have(ForwarderTag) {
		return ForwarderTag
	}
	return ForwarderImage
}

var dockerFwd struct {
	once sync.Once
	ref  string
}

// forwarderRef is ForwarderRef for docker, worked out once per process.
func forwarderRef() string {
	dockerFwd.once.Do(func() {
		dockerFwd.ref = ForwarderRef(
			func(ref string) bool { _, err := docker("image", "inspect", ref); return err == nil },
			func(ref string) error { _, err := docker("pull", "-q", ref); return err },
			func(src, dst string) error { _, err := docker("tag", src, dst); return err },
		)
	})
	return dockerFwd.ref
}
