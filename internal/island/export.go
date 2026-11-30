package island

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ExportFormat is the newest version of the file `island export` writes.
// Format 2 adds Retag, and an export is written as format 2 only when it
// has one: an older island then refuses it, where reading it as format 1
// would leave its helper images unnamed. Format 1 is still read.
const ExportFormat = 2

// exportFormatFor is the format a manifest is written as.
func exportFormatFor(m Manifest) int {
	if len(m.Retag) > 0 {
		return 2
	}
	return 1
}

// Names inside an export: the manifest first, so import can refuse before
// it writes anything, then the island directory, then the images.
const (
	exportManifest = "manifest.json"
	exportDir      = "dir/"
	exportImages   = "images.tar"
)

// Manifest says what an export holds and which machines it fits. An image is
// built for one architecture and one user: `island new` renders the uid, gid
// and home path into the Dockerfile, and a definition can name its own
// directory. So an export fits a machine only where all of those are the
// same, and import refuses the rest. They describe the machine the island
// was rendered for (its target.json, ADR 0011), not the one that exported it.
type Manifest struct {
	Format    int      `json:"format"`
	Name      string   `json:"name"`
	Isolation string   `json:"isolation"`
	Engine    string   `json:"engine"`
	Arch      string   `json:"arch"`
	UID       int      `json:"uid"`
	GID       int      `json:"gid"`
	Home      string   `json:"home"`
	Dir       string   `json:"dir"`
	Images    []string `json:"images"`
	// Retag maps a saved image name to the name import gives it: helper
	// images for another architecture, saved under arch-suffixed names
	// (HelperName). Empty when the export is for the exporter's own
	// architecture.
	Retag map[string]string `json:"retag,omitempty"`
	// Version and Source are the island build that exported it.
	Version string `json:"version,omitempty"`
	Source  string `json:"source,omitempty"`
	Created string `json:"created,omitempty"`
}

// Machine is the side of a Manifest that import compares with where it runs.
type Machine struct {
	Arch     string
	UID, GID int
	Home     string
	// Dir is where the island's directory would be here.
	Dir string
}

// Fits reports why an export can't be used on a machine: every difference,
// since each one is a separate export to make.
func (m Manifest) Fits(here Machine) error {
	if m.Format < 1 || m.Format > ExportFormat || (m.Format == 1 && len(m.Retag) > 0) {
		return fmt.Errorf("export format %d, and this island reads formats 1 to %d: export it again with this build", m.Format, ExportFormat)
	}
	if err := m.checkRetag(); err != nil {
		return err
	}
	var diff []string
	add := func(what string, there, here any) {
		if there != here {
			diff = append(diff, fmt.Sprintf("%s %v (here: %v)", what, there, here))
		}
	}
	add("architecture", m.Arch, here.Arch)
	add("uid", m.UID, here.UID)
	add("gid", m.GID, here.GID)
	add("home", m.Home, here.Home)
	add("island directory", m.Dir, here.Dir)
	if len(diff) > 0 {
		return fmt.Errorf("this export was made for %s. Its images are built for that architecture, user and path, so it can't be used here: "+
			"export again on a machine that matches this one, or build here", strings.Join(diff, ", "))
	}
	return nil
}

// WriteExport writes an export to w: the manifest, the island directory
// dir, and the image archive at images. Symbolic links are stored as links,
// never followed; sockets and devices are left out.
func WriteExport(w io.Writer, m Manifest, dir, images string) error {
	m.Format = exportFormatFor(m)
	if err := m.checkRetag(); err != nil {
		return err
	}
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: exportManifest, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(mb); err != nil {
		return err
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case !fi.Mode().IsRegular() && !fi.IsDir():
			return nil
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		h.Name = exportDir + filepath.ToSlash(rel)
		if fi.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		return copyFile(tw, p, fi.Size())
	})
	if err != nil {
		return err
	}
	fi, err := os.Stat(images)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: exportImages, Mode: 0o600, Size: fi.Size(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if err := copyFile(tw, images, fi.Size()); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// copyFile writes exactly size bytes of the file at p: a file that changed
// length under the walk is an error, not a corrupt archive.
func copyFile(w io.Writer, p string, size int64) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.CopyN(w, f, size)
	if err != nil {
		return fmt.Errorf("%s: read %d of %d bytes: %w", p, n, size, err)
	}
	return nil
}

