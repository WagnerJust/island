// Package buildinfo reports which build of island is running.
//
// It is accurate for release builds and for development builds alike, which is
// the harder half: a hardcoded constant is correct only on the day it is
// edited, and a version that lies about a dev build is worse than no version at
// all, because it is believed.
package buildinfo

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// devFallback is the version reported when nothing better can be determined:
// no build tag, no VCS metadata, no module version.
const devFallback = "0.0.0-dev"

// version is injected at build time with -ldflags
// (-X github.com/WagnerJust/island/internal/buildinfo.version=1.2.3), without
// the tag's leading v. The release workflow sets it from the pushed tag.
var version string

// Info is everything known about the running binary.
type Info struct {
	Version   string `json:"version"`
	Revision  string `json:"revision,omitempty"`
	Time      string `json:"time,omitempty"`
	Dirty     bool   `json:"dirty,omitempty"`
	GoVersion string `json:"go,omitempty"`
	// Source is the digest of the source the binary was built from; see
	// Source(). Empty from a binary that predates it.
	Source string `json:"source,omitempty"`
}

// Get assembles the build's identity from three sources, in descending order
// of precision.
//
// The VCS fields come from the toolchain itself: since Go 1.18 a build from a
// git working tree stamps the revision, the commit time and whether the tree
// was modified into the binary with no flags required. That is what keeps a
// plain `go install` honest even though it never runs the justfile.
func Get() Info {
	i := Info{Version: version, Source: Source()}

	bi, ok := debug.ReadBuildInfo()
	if !ok {
		if i.Version == "" {
			i.Version = devFallback
		}
		return i
	}

	i.GoVersion = bi.GoVersion
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			i.Revision = s.Value
		case "vcs.time":
			i.Time = s.Value
		case "vcs.modified":
			i.Dirty = s.Value == "true"
		}
	}

	if i.Version != "" {
		return i
	}

	// Installed with `go install module@version`: the module version is exact
	// and the toolchain records no VCS data, since it built from the module
	// cache rather than a working tree.
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		i.Version = strings.TrimPrefix(v, "v")
		return i
	}

	// Built from a working tree without -ldflags. There is no tag to anchor to,
	// so say so and carry the commit, which is the part that identifies it.
	i.Version = devFallback
	if i.Revision != "" {
		i.Version += "+g" + ShortRevision(i.Revision)
		if i.Dirty {
			i.Version += ".dirty"
		}
	}
	return i
}

// ShortRevision abbreviates a git revision the way git does.
func ShortRevision(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// String is the one-line form: the semantic version alone.
func (i Info) String() string { return i.Version }

// Long is the multi-line form, for `island version`.
func (i Info) Long() string {
	var b strings.Builder
	fmt.Fprintf(&b, "island %s\n", i.Version)
	if i.Revision != "" {
		dirty := ""
		if i.Dirty {
			dirty = " (modified)"
		}
		fmt.Fprintf(&b, "  commit  %s%s\n", i.Revision, dirty)
	}
	if i.Source != "" {
		fmt.Fprintf(&b, "  source  %s\n", ShortSource(i.Source))
	}
	if i.Time != "" {
		fmt.Fprintf(&b, "  built   %s\n", i.Time)
	}
	if i.GoVersion != "" {
		fmt.Fprintf(&b, "  go      %s\n", i.GoVersion)
	}
	return b.String()
}
