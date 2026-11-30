package applecontainer

import (
	"os"
	"path/filepath"

	"github.com/WagnerJust/island/internal/island"
)

// imageDisk is where container keeps its images, VM disks and builder: its
// default app root, ~/Library/Application Support/com.apple.container. A
// `container system start --app-root` elsewhere isn't seen; that root's
// filesystem is the one that matters then.
func imageDisk() island.DiskUse {
	u := island.DiskUse{What: "container images", Min: island.ImageFree}
	home, err := os.UserHomeDir()
	if err != nil {
		u.Why = err.Error()
		return u
	}
	u.Path = filepath.Join(home, "Library", "Application Support", "com.apple.container")
	return u
}
