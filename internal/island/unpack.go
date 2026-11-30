package island

// Unpacking what `island add` brings in: telling an archive from a binary,
// a binary's architecture, and taking archives apart without letting one
// write outside the directory it is unpacked into.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Arches are the architectures a tool can be pinned for, as Go names them;
// "any" is for scripts and other files that run anywhere.
var Arches = []string{"amd64", "arm64"}

// kind says how to open a file by its name: an archive format, a single
// gzipped file, or "raw" (the file itself).
func kind(name string) string {
	n := strings.ToLower(name)
	for _, k := range []struct{ suffix, kind string }{
		{".tar.gz", "tgz"}, {".tgz", "tgz"},
		{".tar.bz2", "tbz"}, {".tbz2", "tbz"}, {".tbz", "tbz"},
		{".tar.xz", "txz"}, {".txz", "txz"},
		{".tar.zst", "tzst"}, {".tzst", "tzst"},
		{".tar", "tar"}, {".zip", "zip"}, {".gz", "gz"},
	} {
		if strings.HasSuffix(n, k.suffix) {
			return k.kind
		}
	}
	return "raw"
}

func isArchive(k string) bool { return k != "raw" && k != "gz" }

// elfArch is a file's architecture if it is an ELF binary, else "".
func elfArch(path string) string {
	f, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	switch f.Machine {
	case elf.EM_X86_64:
		return "amd64"
	case elf.EM_AARCH64:
		return "arm64"
	}
	return "other"
}

// isScript is true for a file that starts with #!.
func isScript(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 2)
	n, _ := io.ReadFull(f, b)
	return n == 2 && b[0] == '#' && b[1] == '!'
}

// fileArch is what a single file runs on: an ELF binary's architecture, "any"
// for a script, "" for anything else.
func fileArch(path string) string {
	if a := elfArch(path); a != "" {
		return a
	}
	if isScript(path) {
		return "any"
	}
	return ""
}

// safeRel cleans rel, a path inside an archive or tree, and reports whether
// it stays inside: not absolute, no "..".
func safeRel(rel string) (string, bool) {
	rel = filepath.FromSlash(strings.TrimPrefix(rel, "./"))
	if rel == "" || filepath.IsAbs(rel) {
		return "", false
	}
	c := filepath.Clean(rel)
	if c == "." || c == ".." || strings.HasPrefix(c, ".."+string(filepath.Separator)) {
		return "", false
	}
	return c, true
}

// safeLink reports whether a symlink at rel (inside the root) pointing at
// target stays inside the root. Only relative targets are kept.
func safeLink(rel, target string) bool {
	if filepath.IsAbs(target) {
		return false
	}
	_, ok := safeRel(filepath.Join(filepath.Dir(rel), target))
	return ok
}

// extract unpacks archive src (of kind k) into dst. Regular files and
// directories come out; a symlink only if it is relative and stays inside
// dst; hard links, devices and anything with an absolute or ".." path never.
func extract(src, k, dst string) error {
	switch k {
	case "zip":
		return extractZip(src, dst)
	case "tgz", "tbz", "tar":
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		var r io.Reader = f
		switch k {
		case "tgz":
			gz, err := gzip.NewReader(f)
			if err != nil {
				return err
			}
			defer gz.Close()
			r = gz
		case "tbz":
			r = bzip2.NewReader(f)
		}
		return extractTar(tar.NewReader(r), dst)
	case "txz", "tzst":
		// No xz or zstd in the standard library. The host's xz or zstd only
		// decompresses, into the same extractor as everything else. Without
		// them (macOS has no xz), the host's tar unpacks into a scratch
		// directory, copied from there through os.Root; bsdtar refuses to
		// extract through a symlink, which is what the copy can't catch.
		dec := map[string]string{"txz": "xz", "tzst": "zstd"}[k]
		if path, err := exec.LookPath(dec); err == nil {
			var stderr bytes.Buffer
			c := exec.Command(path, "-dc", src)
			c.Stderr = &stderr
			out, err := c.StdoutPipe()
			if err != nil {
				return err
			}
			if err := c.Start(); err != nil {
				return err
			}
			xerr := extractTar(tar.NewReader(out), dst)
			io.Copy(io.Discard, out)
			if err := c.Wait(); err != nil {
				return fmt.Errorf("%s -dc %s: %v: %s", dec, filepath.Base(src), err, strings.TrimSpace(stderr.String()))
			}
			return xerr
		}
		tmp, err := os.MkdirTemp("", "island-unpack-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		var stderr bytes.Buffer
		c := exec.Command("tar", "-xf", src, "-C", tmp)
		c.Stderr = &stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("tar -xf %s: %v: %s", filepath.Base(src), err, strings.TrimSpace(stderr.String()))
		}
		return copyTree(tmp, dst)
	}
	return fmt.Errorf("%s isn't an archive", filepath.Base(src))
}

