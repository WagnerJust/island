package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/WagnerJust/island/internal/buildinfo"
	"github.com/WagnerJust/island/internal/island"
)

// thisMachine is what an export must match to be used here, for an island
// named name: the same facts `island machine` prints.
func thisMachine(name string) (island.Machine, error) {
	t, err := island.ThisMachine()
	if err != nil {
		return island.Machine{}, err
	}
	return island.Machine{Arch: t.Arch, UID: t.UID, GID: t.GID, Home: t.Home, Dir: t.Dir(name)}, nil
}

// optValue takes "-o FILE" or "--flag" out of args.
func optValue(args []string, name string, takesValue bool) (rest []string, val string, set bool, err error) {
	for i := 0; i < len(args); i++ {
		if args[i] != name {
			rest = append(rest, args[i])
			continue
		}
		set = true
		if takesValue {
			if i+1 >= len(args) {
				return nil, "", false, fmt.Errorf("%s: missing value", name)
			}
			i++
			val = args[i]
		}
	}
	return rest, val, set, nil
}

// runExport writes a built island to one file: its directory and the
// images it runs from, for a machine that can't build it.
func runExport(f flags) error {
	pos, out, _, err := optValue(f.pos, "-o", true)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: island export <name> [-o FILE] [--isolation X]")
	}
	s, err := island.LoadWith(pos[0], island.LoadOptions{Isolation: f.isolation})
	if err != nil {
		return err
	}
	if _, err := s.Backend(); err != nil {
		return err
	}
	// The engine the island's target runs the isolation on, which for a
	// Linux target is docker even on a Mac (ADR 0011).
	mv, engine, err := island.MoverForEngine(s.Isolation, s.Engine)
	if err != nil {
		return err
	}
	// What the images were rendered for: the target, else this machine.
	there, err := s.TargetMachine()
	if err != nil {
		return err
	}
	refs, retag, err := mv.Images(s)
	if err != nil {
		return err
	}
	if err := s.VerifyExport(mv); err != nil {
		return err
	}
	if out == "" {
		out = fmt.Sprintf("%s-%s-linux-%s.island.tar.gz", s.ImageKey(), engine, there.Arch)
	}
	hits, _ := island.ScanSecrets(s.Dir, s.Dir)
	for _, h := range hits {
		fmt.Fprintf(os.Stderr, "island: warning: the export includes %s, which looks like %s\n", h.Path, h.Kind)
	}

	tmp, err := os.MkdirTemp(filepath.Dir(out), ".island-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	images := filepath.Join(tmp, "images.tar")
	fmt.Printf("island: saving %d images from %s\n", len(refs), engine)
	if err := mv.SaveImages(refs, images, s.WantArch()); err != nil {
		return err
	}
	info := buildinfo.Get()
	m := island.Manifest{
		Format: island.ExportFormat, Name: s.Name, Isolation: s.Isolation, Engine: engine,
		Arch: there.Arch, UID: there.UID, GID: there.GID, Home: there.Home, Dir: there.Dir,
		Images: refs, Retag: retag, Version: info.Version, Source: info.Source, Created: time.Now().UTC().Format(time.RFC3339),
	}
	part := filepath.Join(tmp, "export")
	w, err := os.Create(part)
	if err != nil {
		return err
	}
	if err := island.WriteExport(w, m, s.Dir, images); err != nil {
		w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := os.Rename(part, out); err != nil {
		return err
	}
	whose := "this machine"
	if s.Target != nil {
		whose = "its target.json"
	}
	fmt.Printf("wrote %s\n  for (from %s): linux/%s images under %s (isolation %s), uid %d, gid %d, home %s, directory %s\n"+
		"  on a machine that matches: island import %s\n",
		out, whose, m.Arch, engine, m.Isolation, m.UID, m.GID, m.Home, m.Dir, filepath.Base(out))
	return nil
}

// skewWarning is import's warning when the export came from another build
// of island, or "" when it is the same build. Names that a build derives
// from its own source stop matching: the sidecar image's tag, and on a Mac
// the vm image's init version. Both then need a rebuild, which needs the
// network this machine may not have.
func skewWarning(m island.Manifest, here, sidecar string) string {
	if m.Source == "" || m.Source == here {
		return ""
	}
	var breaks []string
	if m.Engine == "docker" {
		carried := false
		for _, r := range m.Images {
			carried = carried || r == sidecar || m.Retag[r] == sidecar
		}
		if !carried {
			breaks = append(breaks, "the sidecar image this build looks for ("+sidecar+") isn't in it, so check will try to build one")
		}
	}
	if m.Engine == "apple-container" {
		breaks = append(breaks, "the vm image's island-init differs, so check will refuse it and ask for a rebuild")
	}
	what := "anything this build names after its own source"
	if len(breaks) > 0 {
		what = strings.Join(breaks, "; ")
	}
	return fmt.Sprintf("island: warning: this export was made by another build of island (source %s; this is %s): %s. "+
		"Run the same build on both machines (island version shows source), then export again.",
		buildinfo.ShortSource(m.Source), buildinfo.ShortSource(here), what)
}

// runImport loads an export: the island directory, unless it is there
// already and --images-only says to keep it, and the images.
func runImport(args []string) error {
	args, _, imagesOnly, err := optValue(args, "--images-only", false)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: island import <file> [--images-only]")
	}
	in, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.MkdirTemp("", "island-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	images := filepath.Join(tmp, "images.tar")

	var mv island.ImageMover
	wroteDir := ""
	m, err := island.ReadExport(in, func(m island.Manifest) (string, string, error) {
		here, err := thisMachine(m.Name)
		if err != nil {
			return "", "", err
		}
		if err := m.Fits(here); err != nil {
			return "", "", err
		}
		var engine string
		if mv, engine, err = island.MoverFor(m.Isolation); err != nil {
			return "", "", err
		}
		if engine != m.Engine {
			return "", "", fmt.Errorf("this export's images were saved from %s, and isolation %s on this machine runs on %s: "+
				"export it on a machine like this one", m.Engine, m.Isolation, engine)
		}
		if imagesOnly {
			return "", images, nil
		}
		if _, err := os.Lstat(here.Dir); err == nil {
			return "", "", fmt.Errorf("%s already exists: remove it, or pass --images-only to keep it and load only the images", here.Dir)
		}
		wroteDir = here.Dir
		return here.Dir, images, nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("island: loading %d images into %s\n", len(m.Images), m.Engine)
	if err := mv.LoadImages(images, m.Arch); err != nil {
		return err
	}
	if err := island.ApplyRetag(mv, m); err != nil {
		return err
	}
	if wroteDir != "" {
		fmt.Printf("imported %s into %s\n", m.Name, wroteDir)
	} else {
		fmt.Printf("imported the images of %s; its directory was left as it is\n", m.Name)
	}
	if msg := skewWarning(m, buildinfo.Get().Source, island.SidecarImage); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
	}
	fmt.Printf("next: island check %s --isolation %s\n", m.Name, m.Isolation)
	return nil
}
