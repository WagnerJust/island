package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

// capture runs f with stdout redirected and returns what it printed.
func capture(t *testing.T, f func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	ferr := f()
	os.Stdout = old
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b), ferr
}

func TestResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_ISOLATION", "")
	os.MkdirAll(filepath.Join(home, "box"), 0o755)
	os.WriteFile(filepath.Join(home, "box", "island.json"), []byte(`{"command":["x"]}`), 0o644)

	out, err := capture(t, func() error { return run([]string{"resolve", "box"}) })
	if err != nil || strings.TrimSpace(out) != "isolation=vm engine="+island.DefaultEngine("vm")+" (from the built-in default)" {
		t.Errorf("resolve: %q %v", out, err)
	}
	if _, err := capture(t, func() error { return run([]string{"resolve", "box", "--isolation", "seatbelt"}) }); err == nil ||
		!strings.Contains(err.Error(), "supports container, vm") {
		t.Errorf("seatbelt on a default definition: %v", err)
	}
	if err := run([]string{"build", "box", "--as", "x"}); err == nil || !strings.Contains(err.Error(), "--as") {
		t.Errorf("--as outside install: %v", err)
	}
}
