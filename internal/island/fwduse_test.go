package island

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Pure rules.

func TestReapDecision(t *testing.T) {
	cases := []struct {
		name string
		u    fwdUsers
		err  error
		reap bool
	}{
		{name: "nothing uses them", reap: true},
		{name: "a session holds a use", u: fwdUsers{Uses: []string{"island-pi-41"}}},
		{name: "a container runs", u: fwdUsers{Containers: []string{"island-pi-43"}}},
		{name: "can't tell", err: errors.New("docker ps: daemon down")},
	}
	for _, c := range cases {
		if got, why := reapDecision(c.u, c.err); got != c.reap {
			t.Errorf("%s: reap = %v (%s), want %v", c.name, got, why, c.reap)
		}
	}
}

func TestLiveContainers(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format("2006-01-02 15:04:05 -0700 MST") }
	out := strings.Join([]string{
		"a\trunning\tsession\t" + at(time.Hour),
		"b\texited\tsession\t" + at(time.Minute),
		"c\tcreated\tsession\t" + at(10*time.Second), // between create and start
		"d\tremoving\tsession\t" + at(time.Minute),
		"e\tpaused\tsession\t" + at(time.Minute),
		"f\tdead\tsession\t" + at(time.Minute),
		"g\trestarting\tsession\t" + at(time.Minute),
		"h\tcreated\tsession\t" + at(3*time.Minute), // abandoned: its client died before start
		"i\trunning\tcheck\t" + at(time.Minute),     // an older binary's check
		"j\trunning\tforwarder\t" + at(time.Minute),
		"k\trunning\tsidecar\t" + at(time.Minute),
		"", "broken",
	}, "\n")
	if got, want := liveContainers(out, now), []string{"a", "c", "e", "g", "i"}; !reflect.DeepEqual(got, want) {
		t.Errorf("liveContainers = %v, want %v", got, want)
	}
}

