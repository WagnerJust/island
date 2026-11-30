package httpfwd

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
)

// The forwarder program, cross-compiled for linux on the CLI's own
// architecture: a forwarder container on Docker Desktop (Apple silicon)
// runs linux/arm64, and on a Linux amd64 host linux/amd64, which is what
// the CLI on each is built for. `just build` and `just install` run this first; a
// plain `go build` leaves fwdbin without it, and Binary says how to fix
// that rather than an http route failing later.
//
//go:generate env GOOS=linux CGO_ENABLED=0 go build -trimpath "-ldflags=-s -w" -o fwdbin/httpfwd-linux-$GOARCH ./fwd

//go:embed fwdbin
var bin embed.FS

// Binary is the linux forwarder program for arch, and its SHA-256 (short),
// which names it on the host and labels the forwarders it runs in.
func Binary(arch string) ([]byte, string, error) {
	b, err := fs.ReadFile(bin, "fwdbin/httpfwd-linux-"+arch)
	if err != nil || len(b) == 0 {
		return nil, "", fmt.Errorf("this island binary was built without the http route forwarder for linux/%s; "+
			"build it with `just build` or `just install` (they run `go generate ./internal/httpfwd` first)", arch)
	}
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:8]), nil
}
