//go:build darwin

package main

// VM isolation on macOS: one Apple container VM per session.
import _ "github.com/WagnerJust/island/internal/applecontainer"
