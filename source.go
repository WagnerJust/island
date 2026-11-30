package island

import "embed"

// SourceFS is the binary's own Go source, so buildinfo can digest what it was
// built from. A digest of the source is the same for every GOOS and GOARCH,
// which a digest of the binary isn't, and it needs nothing from the build
// command: a plain `go install` carries it too.
//
// The patterns name every Go file one level under cmd and one or two under
// internal. The http route forwarder's source (internal/httpfwd/fwd) is in;
// the linux binary go generate builds from it (internal/httpfwd/fwdbin) is
// not, being per-architecture, so a stale one doesn't change the digest:
// `just build` regenerates it every time. A package nested deeper, or a package that starts embedding a non-Go file,
// must be added here; TestSourceFSCoversTheTree fails until it is.
//
//go:embed go.mod *.go cmd/*/*.go internal/*/*.go internal/*/*/*.go
var SourceFS embed.FS