// ReadExport reads an export from r. accept is called with the manifest
// before anything is written, and returns where the island directory goes
// ("" to leave it out) and where to put the image archive. The directory is
// written to a new path beside its destination and renamed into place at
// the end, so a failed import leaves no half-written island.
func ReadExport(r io.Reader, accept func(Manifest) (dir, images string, err error)) (Manifest, error) {
	var m Manifest
	gz, err := gzip.NewReader(r)
	if err != nil {
		return m, fmt.Errorf("not an island export: %w", err)
	}
	tr := tar.NewReader(gz)
	h, err := tr.Next()
	if err != nil || h.Name != exportManifest {
		return m, errors.New("not an island export: it doesn't start with a manifest")
	}
	if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&m); err != nil {
		return m, fmt.Errorf("not an island export: manifest: %w", err)
	}
	dir, images, err := accept(m)
	if err != nil {
		return m, err
	}
	staging := ""
	if dir != "" {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return m, err
		}
		if staging, err = os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".importing-"); err != nil {
			return m, err
		}
		defer os.RemoveAll(staging)
	}
	gotImages := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, err
		}
		switch {
		case h.Name == exportImages:
			if err := writeNew(images, tr, 0o600); err != nil {
				return m, err
			}
			gotImages = true
		case strings.HasPrefix(h.Name, exportDir):
			if staging == "" {
				continue
			}
			if err := extractEntry(staging, strings.TrimPrefix(h.Name, exportDir), h, tr); err != nil {
				return m, err
			}
		default:
			return m, fmt.Errorf("not an island export: unexpected entry %q", h.Name)
		}
	}
	if !gotImages {
		return m, errors.New("the export has no images: it is cut short")
	}
	if staging != "" {
		if err := os.Chmod(staging, 0o755); err != nil {
			return m, err
		}
		if err := os.Rename(staging, dir); err != nil {
			return m, err
		}
	}
	return m, nil
}

// extractEntry writes one directory entry under root. The name must stay inside
// root, and nothing is written through a link an earlier entry made: an
// export is a file from somewhere else, and must not be able to write
// outside the island directory it claims to hold.
func extractEntry(root, name string, h *tar.Header, r io.Reader) error {
	clean := path.Clean(name)
	if name == "" || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("export entry %q is outside the island directory", name)
	}
	dst := filepath.Join(root, filepath.FromSlash(clean))
	for p := filepath.Dir(dst); p != root && strings.HasPrefix(p, root); p = filepath.Dir(p) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("export entry %q goes through a link", name)
		}
	}
	mode := fs.FileMode(h.Mode) & 0o777
	switch h.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(dst, mode|0o700)
	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.Symlink(h.Linkname, dst)
	case tar.TypeReg:
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return writeNew(dst, r, mode)
	}
	return fmt.Errorf("export entry %q: unsupported type %q", name, string(h.Typeflag))
}

// writeNew creates p, which must not exist, with r's contents.
func writeNew(p string, r io.Reader, mode fs.FileMode) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// MoverFor is the ImageMover for an isolation on this machine and the engine
// it uses here, or an error saying why there is none.
func MoverFor(isolation string) (ImageMover, string, error) {
	return MoverForEngine(isolation, DefaultEngine(isolation))
}

// MoverForEngine is the ImageMover for isolation on engine: an island for
// another machine exports with that machine's engine (ADR 0011).
func MoverForEngine(isolation, engine string) (ImageMover, string, error) {
	b, ok := registry[isolation+"/"+engine]
	if !ok {
		return nil, engine, fmt.Errorf("isolation %q with engine %q isn't available in this build (have: %s)", isolation, engine, strings.Join(Engines(), ", "))
	}
	mv, ok := b.(ImageMover)
	if !ok {
		return nil, engine, fmt.Errorf("isolation %q runs from no image, so there is nothing to export or import", isolation)
	}
	return mv, engine, nil
}
