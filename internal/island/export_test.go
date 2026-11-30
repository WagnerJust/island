package island

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "island.json"), `{"command":["x"]}`)
	write(t, filepath.Join(src, "agent", "models.json"), `{}`)
	os.Chmod(filepath.Join(src, "agent", "models.json"), 0o600)
	os.Symlink("/somewhere/else", filepath.Join(src, "agent", "extensions"))
	images := filepath.Join(t.TempDir(), "images.tar")
	write(t, images, "image bytes")

	want := Manifest{Format: ExportFormat, Name: "box", Isolation: "vm", Engine: "docker", Arch: "arm64",
		UID: 1000, GID: 100, Home: "/home/u", Dir: "/home/u/.config/island/box", Images: []string{"island-box"}}
	var b bytes.Buffer
	if err := WriteExport(&b, want, src, images); err != nil {
		t.Fatal(err)
	}
	whole := b.Bytes()

	out := t.TempDir()
	dst, loaded := filepath.Join(out, "box"), filepath.Join(out, "images.tar")
	got, err := ReadExport(bytes.NewReader(whole), func(m Manifest) (string, string, error) { return dst, loaded, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "box" || got.GID != 100 || got.Dir != want.Dir {
		t.Errorf("manifest: %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "island.json")); string(b) != `{"command":["x"]}` {
		t.Errorf("island.json: %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dst, "agent", "models.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("a file's mode should survive: %v %v", fi, err)
	}
	if l, err := os.Readlink(filepath.Join(dst, "agent", "extensions")); err != nil || l != "/somewhere/else" {
		t.Errorf("a link should stay a link: %q %v", l, err)
	}
	if b, _ := os.ReadFile(loaded); string(b) != "image bytes" {
		t.Errorf("images: %q", b)
	}

	// Refused by accept: nothing is written.
	none := filepath.Join(out, "none")
	if _, err := ReadExport(bytes.NewReader(whole), func(Manifest) (string, string, error) { return none, loaded + "2", errors.New("no") }); err == nil {
		t.Error("accept's error should stop the import")
	}
	// Images only: the directory is left out.
	if _, err := ReadExport(bytes.NewReader(whole), func(Manifest) (string, string, error) { return "", filepath.Join(out, "only.tar"), nil }); err != nil {
		t.Error(err)
	}
	// Cut short: no island directory appears.
	if _, err := ReadExport(bytes.NewReader(whole[:len(whole)/2]), func(Manifest) (string, string, error) {
		return none, filepath.Join(out, "cut.tar"), nil
	}); err == nil {
		t.Error("a truncated export should fail")
	}
	if _, err := os.Lstat(none); err == nil {
		t.Error("a failed import left an island directory behind")
	}
	if left, _ := filepath.Glob(filepath.Join(out, ".none.importing-*")); len(left) > 0 {
		t.Errorf("a failed import left its staging directory: %v", left)
	}
	if _, err := ReadExport(strings.NewReader("not gzip"), nil); err == nil {
		t.Error("garbage should fail")
	}
}

// An export is a file from another machine: no entry may land outside the
// island directory, by its name or through a link an earlier entry made.
func TestImportStaysInsideTheDirectory(t *testing.T) {
	mk := func(entries ...tar.Header) []byte {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		tw := tar.NewWriter(gz)
		m := []byte(`{"format":1,"name":"box"}`)
		tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(m)), Typeflag: tar.TypeReg})
		tw.Write(m)
		for _, h := range entries {
			h := h
			if h.Typeflag == tar.TypeReg {
				h.Size = 1
			}
			tw.WriteHeader(&h)
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte("x"))
			}
		}
		tw.Close()
		gz.Close()
		return b.Bytes()
	}
	outside := t.TempDir()
	for name, entries := range map[string][]tar.Header{
		"dot dot":        {{Name: "dir/../../escaped", Typeflag: tar.TypeReg, Mode: 0o644}},
		"absolute":       {{Name: "dir//etc/escaped", Typeflag: tar.TypeReg, Mode: 0o644}, {Name: "/etc/escaped", Typeflag: tar.TypeReg}},
		"through a link": {{Name: "dir/out", Typeflag: tar.TypeSymlink, Linkname: outside}, {Name: "dir/out/escaped", Typeflag: tar.TypeReg, Mode: 0o644}},
		"unknown entry":  {{Name: "other", Typeflag: tar.TypeReg, Mode: 0o644}},
		"device":         {{Name: "dir/dev", Typeflag: tar.TypeChar}},
	} {
		root := t.TempDir()
		_, err := ReadExport(bytes.NewReader(mk(entries...)), func(Manifest) (string, string, error) {
			return filepath.Join(root, "box"), filepath.Join(root, "images.tar"), nil
		})
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
		if _, err := os.Lstat(filepath.Join(outside, "escaped")); err == nil {
			t.Errorf("%s: wrote outside the island directory", name)
		}
		if _, err := os.Lstat(filepath.Join(root, "box")); err == nil {
			t.Errorf("%s: left an island directory", name)
		}
	}
}

