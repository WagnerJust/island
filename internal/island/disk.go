package island

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Free space `check` wants on each filesystem a backend writes to. Below it,
// check warns; it never fails over it, since the boundary holds either way.
const (
	// ImageFree is for an image store. One VM build on the Mac writes the
	// definition's image and a derived copy of it, and the bases that piled up
	// on 2026-11-19 and filled the disk mid-build were several GB each: 10
	// GiB is room for one more build of an image that size, with some left.
	ImageFree uint64 = 10 << 30
	// StateFree is for the state dir alone: logs and session records, capped
	// at 64 MiB per island. Under 1 GiB the filesystem is nearly full for
	// everything else, and a session's log is the first thing to stop.
	StateFree uint64 = 1 << 30
)

// DiskUse is one place a backend writes to, what it holds there, and the free
// space it wants. An empty Path means the place can't be measured from
// here, and Why says why.
type DiskUse struct {
	Path, What string
	Min        uint64
	Why        string
}

// StateDisk is the state dir's DiskUse.
func StateDisk(s *Island) DiskUse {
	d, err := s.StateDir()
	if err != nil {
		return DiskUse{What: "state", Why: err.Error()}
	}
	return DiskUse{Path: d, What: "state", Min: StateFree}
}

// DockerDisk is the docker image store's DiskUse: the daemon's root dir, if
// the daemon runs on this machine. Docker Desktop's doesn't: it keeps images
// in its VM's disk, which nothing on the Mac's side measures.
func DockerDisk() DiskUse {
	u := DiskUse{What: "docker images", Min: ImageFree}
	out, err := docker("info", "--format", "{{.Name}}\t{{.DockerRootDir}}")
	if err != nil {
		u.Why = err.Error()
		return u
	}
	host, _ := os.Hostname()
	u.Path, u.Why = dockerRoot(out, host)
	return u
}

// dockerRoot reads docker info's "<name>\t<root dir>", and returns the root
// dir only if the daemon's host name is this machine's: a path in another
// machine (or VM) would measure the wrong filesystem.
func dockerRoot(info, hostname string) (path, why string) {
	name, dir, ok := strings.Cut(strings.TrimSpace(info), "\t")
	switch {
	case !ok || dir == "":
		return "", fmt.Sprintf("docker info: unexpected %q", info)
	case ShortHostname(name) != ShortHostname(hostname):
		return "", fmt.Sprintf("the daemon is %s, not this machine, so its images are on its own disk (Docker Desktop's is its VM's)", name)
	}
	return dir, ""
}

// CheckDisk prints a check line for each filesystem among uses: ok, warn
// when it has less free than the most any use on it wants, or "--" when it
// can't be measured. It never fails.
func CheckDisk(uses ...DiskUse) {
	for _, l := range diskLines(uses, statDisk) {
		fmt.Println(l)
	}
}

// statDisk measures the filesystem holding p, or holding the nearest parent
// that exists: a state dir not made yet will be made there.
func statDisk(p string) (free, dev uint64, err error) {
	for {
		free, dev, err = statfs(p)
		if err == nil || !os.IsNotExist(err) {
			return
		}
		parent := filepath.Dir(p)
		if parent == p {
			return
		}
		p = parent
	}
}

type diskFS struct {
	path string
	what []string
	min  uint64
	free uint64
}

// diskLines groups uses by filesystem and formats one line for each, and one
// for each use that can't be measured. stat is statDisk, or a fake.
func diskLines(uses []DiskUse, stat func(string) (free, dev uint64, err error)) []string {
	var lines []string
	byDev := map[uint64]*diskFS{}
	var order []*diskFS
	for _, u := range uses {
		if u.Path == "" {
			lines = append(lines, diskLine("--  ", u.What, "unmeasured", u.Why))
			continue
		}
		free, dev, err := stat(u.Path)
		if err != nil {
			lines = append(lines, diskLine("--  ", u.What, "unmeasured", err.Error()))
			continue
		}
		f := byDev[dev]
		if f == nil {
			f = &diskFS{path: u.Path, free: free}
			byDev[dev] = f
			order = append(order, f)
		}
		f.what = append(f.what, u.What)
		f.min = max(f.min, u.Min)
	}
	var fsLines []string
	for _, f := range order {
		label := "disk for " + strings.Join(f.what, " and ")
		if f.free < f.min {
			fsLines = append(fsLines, diskLine("warn", label, gib(f.free)+" free",
				fmt.Sprintf("%s, under %s: a build can fill it and fail partway; free some space", f.path, gib(f.min))))
			continue
		}
		fsLines = append(fsLines, diskLine("ok  ", label, gib(f.free)+" free", f.path))
	}
	return append(fsLines, lines...)
}

func diskLine(mark, label, verb, why string) string {
	return fmt.Sprintf("  %s  %-40s %-9s (%s)", mark, label, verb, why)
}

func gib(n uint64) string {
	if n >= 10<<30 {
		return fmt.Sprintf("%d GiB", n>>30)
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}

// ShortHostname is a hostname lowercased, up to the first dot: macOS reports
// "Mac.localdomain" for a machine named Mac.
func ShortHostname(raw string) string {
	s, _, _ := strings.Cut(strings.ToLower(raw), ".")
	return s
}