// Untrusted trees are written through an os.Root: every path under it
// resolves inside it, through however many symlinks, or fails. A check on
// each link's text alone isn't enough: m/n/p -> q/../../../x reads as x, but
// if q is itself a link two levels down, p leads outside, and a file written
// "inside" p lands there.

// openRoot makes dir and opens it as an os.Root.
func openRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// rootWrite writes r to rel under root, making parents, never through a
// symlink left at rel, with mode perm (at least owner-readable).
func rootWrite(root *os.Root, rel string, r io.Reader, perm fs.FileMode) error {
	if d := filepath.Dir(rel); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	root.Remove(rel)
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_EXCL, perm|0o400)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// rootSymlink makes a symlink at rel under root if its target is relative
// and, read as text, stays inside; os.Root confines anything that follows it.
func rootSymlink(root *os.Root, rel, target string) error {
	if !safeLink(rel, target) {
		return nil
	}
	if d := filepath.Dir(rel); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	root.Remove(rel)
	return root.Symlink(target, rel)
}

func extractTar(tr *tar.Reader, dst string) error {
	root, err := openRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := safeRel(h.Name)
		if !ok {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(rel, 0o755)
		case tar.TypeReg:
			err = rootWrite(root, rel, tr, fs.FileMode(h.Mode)&0o777)
		case tar.TypeSymlink:
			err = rootSymlink(root, rel, h.Linkname)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
	}
}

