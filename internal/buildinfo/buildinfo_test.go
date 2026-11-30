package buildinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestDigestIsTheShasumManifest(t *testing.T) {
	files := map[string][]byte{"b/x.go": []byte("package x\n"), "a.go": []byte("package a\n")}
	got, err := digest(files)
	if err != nil {
		t.Fatal(err)
	}
	line := func(p string) string {
		s := sha256.Sum256(files[p])
		return hex.EncodeToString(s[:]) + "  " + p + "\n"
	}
	m := sha256.Sum256([]byte(line("a.go") + line("b/x.go")))
	if want := "sha256:" + hex.EncodeToString(m[:]); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	files["b/x.go"] = []byte("package x // changed\n")
	if again, _ := digest(files); again == got {
		t.Error("a changed file didn't change the digest")
	}
	if _, err := digest(nil); err == nil {
		t.Error("no files: want an error, not a digest everything matches")
	}
}

func TestCollectSkipsTests(t *testing.T) {
	files, err := collect(fstest.MapFS{
		"internal/x/x.go":      {Data: []byte("x")},
		"internal/x/x_test.go": {Data: []byte("t")},
	}, fstest.MapFS{"templates/base/.dockerignore": {Data: []byte("d")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["internal/x/x_test.go"] != nil || files["templates/base/.dockerignore"] == nil {
		t.Errorf("collected %v", files)
	}
}

// Source must be a function of the source tree alone: the same digest as the
// files on disk give, with nothing from the build (GOOS, GOARCH, the
// toolchain) in it. If it took anything else in, the same tree built for
// the Mac and for linux would compare different.
func TestSourceIsTheTreeOnDisk(t *testing.T) {
	repo := filepath.Join("..", "..")
	disk := os.DirFS(repo)
	var paths []string
	for _, pat := range []string{"go.mod", "*.go", "cmd/*/*.go", "internal/*/*.go", "internal/*/*/*.go"} {
		m, err := fs.Glob(disk, pat)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	files := map[string][]byte{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		b, err := fs.ReadFile(disk, p)
		if err != nil {
			t.Fatal(err)
		}
		files[p] = b
	}
	err := fs.WalkDir(disk, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files[p], err = fs.ReadFile(disk, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if files["skill/SKILL.md"], err = fs.ReadFile(disk, "skill/SKILL.md"); err != nil {
		t.Fatal(err)
	}
	want, err := digest(files)
	if err != nil {
		t.Fatal(err)
	}
	if got := Source(); got != want {
		t.Errorf("Source() = %s, the tree on disk gives %s", got, want)
	}
	t.Logf("Source() = %s", want)
	if Get().Source != want {
		t.Error("Get() doesn't carry Source")
	}
}

func TestLongShowsSource(t *testing.T) {
	l := Info{Version: "1.0.0", Source: "sha256:0123456789abcdef0123"}.Long()
	if !strings.Contains(l, "  source  0123456789abcdef\n") {
		t.Errorf("long form: %s", l)
	}
}
