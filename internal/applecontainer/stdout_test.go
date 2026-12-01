package applecontainer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdio runs f with os.Stdout and os.Stderr pointed at files, and
// returns what each got.
func captureStdio(t *testing.T, f func()) (stdout, stderr string) {
	t.Helper()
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
		f()
	}()
	out.Close()
	errf.Close()
	o, _ := os.ReadFile(out.Name())
	e, _ := os.ReadFile(errf.Name())
	return string(o), string(e)
}

// A session's stdout is its command's alone (island.TestClaimWritesNothingToStdout
// for docker): the claim run and shell make first, and the up in it, say
// what they made and removed on stderr.
func TestClaimWritesNothingToStdout(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	w.f.put(fakeC{ID: "island-aplt-fwd-gone", State: "running", Addr: "10.9.9.8",
		Labels: map[string]string{"island": "aplt", "island.role": "forwarder", labelState: s.StateLabel()}})
	var c *claimed
	out, errs := captureStdio(t, func() {
		var err error
		if c, err = claim(s, "me"); err != nil {
			t.Error(err)
		}
	})
	if c != nil {
		c.end()
	}
	if out != "" {
		t.Errorf("the claim wrote to stdout:\n%s", out)
	}
	for _, want := range []string{"  route  203.0.113.7:80 -> ", "  removed stale forwarder island-aplt-fwd-gone\n"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
}
