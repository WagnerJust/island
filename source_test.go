package island

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Every file the build reads under cmd and internal must be in SourceFS, or
// a change to it wouldn't change the source digest and two different builds
// would compare equal.
func TestSourceFSCoversTheTree(t *testing.T) {
	want := []string{"go.mod"}
	top, _ := filepath.Glob("*.go")
	want = append(want, top...)
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Generated per architecture from internal/httpfwd/fwd, whose
			// source is covered.
			if d.IsDir() && p == filepath.Join("internal", "httpfwd", "fwdbin") {
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			// A file the build reads. Not the binary a `go build` run in
			// cmd/island leaves there, which nothing embeds.
			if !d.IsDir() && p != filepath.Join("cmd", "island", "island") {
				want = append(want, filepath.ToSlash(p))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range want {
		if _, err := fs.Stat(SourceFS, p); err != nil {
			t.Errorf("%s is not in SourceFS: add a pattern for it in source.go", p)
		}
	}
}
