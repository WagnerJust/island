package seatbelt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// up and down say what they do on stderr, as every engine's do: stdout is
// for reports, and a session's for its command alone.
func TestUpDownWriteNothingToStdout(t *testing.T) {
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	errf, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = out, errf
	func() {
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
		backend{}.Up(nil)
		backend{}.Down(nil)
	}()
	out.Close()
	errf.Close()
	if b, _ := os.ReadFile(out.Name()); len(b) > 0 {
		t.Errorf("up and down wrote to stdout:\n%s", b)
	}
	if b, _ := os.ReadFile(errf.Name()); !strings.Contains(string(b), "nothing to bring up") || !strings.Contains(string(b), "nothing to take down") {
		t.Errorf("stderr lacks up's and down's notes:\n%s", b)
	}
}
