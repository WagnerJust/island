package island

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeFS struct {
	free, dev uint64
}

func fakeStat(m map[string]fakeFS) func(string) (uint64, uint64, error) {
	return func(p string) (uint64, uint64, error) {
		f, ok := m[p]
		if !ok {
			return 0, 0, errors.New("statfs " + p + ": no such file")
		}
		return f.free, f.dev, nil
	}
}

func TestDiskThreshold(t *testing.T) {
	for _, c := range []struct {
		free uint64
		min  uint64
		mark string
	}{
		{ImageFree, ImageFree, "ok  "},
		{ImageFree - 1, ImageFree, "warn"},
		{3 << 30, ImageFree, "warn"}, // the incident: a few GB left, a multi-GB base to write
		{3 << 30, StateFree, "ok  "},
		{StateFree - 1, StateFree, "warn"},
	} {
		lines := diskLines([]DiskUse{{Path: "/x", What: "w", Min: c.min}}, fakeStat(map[string]fakeFS{"/x": {c.free, 1}}))
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "  "+c.mark+"  ") {
			t.Errorf("free %d, min %d: %q, want %q", c.free, c.min, lines, c.mark)
		}
	}
}

// Uses on one filesystem share a line, held to the largest minimum: the
// Mac's state dir and image store are both on its data volume.
func TestDiskGroupsByFilesystem(t *testing.T) {
	stat := fakeStat(map[string]fakeFS{
		"/images": {5 << 30, 1},
		"/state":  {5 << 30, 1},
		"/other":  {5 << 30, 2},
	})
	lines := diskLines([]DiskUse{
		{Path: "/images", What: "container images", Min: ImageFree},
		{Path: "/state", What: "state", Min: StateFree},
		{Path: "/other", What: "more state", Min: StateFree},
		{What: "docker images", Why: "the daemon is docker-desktop"},
		{Path: "/gone", What: "x", Min: StateFree},
	}, stat)
	if len(lines) != 4 {
		t.Fatalf("lines: %q", lines)
	}
	if !strings.Contains(lines[0], "warn  disk for container images and state") || !strings.Contains(lines[0], "5.0 GiB free") {
		t.Errorf("shared filesystem: %q", lines[0])
	}
	if !strings.Contains(lines[1], "ok    disk for more state") {
		t.Errorf("own filesystem: %q", lines[1])
	}
	if !strings.Contains(lines[2], "--    docker images") || !strings.Contains(lines[2], "docker-desktop") {
		t.Errorf("unmeasured: %q", lines[2])
	}
	if !strings.Contains(lines[3], "--    x") || !strings.Contains(lines[3], "no such file") {
		t.Errorf("stat error: %q", lines[3])
	}
}

func TestDockerRoot(t *testing.T) {
	if p, why := dockerRoot("homeserver\t/var/lib/docker\n", "homeserver.example.net"); p != "/var/lib/docker" || why != "" {
		t.Errorf("local daemon: %q %q", p, why)
	}
	if p, why := dockerRoot("docker-desktop\t/var/lib/docker", "alices-laptop"); p != "" || !strings.Contains(why, "docker-desktop") {
		t.Errorf("Docker Desktop: %q %q", p, why)
	}
	if p, _ := dockerRoot("garbage", "x"); p != "" {
		t.Errorf("garbage: %q", p)
	}
}

// statDisk measures a directory that doesn't exist yet on the filesystem
// it will be made on.
func TestStatDiskMissingDir(t *testing.T) {
	d := t.TempDir()
	free, dev, err := statDisk(filepath.Join(d, "not", "yet"))
	if err != nil {
		t.Fatal(err)
	}
	wfree, wdev, err := statfs(d)
	if err != nil {
		t.Fatal(err)
	}
	if dev != wdev || free == 0 || wfree == 0 {
		t.Errorf("got free %d dev %d, parent has dev %d", free, dev, wdev)
	}
	if _, _, err := statfs(filepath.Join(d, "nope")); !os.IsNotExist(err) {
		t.Errorf("statfs of a missing path: %v", err)
	}
}
