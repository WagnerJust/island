package island

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A child that has exited and not been reaped is a zombie: kill(pid, 0)
// still succeeds for it, and alive must say no anyway.
func TestAliveZombie(t *testing.T) {
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	pid := c.Process.Pid
	end := time.Now().Add(5 * time.Second)
	for alive(pid) {
		if time.Now().After(end) {
			t.Fatalf("alive(%d) stayed true for an exited child", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Not reaped yet, so this was a zombie and not a vanished pid.
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the child was reaped under the test: %v", err)
	}
}

func TestAliveRunning(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	for i := 0; i < 5; i++ {
		if !alive(c.Process.Pid) {
			t.Fatal("alive says no for a running child")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !alive(os.Getpid()) {
		t.Fatal("alive says no for this process")
	}
}

func TestProcState(t *testing.T) {
	for stat, want := range map[string]byte{
		"123 (island) Z 1 2 3":  'Z',
		"123 (island) S 1 2 3":  'S',
		"123 (a) Z (b) R 1 2 3": 'R', // a comm with ") Z (" in it
		"123 (we ird)) X 1":     'X',
		"123 (island)":          0,
		"123 island":            0,
		"123 (island)Z":         0,
	} {
		if got := procState(stat); got != want {
			t.Errorf("procState(%q) = %q, want %q", stat, got, want)
		}
	}
}

// A refresher keeps a terminal or a file as stderr, and never a pipe.
func TestRefresherStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if got := refresherStderr(w); got != nil {
		t.Errorf("a pipe was kept as the refresher's stderr")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := refresherStderr(f); got != f {
		t.Errorf("a file wasn't kept as the refresher's stderr")
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if got := refresherStderr(null); got != nil {
		t.Errorf("/dev/null, a char device but no terminal, was kept")
	}
	if got := refresherStderr(nil); got != nil {
		t.Errorf("no stderr became %v", got)
	}
}

// captured runs a helper the way out=$(island ... 2>&1) does: stdout and
// stderr are one pipe, read to EOF before the helper is reaped. Until
// then the helper is a zombie, so anything that holds the pipe while
// waiting for it to die waits forever.
func (w *fakeWorld) captured(mode string, env ...string) string {
	w.t.Helper()
	r, wr, err := os.Pipe()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Dir = w.proj
	cmd.Env = append(append(append(os.Environ(), w.env...), "ISLAND_TEST_HELPER="+mode), env...)
	cmd.Stdout, cmd.Stderr = wr, wr
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	wr.Close()
	w.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait(); r.Close() })
	got := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); got <- b }()
	select {
	case b := <-got:
		cmd.Wait()
		return string(b)
	case <-time.After(15 * time.Second):
		w.t.Fatalf("%s under a capturing parent: no EOF on its output after 15 s", mode)
		return ""
	}
}

// A check under out=$(island check x 2>&1) returns, and still reaps.
func TestCheckUnderCapturingParent(t *testing.T) {
	w := newFakeWorld(t)
	out := w.captured("check", "ISLAND_TEST_POLL=100ms")
	if !strings.Contains(out, "check returned: <nil>") {
		t.Errorf("check said %q", out)
	}
	if !w.waitFwds(0, 5*time.Second) {
		t.Errorf("forwarders left after the check: %v", fakeForwarders())
	}
}

// A session under a capturing parent returns once it is over.
func TestSessionUnderCapturingParent(t *testing.T) {
	w := newFakeWorld(t)
	out := w.captured("exec", "FAKE_SESSION_SECS=300ms", "ISLAND_TEST_POLL=100ms")
	if l := w.logLines("SESSION-END"); len(l) != 1 {
		t.Errorf("the session didn't run: %v; it said %q", l, out)
	}
	if !w.waitFwds(0, 5*time.Second) {
		t.Errorf("forwarders left after the session: %v", fakeForwarders())
	}
}
