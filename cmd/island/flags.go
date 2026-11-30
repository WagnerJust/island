package main

import (
	"fmt"
	"strings"
)

// flags are what a command that loads an island takes besides its arguments.
type flags struct {
	isolation, as string
	// pos is everything before "--" that isn't one of the flags above, in
	// order: the island name first, then anything the command passes on
	// (build's docker args, run's agent args).
	pos []string
	// extra is everything after "--".
	extra []string
}

func parseFlags(args []string) (flags, error) {
	var f flags
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.extra = append(f.extra, args[i+1:]...)
			break
		}
		var dst *string
		name, val, hasVal := strings.Cut(a, "=")
		switch name {
		case "--isolation":
			dst = &f.isolation
		case "--as":
			dst = &f.as
		default:
			f.pos = append(f.pos, a)
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return f, fmt.Errorf("%s: missing value", name)
			}
			i++
			val = args[i]
		}
		if val == "" {
			return f, fmt.Errorf("%s: missing value", name)
		}
		*dst = val
	}
	return f, nil
}
