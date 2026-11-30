package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// addArgs reads add's arguments: the island, the source, and its flags.
func addArgs(pos []string) (ref, src string, o island.AddOptions, err error) {
	var plain []int
	for i := 0; i < len(pos); i++ {
		a := pos[i]
		name, val, hasVal := strings.Cut(a, "=")
		switch name {
		case "--package":
			if hasVal {
				return "", "", o, fmt.Errorf("add: --package takes no value")
			}
			o.Package = true
			continue
		case "--name", "--bin":
			if !hasVal {
				if i+1 >= len(pos) {
					return "", "", o, fmt.Errorf("add: %s needs a value", name)
				}
				i++
				val = pos[i]
			}
			if name == "--name" {
				o.Name = val
			} else {
				o.Bins = append(o.Bins, val)
			}
			continue
		}
		if strings.HasPrefix(a, "--") {
			return "", "", o, fmt.Errorf("add: unknown flag %q", a)
		}
		plain = append(plain, i)
	}
	if len(plain) != 2 {
		return "", "", o, fmt.Errorf("add: usage: island add NAME SOURCE [--name N] [--bin B]... [--package]")
	}
	return pos[plain[0]], pos[plain[1]], o, nil
}

// toolDir resolves an island reference to its directory for cmd (add or
// tools). It needs only a Dockerfile, so a definition that another tool
// assembles can take tools too. One with no Dockerfile runs another's
// image, and is pointed at that image's owner.
func toolDir(ref, cmd string) (string, error) {
	dir, err := island.Resolve(ref)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("%s has no Dockerfile (make an island with island new %s)", dir, filepath.Base(dir))
	}
	if err := island.BorrowerRefusal(dir, cmd); err != nil {
		return "", err
	}
	return dir, nil
}

func runAdd(f flags) error {
	ref, src, o, err := addArgs(f.pos)
	if err != nil {
		return err
	}
	if len(f.extra) > 0 {
		return fmt.Errorf("add takes nothing after --")
	}
	dir, err := toolDir(ref, "add")
	if err != nil {
		return err
	}
	return island.Add(dir, src, o)
}

func runTools(f flags) error {
	if len(f.pos) == 0 {
		return fmt.Errorf("tools: missing island name")
	}
	dir, err := toolDir(f.pos[0], "tools")
	if err != nil {
		return err
	}
	switch rest := f.pos[1:]; {
	case len(rest) == 0:
		out, err := island.Describe(dir)
		if err != nil {
			return err
		}
		if out == "" {
			fmt.Printf("%s has no tools or skills added (island add %s SOURCE)\n", filepath.Base(dir), filepath.Base(dir))
			return nil
		}
		fmt.Print(out)
		return nil
	case len(rest) == 2 && rest[0] == "rm":
		return island.Remove(dir, rest[1])
	}
	return fmt.Errorf("tools: usage: island tools NAME [rm TOOL]")
}
