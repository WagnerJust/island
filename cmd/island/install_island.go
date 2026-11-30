package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/island"
)

// installSource reads install's first argument: a directory if it contains
// a slash or is ".", else a template or an installed island's name.
func installSource(f flags) (src, name string, isDir bool, err error) {
	src = f.pos[0]
	isDir = src == "." || strings.ContainsRune(src, '/')
	name = f.as
	if isDir {
		if src, err = filepath.Abs(src); err != nil {
			return
		}
		if fi, e := os.Stat(filepath.Join(src, island.ConfigFile)); e != nil || fi.IsDir() {
			err = fmt.Errorf("install: %s has no %s", src, island.ConfigFile)
			return
		}
		if name == "" {
			name = strings.ToLower(filepath.Base(src))
		}
	} else if name == "" {
		name = src
	}
	if _, e := island.Resolve(name); e != nil {
		err = fmt.Errorf("install: %w (pick one with --as)", e)
	}
	return
}

// runInstall puts an island under Root, then builds and checks it.
//
// A template is rendered only if the island doesn't exist yet: a definition
// is hand-edited after creation. A directory is copied with rsync -a and no
// --delete, so state the island wrote into its own directory survives.
func runInstall(f flags) error {
	if len(f.pos) == 0 {
		return fmt.Errorf("install: missing template or directory")
	}
	src, name, isDir, err := installSource(f)
	if err != nil {
		return err
	}
	dst, err := island.Resolve(name)
	if err != nil {
		return err
	}
	_, statErr := os.Stat(filepath.Join(dst, island.ConfigFile))
	present := statErr == nil
	switch {
	case isDir && src != dst:
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		fmt.Printf("rsync -a %s/ %s/\n", src, dst)
		c := exec.Command("rsync", "-a", src+"/", dst+"/")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("rsync: %w", err)
		}
	case isDir, present:
		fmt.Printf("%s present; building and checking it\n", dst)
	default:
		if _, err := fs.Stat(root.TemplatesFS, "templates/"+src); err != nil {
			return fmt.Errorf("install: %q is neither a template nor an installed island (templates: island templates)", src)
		}
		if _, err := island.New(root.TemplatesFS, name, src); err != nil {
			return err
		}
		fmt.Printf("rendered template %s into %s\n", src, dst)
		if setup := island.Setup(dst); setup != "" {
			fmt.Printf("\n%s\n\n", setup)
		}
	}

	s, err := island.LoadWith(name, island.LoadOptions{Isolation: f.isolation})
	if err != nil {
		return err
	}
	b, err := s.Backend()
	if err != nil {
		return err
	}
	fmt.Println(resolveLine(s))
	if err := foreignRefusal("build", b, s); err != nil {
		return err
	}
	if err := b.Build(s, append(append([]string{}, f.pos[1:]...), f.extra...)); err != nil {
		return err
	}
	if s.Foreign() {
		fmt.Printf("built; not checked: %s is for another machine. Next: island export %s\n", s.Name, s.Name)
		return nil
	}
	return checkAndWarn(b, s)
}
