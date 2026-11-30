//go:build !darwin

package seatbelt

import "os"

// Seatbelt exists only on macOS. These keep the package building elsewhere,
// so its profile and proxy tests run on Linux too.

func isTerminal(fd uintptr) bool         { return false }
func reclaimTerminal(fd uintptr)         {}
func rdev(fi os.FileInfo) (uint64, bool) { return 0, false }