func extractZip(src, dst string) error {
	z, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer z.Close()
	root, err := openRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range z.File {
		rel, ok := safeRel(f.Name)
		if !ok {
			continue
		}
		m := f.Mode()
		switch {
		case m.IsDir():
			err = root.MkdirAll(rel, 0o755)
		case m.IsRegular():
			var r io.ReadCloser
			if r, err = f.Open(); err == nil {
				err = rootWrite(root, rel, r, m.Perm())
				r.Close()
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// writeFile writes r to p, a path this package itself composed (not one from an
// archive), making parents, with mode perm (at least owner-readable).
func writeFile(p string, r io.Reader, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	os.Remove(p) // never write through a symlink left there
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_EXCL, perm|0o400)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// copyTree copies directory src into dst with extract's rules: regular files
// and directories, relative symlinks that stay inside, no .git.
func copyTree(src, dst string) error {
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer from.Close()
	return copyRoot(from, dst)
}

// copyRoot copies what from holds into dst. Reads go through from and writes
// through a root at dst, so a symlink in either can't lead outside.
func copyRoot(from *os.Root, dst string) error {
	to, err := openRoot(dst)
	if err != nil {
		return err
	}
	defer to.Close()
	return fs.WalkDir(from.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel := filepath.FromSlash(name)
		switch t := d.Type(); {
		case d.IsDir():
			return to.MkdirAll(rel, 0o755)
		case t.IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			f, err := from.Open(rel)
			if err != nil {
				return err
			}
			err = rootWrite(to, rel, f, info.Mode().Perm())
			f.Close() // not deferred: a big tree would run out of descriptors
			return err
		case t&fs.ModeSymlink != 0:
			target, err := from.Readlink(rel)
			if err != nil {
				return nil
			}
			return rootSymlink(to, rel, target)
		}
		return nil
	})
}

// unpackTree puts src (a directory, an archive, or a single file) at dst as a
// tree. An archive holding one top-level directory is unwrapped, as release
// tarballs usually are (tool-1.2/bin/tool lands as bin/tool). subdir, if
// set, takes only that part of it.
func unpackTree(src, k, dst, subdir string) error {
	tmp, err := os.MkdirTemp("", "island-tree-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	top := tmp
	switch {
	case k == "dir":
		top = src
	case isArchive(k):
		if err := extract(src, k, tmp); err != nil {
			return err
		}
		if es, _ := os.ReadDir(tmp); len(es) == 1 && es[0].IsDir() {
			top = filepath.Join(tmp, es[0].Name())
		}
	default:
		return fmt.Errorf("a package needs a directory or an archive, not a single file")
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return err
	}
	defer root.Close()
	if subdir != "" {
		rel, ok := safeRel(subdir)
		if !ok {
			return fmt.Errorf("subdir %q leaves the package", subdir)
		}
		// Opened through the root: a subdir reached by symlinks that lead
		// outside fails here, instead of copying what's out there.
		sub, err := root.OpenRoot(rel)
		if err != nil {
			return fmt.Errorf("the package has no directory %s inside it", subdir)
		}
		defer sub.Close()
		root = sub
	}
	return copyRoot(root, dst)
}

// A bin is one executable taken from a download or a file.
type bin struct {
	name, path string
}

// pickBins finds the executables in src (kind k) that run on arch, into a
// scratch directory the caller removes. A raw or gzipped file is one
// executable, installed as name. In an archive, every ELF binary for arch
// and every executable script counts, unless want names the ones to take.
// Shared libraries (*.so*) never do. label names src in errors (a cached
// download's own name is its hash).
func pickBins(src, label, k, arch, name string, want []string) (bins []bin, scratch string, err error) {
	scratch, err = os.MkdirTemp("", "island-bins-")
	if err != nil {
		return nil, "", err
	}
	runs := func(p string) (bool, string) {
		a := fileArch(p)
		return a == arch || a == "any", a
	}
	switch {
	case !isArchive(k):
		p := src
		if k == "gz" {
			p = filepath.Join(scratch, name)
			if err := gunzip(src, p); err != nil {
				return nil, scratch, err
			}
		}
		ok, a := runs(p)
		if !ok {
			if a == "" {
				return nil, scratch, fmt.Errorf("%s is neither an ELF binary nor a #! script", label)
			}
			return nil, scratch, fmt.Errorf("%s is built for %s, not %s", label, a, arch)
		}
		return []bin{{name, p}}, scratch, nil
	}
	if err := extract(src, k, scratch); err != nil {
		return nil, scratch, err
	}
	found := map[string]string{}
	var other []string
	err = filepath.WalkDir(scratch, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		n := d.Name()
		if strings.Contains(n, ".so") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		a := elfArch(p)
		switch {
		case a == arch:
		case a == "" && info.Mode()&0o111 != 0 && isScript(p):
		case a != "":
			other = append(other, n+" ("+a+")")
			return nil
		default:
			return nil
		}
		if prev, dup := found[n]; dup && prev != p {
			return fmt.Errorf("%s holds two executables named %s", label, n)
		}
		found[n] = p
		return nil
	})
	if err != nil {
		return nil, scratch, err
	}
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(want) > 0 {
		var picked []bin
		for _, w := range want {
			p, ok := found[w]
			if !ok {
				return nil, scratch, fmt.Errorf("%s has no %s executable named %s (it has: %s)", label, arch, w, orNone(names))
			}
			picked = append(picked, bin{w, p})
		}
		return picked, scratch, nil
	}
	if len(names) == 0 {
		if len(other) > 0 {
			return nil, scratch, fmt.Errorf("%s has no %s executables, only %s", label, arch, strings.Join(other, ", "))
		}
		return nil, scratch, fmt.Errorf("%s has no executables in it", label)
	}
	for _, n := range names {
		bins = append(bins, bin{n, found[n]})
	}
	return bins, scratch, nil
}

func orNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

func gunzip(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	return writeFile(dst, gz, 0o755)
}

// treeArch is the one architecture every ELF binary in a tree is built for,
// or "any" when it has none, or more than one.
func treeArch(dir string) string {
	seen := map[string]bool{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if a := elfArch(p); a == "amd64" || a == "arm64" {
				seen[a] = true
			}
		}
		return nil
	})
	if len(seen) == 1 {
		for a := range seen {
			return a
		}
	}
	return "any"
}
