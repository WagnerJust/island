package island_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/island"
)

func writeDef(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, island.ConfigFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMountModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, d := range []string{"none", "ro", "rw", "both", "upper", "ov"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	dir := filepath.Join(t.TempDir(), "modes")
	writeDef(t, dir, `{"command":["sh"],"mounts":[
		{"src":"~/none"},
		{"src":"~/ro","ro":true},
		{"src":"~/rw","rw":true},
		{"src":"~/both","ro":false,"rw":true},
		{"src":"~/upper","RW":true},
		{"src":"~/ov"}
	]}`)
	s, err := island.LoadWith(dir, island.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := s.ResolveMounts()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"none": true, "ro": true, "rw": false, "both": false, "upper": false, "ov": true}
	if len(ms) != len(want) {
		t.Fatalf("got %d mounts, want %d", len(ms), len(want))
	}
	for _, m := range ms {
		if ro := want[filepath.Base(m.Src)]; m.RO != ro {
			t.Errorf("%s: RO = %v, want %v", m.Src, m.RO, ro)
		}
	}
}

func TestMountModeErrors(t *testing.T) {
	base := t.TempDir()
	bad := map[string]string{
		"both":       `{"src":"/x","ro":true,"rw":true}`,
		"rofalse":    `{"src":"/x","ro":false}`,
		"unknownkey": `{"src":"/x","writable":true}`,
		"rwstring":   `{"src":"/x","rw":"yes"}`,
	}
	for name, m := range bad {
		dir := filepath.Join(base, name)
		writeDef(t, dir, `{"command":["sh"],"mounts":[`+m+`]}`)
		if _, err := island.LoadWith(dir, island.LoadOptions{}); err == nil {
			t.Errorf("%s in mounts: want a load error", name)
		}
	}

	// A definition built in code bypasses the decoder; ResolveMounts still refuses.
	s := &island.Island{Dir: base, Config: island.Config{Mounts: []island.Mount{{Src: base, RO: true, RW: true}}}}
	if _, err := s.ResolveMounts(); err == nil {
		t.Error("ResolveMounts with ro and rw: want error")
	}
}

func TestPrintWriteScope(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	s := &island.Island{Dir: a, Config: island.Config{Cwd: "ro", Mounts: []island.Mount{{Src: a, RW: true}, {Src: b}}}}
	var out bytes.Buffer
	if err := island.PrintWriteScope(&out, s); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"working directory: read-only", "write  " + a + "\n", "1 read-only mount"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "write  "+b) {
		t.Errorf("a read-only mount listed as writable:\n%s", got)
	}

	s.Mounts, s.Cwd = []island.Mount{{Src: b}}, "rw"
	out.Reset()
	island.PrintWriteScope(&out, s)
	if !strings.Contains(out.String(), "working directory: read-write") || !strings.Contains(out.String(), "no mount is writable") {
		t.Errorf("got:\n%s", out.String())
	}
}

// TestTemplateMounts renders every built-in template and checks which of
// its mounts are writable. Only PI's own agent dir is: PI writes settings,
// sessions and trust there.
func TestTemplateMounts(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	writable := map[string][]string{"pi": {"agent"}, "pi-iot": {"agent"}}
	names, err := island.Templates(root.TemplatesFS)
	if err != nil || len(names) == 0 {
		t.Fatalf("templates: %v %v", names, err)
	}
	for _, n := range names {
		dir, err := island.New(root.TemplatesFS, "t-"+n, n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		s, err := island.LoadWith(dir, island.LoadOptions{})
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		var got []string
		for _, m := range s.Mounts {
			if m.Writable() {
				got = append(got, m.Src)
			}
		}
		if strings.Join(got, " ") != strings.Join(writable[n], " ") {
			t.Errorf("%s: writable mounts %v, want %v", n, got, writable[n])
		}
	}
}

func TestIsolationWarning(t *testing.T) {
	for iso, want := range map[string]string{"vm": "", "container": "kernel", "seatbelt": "Seatbelt"} {
		s := &island.Island{Config: island.Config{Isolation: iso}, IsolationFrom: "--isolation"}
		got := s.IsolationWarning()
		if want == "" {
			if got != "" {
				t.Errorf("vm: want no warning, got %q", got)
			}
			continue
		}
		if !strings.Contains(got, want) || !strings.Contains(got, "(from --isolation)") || strings.Contains(got, "\n") {
			t.Errorf("%s: got %q", iso, got)
		}
	}
}

func TestIsolationFrom(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "iso")
	writeDef(t, dir, `{"command":["sh"],"isolation":"vm"}`)
	t.Setenv("ISLAND_ISOLATION", "")
	s, err := island.LoadWith(dir, island.LoadOptions{Isolation: "container"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Isolation != "container" || s.IsolationFrom != "--isolation" {
		t.Errorf("got %s from %q", s.Isolation, s.IsolationFrom)
	}
	s, err = island.LoadWith(dir, island.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Isolation != "vm" || s.IsolationFrom != "island.json isolation" || s.IsolationWarning() != "" {
		t.Errorf("got %s from %q, warning %q", s.Isolation, s.IsolationFrom, s.IsolationWarning())
	}
}
