//go:build !darwin

package main

// probeApple: Apple container runs on macOS only.
func probeApple() ([]labelled, error) { return nil, nil }
