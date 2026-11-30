package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestParseFlags(t *testing.T) {
	f, err := parseFlags([]string{"demo", "--as", "box", "--no-cache", "--isolation=vm", "--", "--isolation", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if f.as != "box" || f.isolation != "vm" {
		t.Errorf("flags: %+v", f)
	}
	if !reflect.DeepEqual(f.pos, []string{"demo", "--no-cache"}) || !reflect.DeepEqual(f.extra, []string{"--isolation", "x"}) {
		t.Errorf("pos %q extra %q", f.pos, f.extra)
	}
	for _, bad := range [][]string{{"x", "--isolation"}, {"x", "--as="}} {
		if _, err := parseFlags(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestInstallSource(t *testing.T) {
	d := filepath.Join(t.TempDir(), "My-Box")
	os.MkdirAll(d, 0o755)
	if _, _, _, err := installSource(flags{pos: []string{d}}); err == nil {
		t.Error("dir without island.json: want error")
	}
	os.WriteFile(filepath.Join(d, island.ConfigFile), []byte(`{}`), 0o644)
	src, name, isDir, err := installSource(flags{pos: []string{d}})
	if err != nil || !isDir || src != d || name != "my-box" {
		t.Errorf("dir: %s %s %v %v", src, name, isDir, err)
	}
	if _, name, isDir, _ := installSource(flags{pos: []string{"pi"}, as: "pi2"}); isDir || name != "pi2" {
		t.Errorf("template --as: %s %v", name, isDir)
	}
	if _, _, _, err := installSource(flags{pos: []string{"pi"}, as: "Bad Name"}); err == nil {
		t.Error("bad --as: want error")
	}
}