func TestUses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uses")
	if live, err := liveUses(dir); err != nil || len(live) != 0 {
		t.Fatalf("no dir: %v %v", live, err)
	}
	_, release, err := holdUse(dir, "island-x-1")
	if err != nil {
		t.Fatal(err)
	}
	// Held by this very process through another open file: still live,
	// because flock locks belong to the open file.
	if live, err := liveUses(dir); err != nil || !reflect.DeepEqual(live, []string{"island-x-1"}) {
		t.Fatalf("held: %v %v", live, err)
	}
	if _, _, err := holdUse(dir, "island-x-1"); err == nil {
		t.Error("a held use was taken twice")
	}
	stale := filepath.Join(dir, "island-x-2")
	if err := os.WriteFile(stale, []byte("pid 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if held, _ := probeUse(stale, false); held {
		t.Error("an unlocked use reads as held")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Error("probeUse without remove removed it")
	}
	if live, err := liveUses(dir); err != nil || !reflect.DeepEqual(live, []string{"island-x-1"}) {
		t.Fatalf("with a stale one: %v %v", live, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale use not removed: %v", err)
	}
	release()
	release()
	if live, err := liveUses(dir); err != nil || len(live) != 0 {
		t.Fatalf("released: %v %v", live, err)
	}
}

func TestForwardersDontRestart(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &Island{Name: "x"}
	args := s.forwarderRunArgs("island-x-fwd-h-80", "island-x", Route{Host: "h", Port: 80}, "10.0.0.1:80", "img")
	if !hasPair(args, "--restart", "no") || !hasPair(args, "--label", "island.state="+s.stateLabel()) {
		t.Errorf("socat forwarder: %v", args)
	}
	hs, h := testHTTPForwarder(t)
	if a := h.runArgs(hs); !hasPair(a, "--restart", "no") || !hasPair(a, "--label", "island.state="+hs.stateLabel()) {
		t.Errorf("http forwarder: %v", a)
	}
	for policy, fix := range map[string]bool{"no": false, "unless-stopped": true, "always": true, "on-failure": true, "": false} {
		if needsRestartFix(policy) != fix {
			t.Errorf("needsRestartFix(%q) = %v", policy, !fix)
		}
	}
}

func hasPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

// Through the fake docker (fakedocker_test.go): the product's own claim,
// session, check, down, refresher and up, in real processes.

// The use must be held while up makes the forwarders, inside the lock:
// a reap that waits on the lock then sees it.
func TestClaimHoldsUseWhileMakingForwarders(t *testing.T) {
	w := newFakeWorld(t)
	c, err := w.sb.ClaimForwarders("island-t-1")
	if err != nil {
		t.Fatal(err)
	}
	line := w.waitLog("FWD-CREATED", time.Second)
	if !strings.HasSuffix(line, "uses=island-t-1") {
		t.Errorf("forwarder made without the use held: %s", line)
	}
	c.End()
	if f := fakeForwarders(); len(f) != 0 {
		t.Errorf("End left %v", f)
	}
}

// F2: a use that can't be taken, or a lock that can't, refuses the claim.
func TestClaimRefusesWithoutUse(t *testing.T) {
	w := newFakeWorld(t)
	bad := filepath.Join(w.uses(), "island-t-2")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := w.sb.ClaimForwarders("island-t-2")
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("claim without a use: %v", err)
	}
	if f := fakeForwarders(); len(f) != 0 {
		t.Errorf("a refused claim made %v", f)
	}
	state, _ := w.sb.StateDir()
	os.Remove(filepath.Join(state, "forwarders.lock")) // the first claim made it
	if err := os.MkdirAll(filepath.Join(state, "forwarders.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.sb.ClaimForwarders("island-t-3"); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("claim without the lock: %v", err)
	}
}

// A session holds its use from up until its client returns: a reap while
// the client is still creating the container keeps the forwarders, and
// the session's own end removes them at once.
func TestExecHoldsUseThroughSession(t *testing.T) {
	w := newFakeWorld(t)
	cmd, _ := w.helper("exec", "FAKE_CREATE_DELAY=600ms", "FAKE_SESSION_SECS=600ms", "ISLAND_TEST_POLL=30s")
	w.waitLog("RUN-START", 10*time.Second) // the client is creating the session
	if removed, why := w.sb.ReapForwarders(); len(removed) > 0 {
		t.Fatalf("reap while the client creates the session removed %v (%s)", removed, why)
	}
	cmd.Wait()
	if l := w.logLines("SESSION-RUNNING"); len(l) != 1 || !strings.HasSuffix(l[0], "fwd-present=1") {
		t.Errorf("session ran without its forwarder: %v", l)
	}
	if l := w.logLines("SESSION-END"); len(l) != 1 || !strings.HasSuffix(l[0], "fwd-present=1") {
		t.Errorf("forwarder gone before the session ended: %v", l)
	}
	// The refresher polls every 30 s here, so only the session's own end
	// can have removed them.
	if f := fakeForwarders(); len(f) != 0 {
		t.Errorf("forwarders left after the session: %v", f)
	}
}

// F1: kill -9 of island while its client is still creating the session
// (no sidecar). The client holds the use too, so the refresher waits for
// it, the session gets its forwarder, and the refresher reaps after.
func TestExecKilledWhileClientCreates(t *testing.T) {
	w := newFakeWorld(t)
	cmd, _ := w.helper("exec", "FAKE_CREATE_DELAY=1s", "FAKE_SESSION_SECS=1s", "ISLAND_TEST_POLL=100ms")
	w.waitLog("RUN-START", 10*time.Second)
	killed(cmd)
	w.waitLog("SESSION-END", 10*time.Second)
	if l := w.logLines("SESSION-RUNNING"); len(l) != 1 || !strings.HasSuffix(l[0], "fwd-present=1") {
		t.Errorf("session started without its forwarder: %v", l)
	}
	if l := w.logLines("SESSION-END"); !strings.HasSuffix(l[0], "fwd-present=1") {
		t.Errorf("forwarder removed under the session: %v", l)
	}
	if !w.waitFwds(0, 5*time.Second) {
		t.Errorf("the refresher didn't reap after the session: %v", fakeForwarders())
	}
}

// A check holds a use while it probes, and reaps when done.
func TestCheckHoldsUse(t *testing.T) {
	w := newFakeWorld(t)
	cmd, out := w.helper("check", "ISLAND_TEST_POLL=30s")
	line := out.next("probing")
	if !strings.Contains(line, "uses=island-t-check-") || !strings.Contains(line, "fwds=1") {
		t.Errorf("check probed without its use or forwarder: %s", line)
	}
	out.next("check returned: <nil>")
	cmd.Wait()
	if f := fakeForwarders(); len(f) != 0 {
		t.Errorf("forwarders left after the check: %v", f)
	}
}

// down refuses while a starter holds a use, and its forwarders stay.
func TestDownRefusesWhileStarting(t *testing.T) {
	w := newFakeWorld(t)
	_, out := w.helper("claim", "ISLAND_TEST_ID=island-t-9")
	out.next("claimed")
	if err := w.sb.Down(); err == nil || !strings.Contains(err.Error(), "island-t-9") {
		t.Fatalf("down while a use is held: %v", err)
	}
	if f := fakeForwarders(); len(f) != 1 {
		t.Errorf("down removed forwarders under a starter: %v", f)
	}
}

// A refresher's recreation never brings back forwarders nothing uses; it
// does recreate while something does.
func TestRecreateGuard(t *testing.T) {
	w := newFakeWorld(t)
	r := w.sb.Routes[0]
	if err := (dockerSeam{w.sb}).Recreate(r, "203.0.113.7:80"); err != nil {
		t.Fatal(err)
	}
	if f := fakeForwarders(); len(f) != 0 {
		t.Fatalf("recreated with nothing in use: %v", f)
	}
	_, out := w.helper("claim", "ISLAND_TEST_ID=island-t-5")
	out.next("claimed")
	os.Remove(fakePath(w.sb.forwarderName(r))) // gone under a user
	if err := (dockerSeam{w.sb}).Recreate(r, "203.0.113.7:80"); err != nil {
		t.Fatal(err)
	}
	if f := fakeForwarders(); len(f) != 1 {
		t.Errorf("not recreated while in use: %v", f)
	}
}

// The refresher of a dead starter waits for its session container, then
// reaps.
func TestRefresherWaitsForSession(t *testing.T) {
	w := newFakeWorld(t)
	if err := w.sb.Up(); err != nil {
		t.Fatal(err)
	}
	w.put("island-t-77", "session", "running", time.Now(), nil)
	ref := w.refresher(deadPid(t), "island-t-77", "100ms")
	time.Sleep(600 * time.Millisecond)
	if f := fakeForwarders(); len(f) != 1 {
		t.Fatalf("reaped under a running session: %v", f)
	}
	os.Remove(fakePath("island-t-77"))
	if !w.waitFwds(0, 3*time.Second) {
		t.Errorf("refresher didn't reap after its session: %v", fakeForwarders())
	}
	ref.Wait()
}

// F7: a failed inspect while the session runs doesn't end the wait.
func TestRefresherSurvivesInspectErrors(t *testing.T) {
	w := newFakeWorld(t)
	if err := w.sb.Up(); err != nil {
		t.Fatal(err)
	}
	w.put("island-t-78", "session", "running", time.Now(), nil)
	os.MkdirAll(filepath.Join(w.dir, "fail-inspect"), 0o700)
	os.WriteFile(filepath.Join(w.dir, "fail-inspect", "island-t-78"), []byte("3"), 0o600)
	ref := w.refresher(deadPid(t), "island-t-78", "100ms")
	time.Sleep(800 * time.Millisecond)
	os.Remove(fakePath("island-t-78"))
	if !w.waitFwds(0, 3*time.Second) {
		t.Errorf("forwarders left: the refresher stopped waiting on an inspect error: %v", fakeForwarders())
	}
	ref.Wait()
}

// F6: a session container left in "created" counts only until abandoned.
func TestReapAbandonedCreated(t *testing.T) {
	w := newFakeWorld(t)
	if err := w.sb.Up(); err != nil {
		t.Fatal(err)
	}
	w.put("island-t-50", "session", "created", time.Now(), nil)
	if removed, _ := w.sb.ReapForwarders(); len(removed) != 0 {
		t.Fatalf("reaped under a session being created: %v", removed)
	}
	w.put("island-t-50", "session", "created", time.Now().Add(-3*time.Minute), nil)
	if removed, why := w.sb.ReapForwarders(); len(removed) != 1 {
		t.Fatalf("an abandoned created container kept the forwarders: %s", why)
	}
}

// F5: an older binary's check (role check, no use) keeps the forwarders.
func TestReapCountsCheckContainers(t *testing.T) {
	w := newFakeWorld(t)
	if err := w.sb.Up(); err != nil {
		t.Fatal(err)
	}
	w.put("island-t-fscheck-12", "check", "running", time.Now(), nil)
	if removed, why := w.sb.ReapForwarders(); len(removed) != 0 {
		t.Fatalf("reaped under a check: %v (%s)", removed, why)
	}
}

// F3: a reap removes only forwarders its own state dir made.
func TestReapKeepsAnotherStateDirsForwarders(t *testing.T) {
	w := newFakeWorld(t)
	other := filepath.Join(t.TempDir(), "other-state")
	_, out := w.helper("claim", "ISLAND_TEST_ID=island-t-6", "XDG_STATE_HOME="+other)
	out.next("claimed") // a starter under the other state dir, in its gap
	removed, why := w.sb.ReapForwarders()
	if len(removed) != 0 || !strings.Contains(why, "made under") {
		t.Fatalf("reap removed another state dir's forwarders: %v (%s)", removed, why)
	}
	// An unlabelled one, from before the label, is this dir's to remove.
	w.put("island-t-fwd-old-80", "forwarder", "running", time.Now(), nil)
	if removed, _ := w.sb.ReapForwarders(); !reflect.DeepEqual(removed, []string{"island-t-fwd-old-80"}) {
		t.Errorf("unlabelled forwarder: removed %v", removed)
	}
}

// up switches a kept forwarder's restart policy in place, without
// recreating it.
func TestUpFixesRestartInPlace(t *testing.T) {
	w := newFakeWorld(t)
	name := w.sb.forwarderName(w.sb.Routes[0])
	w.put(name, "forwarder", "running", time.Now(), map[string]string{"island.upstream": "203.0.113.7:80", "island.fwdlog": ForwarderLogVersion})
	c, _ := fakeGet(name)
	c.Restart = "unless-stopped"
	fakePut(c)
	if err := w.sb.Up(); err != nil {
		t.Fatal(err)
	}
	if c, _ := fakeGet(name); c.Restart != "no" {
		t.Errorf("restart policy %q", c.Restart)
	}
	if l := w.logLines("REMOVED " + name); len(l) > 0 {
		t.Errorf("the forwarder was recreated: %v", l)
	}
	if l := w.logLines("FWD-CREATED"); len(l) > 0 {
		t.Errorf("the forwarder was recreated: %v", l)
	}
}
