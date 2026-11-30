//go:build darwin

package main

// Seatbelt isolation: native macOS processes under a sandbox-exec profile.
import _ "github.com/WagnerJust/island/internal/seatbelt"
