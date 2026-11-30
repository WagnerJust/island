//go:build !darwin

package applecontainer

// Apple's container exists only on macOS. This keeps the package building
// elsewhere, so its tests run on Linux too.
func isTerminal(fd uintptr) bool { return false }
