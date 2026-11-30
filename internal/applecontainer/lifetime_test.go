package applecontainer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Forwarder lifetime (ADR 0014), driven through the real claim, reap,
// session and refresher paths, each in its own process as in use, against
// the fake `container` in fake_test.go.

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == island.RefreshCommand {
		if err := island.RefreshMain(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	switch os.Getenv("APLT_MODE") {
	case "container":
		os.Exit(fakeContainer(os.Args[1:]))
	case "run", "reap":
		s, err := island.LoadWith("aplt", island.LoadOptions{Isolation: "vm"})
		if err == nil && os.Getenv("APLT_MODE") == "run" {
			err = run(s, []string{"true"}) // exits on its own once the session ran
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper:", err)
			os.Exit(2)
		}
		_, why := reapForwarders(s)
		fmt.Println(why)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const fwdName = "island-aplt-fwd-203-0-113-7"

type world struct {
	t       *testing.T
	helpers []*exec.Cmd
	f       fakeEngine
	env     []string
	proj    string
	defs    string
}

// newWorld makes an island aplt with one route, a fake container on PATH,
// and a scratch state dir, and points this process at them too.
func newWorld(t *testing.T) *world {
	if runtime.GOOS != "darwin" {
		t.Skip("isolation vm is Apple container only on macOS")
	}
	root := t.TempDir()
	w := &world{t: t, f: fakeEngine{filepath.Join(root, "fake")}, proj: filepath.Join(root, "proj"), defs: filepath.Join(root, "defs")}
	for _, d := range []string{w.f.dir, w.proj, filepath.Join(w.defs, "aplt"), filepath.Join(root, "bin")} {
		os.MkdirAll(d, 0o700)
	}
	os.WriteFile(filepath.Join(w.defs, "aplt", "island.json"),
		[]byte(`{"isolation":"vm","command":["true"],"routes":[{"host":"203.0.113.7","port":80}]}`), 0o600)
	os.WriteFile(filepath.Join(w.defs, "aplt", "Dockerfile"), []byte("FROM scratch\n"), 0o600)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "bin", "container"), []byte("#!/bin/sh\nAPLT_MODE=container exec \"$APLT_BIN\" \"$@\"\n"), 0o755)
	set := map[string]string{
		"PATH": filepath.Join(root, "bin") + ":/usr/bin:/bin", "ISLAND_HOME": w.defs,
		"XDG_STATE_HOME": filepath.Join(root, "state"), "APLT_STATE": w.f.dir, "APLT_BIN": exe, "APLT_INIT": initVersion(),
	}
	for k, v := range set {
		t.Setenv(k, v)
	}
	os.Unsetenv("ISLAND_ISOLATION")
	w.env = os.Environ()
	t.Cleanup(w.waitRefreshers)
	return w
}

func (w *world) island() *island.Island {
	s, err := island.LoadWith("aplt", island.LoadOptions{Isolation: "vm"})
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// helperOut is a helper's output, in a file: a pipe would be held open by
// the detached refresher, which inherits it, and Wait would wait for that.
type helperOut struct{ path string }

func (h helperOut) String() string { b, _ := os.ReadFile(h.path); return string(b) }

// start runs a helper (run or reap) with extra env, in its own process.
func (w *world) start(mode string, env ...string) (*exec.Cmd, helperOut) {
	exe, _ := os.Executable()
	cmd := exec.Command(exe)
	cmd.Dir = w.proj
	cmd.Env = append(append(append([]string{}, w.env...), "APLT_MODE="+mode), env...)
	out, err := os.CreateTemp(w.f.dir, "out-"+mode)
	if err != nil {
		w.t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.helpers = append(w.helpers, cmd)
	return cmd, helperOut{out.Name()}
}

func (w *world) helper(mode string, env ...string) string {
	cmd, out := w.start(mode, env...)
	if err := cmd.Wait(); err != nil {
		w.t.Fatalf("%s helper: %v\n%s", mode, err, out)
	}
	return out.String()
}

func (w *world) read(name string) string {
	b, _ := os.ReadFile(w.f.path(name))
	return string(b)
}

func (w *world) fwd() (fakeC, bool) { return w.f.get(fwdName) }

// waitFor polls cond until it holds or d passes.
func (w *world) waitFor(d time.Duration, what string, cond func() bool) {
	w.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	w.t.Fatalf("timed out waiting for %s\nevents:\n%scalls:\n%s", what, w.read("events"), w.read("calls"))
}

func (w *world) noBroken() {
	w.t.Helper()
	if strings.Contains(w.read("events"), "BROKEN") {
		w.t.Errorf("a session lost a forwarder it pinned:\n%s", w.read("events"))
	}
}

// creations counts the forwarder's `run -d`.
func (w *world) creations() int { return strings.Count(w.read("calls"), "run -d "+fwdName) }

// waitRefreshers waits for the detached refreshers of this world's
// island to end, so none outlives its temp dir. A test that failed early
// can leave them waiting for good (with the fake gone, InUse can't tell,
// so it says yes), and a helper or a fake client blocked: past the wait,
// all are killed, so a failing run leaves no processes behind.
func (w *world) waitRefreshers() {
	// Helpers first, so none starts a refresher after the wait; then free
	// a fake client blocked for a test that stopped early.
	w.killHelpers()
	os.WriteFile(w.f.path("unblock"), nil, 0o600)
	mark := island.RefreshCommand + " " + filepath.Join(w.defs, "aplt")
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		out, _ := exec.Command("ps", "-axo", "command").Output()
		if !strings.Contains(string(out), mark) {
			return
		}
	}
	exec.Command("pkill", "-f", mark).Run()
	w.t.Error("a refresher still ran; killed")
}

func (w *world) killHelpers() {
	for _, c := range w.helpers {
		if c.ProcessState == nil {
			c.Process.Kill()
			c.Wait()
		}
	}
	for _, l := range strings.Split(w.read("events"), "\n") {
		var id string
		var pid int
		if n, _ := fmt.Sscanf(l, "client %s %d", &id, &pid); n != 2 {
			continue
		}
		// Only while that pid is still a fake client of this test binary:
		// an ended one's pid may be anyone's by now.
		exe, _ := os.Executable()
		if cmd, err := exec.Command("ps", "-o", "command=", "-p", fmt.Sprint(pid)).Output(); err == nil && strings.HasPrefix(string(cmd), exe+" run ") {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func clientPid(events, prefix string) int {
	for _, l := range strings.Split(events, "\n") {
		var id string
		var pid int
		if n, _ := fmt.Sscanf(l, "client %s %d", &id, &pid); n == 2 && strings.HasPrefix(id, prefix) {
			return pid
		}
	}
	return 0
}

// A session makes its forwarder and its end removes it.
func TestSessionEndReaps(t *testing.T) {
	w := newWorld(t)
	w.helper("run", "APLT_RUNFOR=300ms")
	if _, ok := w.fwd(); ok {
		t.Errorf("forwarder left after the session ended\ncalls:\n%s", w.read("calls"))
	}
	if w.creations() != 1 || !strings.Contains(w.read("calls"), "rm "+fwdName) {
		t.Errorf("want one creation and one removal:\n%s", w.read("calls"))
	}
	if !strings.Contains(w.read("events"), "running island-aplt-") {
		t.Errorf("the session never ran:\n%s", w.read("events"))
	}
	w.noBroken()
}

// The first session's end, while a second runs, keeps the forwarder the
// second pins, unrecreated; the second's end removes it.
func TestOverlapKeepsForwarder(t *testing.T) {
	w := newWorld(t)
	a, aout := w.start("run", "APLT_RUNFOR=1500ms")
	w.waitFor(10*time.Second, "the first session to run", func() bool { return strings.Count(w.read("events"), "running ") == 1 })
	b, bout := w.start("run", "APLT_RUNFOR=3s")
	if err := a.Wait(); err != nil {
		t.Fatalf("first session: %v\n%s", err, aout)
	}
	if _, ok := w.fwd(); !ok {
		t.Fatalf("the first session's end removed the forwarder the second uses\n%s", w.read("calls"))
	}
	if err := b.Wait(); err != nil {
		t.Fatalf("second session: %v\n%s", err, bout)
	}
	if _, ok := w.fwd(); ok {
		t.Error("forwarder left after both ended")
	}
	if w.creations() != 1 {
		t.Errorf("forwarder made %d times, want once:\n%s", w.creations(), w.read("calls"))
	}
	w.noBroken()
}

// A reap that runs while a session starts, before its container is even
// listed, keeps the forwarders: the starter's use is held.
func TestStartGapKeeps(t *testing.T) {
	w := newWorld(t)
	a, aout := w.start("run", "APLT_PRELIST=2s", "APLT_RUNFOR=500ms")
	w.waitFor(10*time.Second, "the client to start", func() bool { return clientPid(w.read("events"), "island-aplt-") != 0 })
	if why := w.helper("reap"); !strings.Contains(why, "kept: in use by island-aplt-") {
		t.Errorf("reap during the start gap: %s", why)
	}
	if err := a.Wait(); err != nil {
		t.Fatalf("session: %v\n%s", err, aout)
	}
	w.noBroken()
	if w.creations() != 1 {
		t.Errorf("forwarder made %d times:\n%s", w.creations(), w.read("calls"))
	}
}

// The use is taken, the forwarders made and their addresses read in one
// lock section: a reap started while the claim reads the addresses waits
// for it, then sees the use.
func TestClaimIsOneSection(t *testing.T) {
	w := newWorld(t)
	a, aout := w.start("run", "APLT_BLOCK_INSPECT=1", "APLT_RUNFOR=300ms")
	w.waitFor(10*time.Second, "the claim to block in its address read", func() bool { return strings.Contains(w.read("events"), "blocked inspect") })
	r, rout := w.start("reap")
	done := make(chan error, 1)
	go func() { done <- r.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("a reap finished inside the claim (%v): %s", err, rout)
	case <-time.After(time.Second):
	}
	os.WriteFile(w.f.path("unblock"), nil, 0o600)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Either it ran during the session (kept) or after it (nothing left);
	// it must not have removed the forwarder under the session.
	if err := a.Wait(); err != nil {
		t.Fatalf("session: %v\n%s", err, aout)
	}
	w.noBroken()
	if !strings.Contains(rout.String(), "kept: in use by island-aplt-") && !strings.Contains(rout.String(), "removed") {
		t.Errorf("reap: %s", rout)
	}
}

// kill -9 of the island process while its client is still creating the
// session: the client holds the use, so the refresher waits for it and
// the session's container, then reaps.
func TestKillWhileClientStarts(t *testing.T) {
	w := newWorld(t)
	a, _ := w.start("run", "APLT_PRELIST=2500ms", "APLT_RUNFOR=2s")
	w.waitFor(10*time.Second, "the client to start", func() bool { return clientPid(w.read("events"), "island-aplt-") != 0 })
	a.Process.Kill()
	a.Wait()
	w.waitFor(15*time.Second, "the session to end", func() bool { return strings.Contains(w.read("events"), "ended ") })
	w.noBroken()
	w.waitFor(10*time.Second, "the refresher to reap", func() bool { _, ok := w.fwd(); return !ok })
}

// A VM outlives its client: after a kill -9 of both, the refresher keeps
// the forwarders while the container runs, and reaps once it is stopped
// (island stop).
func TestContainerOutlivesClient(t *testing.T) {
	w := newWorld(t)
	a, _ := w.start("run", "APLT_RUNFOR=60s")
	w.waitFor(10*time.Second, "the session to run", func() bool { return strings.Contains(w.read("events"), "running ") })
	syscall.Kill(clientPid(w.read("events"), "island-aplt-"), syscall.SIGKILL)
	a.Process.Kill()
	a.Wait()
	time.Sleep(5 * time.Second) // two refresher polls
	if _, ok := w.fwd(); !ok {
		t.Fatal("forwarder removed while the session's container still runs")
	}
	if len(w.f.broken()) > 0 {
		t.Fatalf("broken: %v", w.f.broken())
	}
	ss, err := backend{}.Sessions()
	if err != nil || len(ss) != 1 {
		t.Fatalf("sessions: %v %v", ss, err)
	}
	if err := (backend{}).Stop(ss[0]); err != nil {
		t.Fatal(err)
	}
	w.waitFor(10*time.Second, "the refresher to reap", func() bool { _, ok := w.fwd(); return !ok })
}

// A session or check container listed stopped is starting for island.AbandonedAfter
// after its creation, and over after that.
func TestStoppedContainers(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	mk := func(age time.Duration) {
		w.f.put(fakeC{ID: fwdName, State: "running", Labels: map[string]string{"island": "aplt", "island.role": "forwarder"}, Addr: "10.9.9.9"})
		w.f.put(fakeC{ID: "island-aplt-1", State: "stopped", Created: time.Now().Add(-age).UTC().Format(time.RFC3339),
			Labels: map[string]string{"island": "aplt", "island.role": "session"}})
	}
	mk(time.Second)
	if _, why := reapForwarders(s); !strings.Contains(why, "island-aplt-1") {
		t.Errorf("a just-created stopped session must keep the forwarders: %s", why)
	}
	if err := down(s); err == nil {
		t.Error("down with a session starting: want a refusal")
	}
	mk(2 * island.AbandonedAfter)
	if names, why := reapForwarders(s); len(names) != 1 {
		t.Errorf("a long-stopped session is over: %s", why)
	}
	mk(2 * island.AbandonedAfter)
	if err := down(s); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.f.get("island-aplt-1"); ok {
		t.Error("down left the dead session container")
	}
}

// A reap never removes a forwarder another state dir made; one that
// predates the label is this state dir's.
func TestOtherStateDir(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	w.f.put(fakeC{ID: fwdName, State: "running", Addr: "10.9.9.9", Labels: map[string]string{"island": "aplt", "island.role": "forwarder", labelState: "/elsewhere"}})
	names, why := reapForwarders(s)
	if len(names) != 0 || !strings.Contains(why, "another state dir") || !strings.Contains(why, "/elsewhere") {
		t.Errorf("reaped another state dir's forwarder: %v %s", names, why)
	}
	w.f.put(fakeC{ID: fwdName, State: "running", Addr: "10.9.9.9", Labels: map[string]string{"island": "aplt", "island.role": "forwarder"}})
	if names, why := reapForwarders(s); len(names) != 1 {
		t.Errorf("an unlabelled forwarder is reapable: %s", why)
	}
}

// A claim that can't hold its use fails, before making anything.
func TestClaimNeedsUse(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	dir, _ := s.StateDir()
	os.MkdirAll(filepath.Join(dir, "uses", "me", "x"), 0o700)
	if _, err := claim(s, "me"); err == nil {
		t.Fatal("claim without a use: want an error")
	}
	if w.creations() != 0 {
		t.Errorf("made forwarders without a use:\n%s", w.read("calls"))
	}
}

// up recreates a correct forwarder (here, one that doesn't log) only when
// nothing else uses the forwarders; otherwise it keeps its address.
func TestIdleUpReplaces(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	c, err := claim(s, "first")
	if err != nil {
		t.Fatal(err)
	}
	old, _ := w.fwd()
	old.Labels["island.fwdlog"] = "0"
	w.f.put(old)
	c2, err := claim(s, "second")
	if err != nil {
		t.Fatal(err)
	}
	if now, _ := w.fwd(); now.Gen != old.Gen {
		t.Error("recreated a forwarder another use pins")
	}
	c2.end()
	if _, ok := w.fwd(); !ok {
		t.Fatal("the second's end reaped under the first")
	}
	c.end()
	if _, ok := w.fwd(); ok {
		t.Fatal("the last end left the forwarder")
	}
	w.f.put(old) // left behind by an older binary, not logging
	c3, err := claim(s, "third")
	if err != nil {
		t.Fatal(err)
	}
	defer c3.end()
	if now, _ := w.fwd(); now.Gen == old.Gen {
		t.Error("an idle claim kept a forwarder that doesn't log")
	}
}

// down refuses while a use is held.
func TestDownRefusesUse(t *testing.T) {
	w := newWorld(t)
	s := w.island()
	c, err := claim(s, "me")
	if err != nil {
		t.Fatal(err)
	}
	if err := down(s); err == nil || !strings.Contains(err.Error(), "in use by me") {
		t.Errorf("down under a use: %v", err)
	}
	c.end()
	if _, ok := w.fwd(); ok {
		t.Error("end left the forwarder")
	}
}

func TestLiveUser(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	mk := func(role, state string, age time.Duration) containerInfo {
		var c containerInfo
		c.Configuration.Labels = map[string]string{"island.role": role}
		c.Configuration.CreationDate = now.Add(-age).Format(time.RFC3339)
		c.Status.State = state
		return c
	}
	for _, tc := range []struct {
		c    containerInfo
		want bool
	}{
		{mk("session", "running", time.Hour), true},
		{mk("check", "running", time.Hour), true},
		{mk("session", "stopping", time.Hour), true},
		{mk("session", "stopped", 5*time.Second), true},
		{mk("session", "stopped", island.AbandonedAfter+time.Second), false},
		{mk("forwarder", "running", 0), false},
		{mk("", "running", 0), false},
	} {
		if got := liveUser(tc.c, now); got != tc.want {
			t.Errorf("%v %s: %v, want %v", tc.c.Configuration.Labels, tc.c.Status.State, got, tc.want)
		}
	}
	bad := mk("session", "stopped", time.Hour)
	bad.Configuration.CreationDate = ""
	if !liveUser(bad, now) {
		t.Error("a stopped session with no creation date must count")
	}
}

// doctor's view: each labelled container with its state dir label, and
// whether it uses its island's forwarders by the reap's rule.
func TestParseLabelled(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	out := `[
 {"configuration":{"id":"island-pi-fwd-h","labels":{"island":"pi","island.role":"forwarder","island.state":"/s"},"creationDate":"2026-11-19T19:08:27Z"},"status":{"state":"running"}},
 {"configuration":{"id":"island-pi-1","labels":{"island":"pi","island.role":"session"},"creationDate":"2026-11-23T11:59:30Z"},"status":{"state":"stopped"}},
 {"configuration":{"id":"island-pi-2","labels":{"island":"pi","island.role":"session"},"creationDate":"2026-11-23T11:00:00Z"},"status":{"state":"stopped"}},
 {"configuration":{"id":"buildkit","labels":{}},"status":{"state":"running"}}
]`
	ls, err := ParseLabelled(out, now)
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(ls)
	want := "[{island-pi-fwd-h pi forwarder running /s false} {island-pi-1 pi session stopped  true} {island-pi-2 pi session stopped  false}]"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if _, err := ParseLabelled("not json", now); err == nil {
		t.Error("bad output: want an error")
	}
}
