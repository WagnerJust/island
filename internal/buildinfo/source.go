package buildinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"

	root "github.com/WagnerJust/island"
)

// Source is a digest of everything the binary was built from: its Go
// source, the templates and the skill. Two builds with the same Source run
// the same code whatever platform each was built for, and whether or not
// their trees were clean. That is what the version string can't say: two
// builds of the same commit with different uncommitted changes both report
// "<commit>.dirty".
//
// It is computed from files embedded in the binary (root.SourceFS), not
// stamped by the build, so `go install` and a cross-compiled `go build`
// carry it too.
func Source() string {
	sourceOnce.Do(func() {
		files, err := collect(root.SourceFS, root.TemplatesFS)
		if err == nil {
			files["skill/SKILL.md"] = []byte(root.SkillMD)
			sourceDigest, err = digest(files)
		}
		sourceErr = err
	})
	if sourceErr != nil {
		return ""
	}
	return sourceDigest
}

var (
	sourceOnce   sync.Once
	sourceDigest string
	sourceErr    error
)

// collect reads every file in trees, by path, leaving out _test.go files:
// tests aren't part of what runs, so a change to one alone doesn't make two
// builds different.
func collect(trees ...fs.FS) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, t := range trees {
		err := fs.WalkDir(t, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := fs.ReadFile(t, p)
			files[p] = b
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// digest is the sha256 of a manifest with one "<sha256>  <path>" line per
// file, sorted by path: the format sha256sum prints.
func digest(files map[string][]byte) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("no source embedded")
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		sum := sha256.Sum256(files[p])
		fmt.Fprintf(h, "%s  %s\n", hex.EncodeToString(sum[:]), p)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// ShortSource abbreviates a Source digest for display.
func ShortSource(s string) string {
	s = strings.TrimPrefix(s, "sha256:")
	if len(s) > 16 {
		return s[:16]
	}
	return s
}