func TestManifestFits(t *testing.T) {
	here := Machine{Arch: "amd64", UID: 1000, GID: 1000, Home: "/home/u", Dir: "/home/u/.config/island/box"}
	m := Manifest{Format: ExportFormat, Arch: "amd64", UID: 1000, GID: 1000, Home: "/home/u", Dir: here.Dir}
	if err := m.Fits(here); err != nil {
		t.Error(err)
	}
	for what, change := range map[string]func(*Manifest){
		"architecture arm64 (here: amd64)": func(m *Manifest) { m.Arch = "arm64" },
		"uid 501 (here: 1000)":             func(m *Manifest) { m.UID = 501 },
		"gid 100 (here: 1000)":             func(m *Manifest) { m.GID = 100 },
		"home /Users/u (here: /home/u)":    func(m *Manifest) { m.Home = "/Users/u" },
		"island directory /srv/box":        func(m *Manifest) { m.Dir = "/srv/box" },
		"export format 3":                  func(m *Manifest) { m.Format = 3 },
		"export format 0":                  func(m *Manifest) { m.Format = 0 },
	} {
		c := m
		change(&c)
		if err := c.Fits(here); err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestForwarderRef(t *testing.T) {
	if !strings.HasPrefix(ForwarderTag, "island-forwarder:") || len(ForwarderTag) != len("island-forwarder:")+16 || strings.Contains(ForwarderTag, "@") {
		t.Fatalf("tag %q", ForwarderTag)
	}
	type store map[string]bool
	run := func(s store, canPull, canTag bool) (string, int) {
		pulls := 0
		ref := ForwarderRef(
			func(r string) bool { return s[r] },
			func(r string) error {
				pulls++
				if !canPull {
					return errors.New("offline")
				}
				s[r] = true
				return nil
			},
			func(src, dst string) error {
				if !canTag || !s[src] {
					return errors.New("no")
				}
				s[dst] = true
				return nil
			})
		return ref, pulls
	}
	// Imported, offline: the tag is there, and nothing is pulled.
	if ref, pulls := run(store{ForwarderTag: true}, false, false); ref != ForwarderTag || pulls != 0 {
		t.Errorf("tag present: %s, %d pulls", ref, pulls)
	}
	// A machine from before the tag: the pinned image is there; tag it.
	if ref, pulls := run(store{ForwarderImage: true}, false, true); ref != ForwarderTag || pulls != 0 {
		t.Errorf("pinned present: %s, %d pulls", ref, pulls)
	}
	// Fresh machine, online.
	if ref, pulls := run(store{}, true, true); ref != ForwarderTag || pulls != 1 {
		t.Errorf("fresh: %s, %d pulls", ref, pulls)
	}
	// Tagging fails: exactly what ran before the tag existed.
	if ref, _ := run(store{ForwarderImage: true}, true, false); ref != ForwarderImage {
		t.Errorf("no tag: %s", ref)
	}
	if ref, _ := run(store{}, false, true); ref != ForwarderImage {
		t.Errorf("offline and empty: %s", ref)
	}
}
