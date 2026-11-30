//go:build darwin || linux

package island

import (
	"os"
	"syscall"
)

// statfs is the space an unprivileged user can still write on the
// filesystem holding p, and that filesystem's device.
func statfs(p string) (free, dev uint64, err error) {
	fi, err := os.Stat(p)
	if err != nil {
		return 0, 0, err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, 0, &os.PathError{Op: "statfs", Path: p, Err: err}
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		dev = uint64(sys.Dev)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), dev, nil
}
