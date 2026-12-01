package island

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// A session's stdout is its command's alone: a tool that pipes it (PI's
// JSONL event stream, say) must not find island's own lines in it. The
// claim is what run and shell call first, and its up says what it made and
// removed; all of that goes to stderr.
func TestClaimWritesNothingToStdout(t *testing.T) {
	w := newFakeWorld(t)
	w.put("island-t-fwd-gone", "forwarder", "running", time.Now(), nil)
	var c *Claim
	out, errs := captureStdio(t, func() {
		var err error
		if c, err = w.sb.ClaimForwarders("island-t-1"); err != nil {
			t.Error(err)
		}
	})
	if c != nil {
		c.End()
	}
	if out != "" {
		t.Errorf("the claim wrote to stdout:\n%s", out)
	}
	for _, want := range []string{"  route  model:80 -> 203.0.113.7:80\n", "  removed stale forwarder island-t-fwd-gone\n"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
}
