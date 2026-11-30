package island

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	fail := errors.New("no such host")
	cases := []struct {
		name     string
		current  string
		answers  []string
		err      error
		absent   int
		recreate bool
		up       string
		after    int
	}{
		{name: "no forwarder", current: "", answers: []string{"100.64.0.2"}},
		{name: "unchanged", current: "100.64.0.1:80", answers: []string{"100.64.0.1"}},
		{name: "unchanged resets the count", current: "100.64.0.1:80", answers: []string{"100.64.0.1"}, absent: 1},
		{name: "one of several", current: "100.64.0.1:80", answers: []string{"100.64.0.9", "100.64.0.1"}},
		{name: "rotated", current: "100.64.0.9:80", answers: []string{"100.64.0.1", "100.64.0.9"}},
		{name: "ipv6, spelled differently", current: "[fd7a:115c::1]:80", answers: []string{"100.64.0.1", "fd7a:115c:0::1"}},
		{name: "lookup failed", current: "100.64.0.1:80", err: fail},
		{name: "lookup failed keeps the count", current: "100.64.0.1:80", err: fail, absent: 1, after: 1},
		{name: "nothing usable", current: "100.64.0.1:80", answers: nil},
		{name: "moved, first sight", current: "100.64.0.1:80", answers: []string{"100.64.0.2"}, after: 1},
		{name: "moved, confirmed", current: "100.64.0.1:80", answers: []string{"100.64.0.2", "fd7a::2"}, absent: 1, recreate: true, up: "100.64.0.2:80"},
		{name: "moved to ipv6 only", current: "100.64.0.1:80", answers: []string{"fd7a::2"}, absent: 1, recreate: true, up: "[fd7a::2]:80"},
		{name: "same address, other port", current: "100.64.0.1:8080", answers: []string{"100.64.0.1"}, absent: 1, recreate: true, up: "100.64.0.1:80"},
		{name: "unparseable label", current: "garbage", answers: []string{"100.64.0.1"}, after: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(c.current, 80, c.answers, c.err, c.absent)
			if d.Recreate != c.recreate || d.Up != c.up || d.Absent != c.after {
				t.Errorf("Decide = %+v, want recreate=%v up=%q absent=%d", d, c.recreate, c.up, c.after)
			}
		})
	}
}

func TestUpstreamAddrs(t *testing.T) {
	lookup := func(answers map[string][]string) func(string) ([]string, error) {
		return func(name string) ([]string, error) {
			if a, ok := answers[name]; ok {
				return a, nil
			}
			return nil, errors.New("no such host")
		}
	}
	dns := lookup(map[string][]string{
		"mixed":    {"fd7a::1", "127.0.0.2", "100.64.0.1", "::1", "100.64.0.2"},
		"loopback": {"127.0.0.2", "::1"},
		"remote":   {"100.64.0.7"},
	})
	got, err := upstreamAddrs(Route{Host: "mixed", Port: 80}, dns)
	if want := []string{"100.64.0.1", "100.64.0.2", "fd7a::1"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("mixed: %v, %v; want %v", got, err, want)
	}
	if got, err := upstreamAddrs(Route{Host: "10.0.0.5", Port: 80}, dns); err != nil || !reflect.DeepEqual(got, []string{"10.0.0.5"}) {
		t.Errorf("literal: %v, %v", got, err)
	}
	if got, err := upstreamAddrs(Route{Host: "loopback", Upstream: "remote", Port: 80}, dns); err != nil || !reflect.DeepEqual(got, []string{"100.64.0.7"}) {
		t.Errorf("upstream name: %v, %v", got, err)
	}
	if _, err := upstreamAddrs(Route{Host: "loopback", Port: 80}, dns); err == nil || !strings.Contains(err.Error(), "only to loopback") {
		t.Errorf("loopback only: %v", err)
	}
	if _, err := upstreamAddrs(Route{Host: "gone", Port: 80}, dns); err == nil || !strings.Contains(err.Error(), "resolving gone on the host") {
		t.Errorf("lookup failure: %v", err)
	}
}

// fakeDNS answers from a table the test changes between ticks.
type fakeDNS struct {
	mu      sync.Mutex
	answers map[string][]string
}

func (d *fakeDNS) set(name string, a ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[name] = a
}

func (d *fakeDNS) lookup(name string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a, ok := d.answers[name]
	if !ok || a == nil {
		return nil, errors.New("no such host")
	}
	return a, nil
}

// fakeSeam is a set of forwarders shared by every refresher in a test, as
// an island's are by its sessions. A recreation dials what it's told, and
// must happen under the lock.
type fakeSeam struct {
	mu       sync.Mutex
	current  map[string]string
	recreate int
	locked   *bool
	err      error
	// onRead, if set, runs before each Current: a racing refresher.
	onRead func(key string)
}

func (s *fakeSeam) Current(r Route) string {
	if s.onRead != nil {
		s.onRead(routeKey(r))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current[routeKey(r)]
}

func (s *fakeSeam) Recreate(r Route, up string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked != nil && !*s.locked {
		panic("Recreate without the lock")
	}
	s.recreate++
	if s.err != nil {
		return s.err
	}
	s.current[routeKey(r)] = up
	return nil
}

type harness struct {
	dns   *fakeDNS
	seam  *fakeSeam
	mu    sync.Mutex // the lock file every session's refresher shares
	held  bool
	sayMu sync.Mutex
	said  []string
	locks int
	f     *Refresher
}

func newHarness() *harness {
	h := &harness{
		dns:  &fakeDNS{answers: map[string][]string{"model.ts.net": {"100.64.0.1"}, "search.ts.net": {"100.64.0.5", "100.64.0.6"}}},
		seam: &fakeSeam{current: map[string]string{"model.ts.net:80": "100.64.0.1:80", "search.ts.net:443": "100.64.0.5:443"}},
	}
	h.seam.locked = &h.held
	h.f = h.refresher()
	return h
}

// refresher is one session's refresher on h's forwarders, sharing h's lock
// as sessions share the lock file.
func (h *harness) refresher() *Refresher {
	return &Refresher{
		Routes: []Route{{Host: "model.ts.net", Port: 80}, {Host: "search.ts.net", Port: 443}},
		Seam:   h.seam,
		Lookup: h.dns.lookup,
		Lock: func() (func(), error) {
			h.mu.Lock()
			h.locks++
			h.held = true
			return func() { h.held = false; h.mu.Unlock() }, nil
		},
		Say: func(m string) {
			h.sayMu.Lock()
			defer h.sayMu.Unlock()
			h.said = append(h.said, m)
		},
		Effect: "recreated",
	}
}

func TestRefresherKeepsCorrectForwarders(t *testing.T) {
	h := newHarness()
	for i := 0; i < 5; i++ {
		// The multi-address name rotates every tick.
		if i%2 == 0 {
			h.dns.set("search.ts.net", "100.64.0.6", "100.64.0.5")
		} else {
			h.dns.set("search.ts.net", "100.64.0.5", "100.64.0.6")
		}
		h.f.Tick()
	}
	if h.seam.recreate != 0 || h.locks != 0 || len(h.said) != 0 {
		t.Fatalf("recreated %d, locked %d, said %q; want nothing", h.seam.recreate, h.locks, h.said)
	}
}

func TestRefresherRecreatesAMovedUpstreamOnceConfirmed(t *testing.T) {
	h := newHarness()
	h.dns.set("model.ts.net", "100.64.0.2")
	h.f.Tick()
	if h.seam.recreate != 0 {
		t.Fatal("recreated on first sight")
	}
	h.f.Tick()
	if h.seam.recreate != 1 || h.seam.current["model.ts.net:80"] != "100.64.0.2:80" {
		t.Fatalf("recreated %d, now %q", h.seam.recreate, h.seam.current["model.ts.net:80"])
	}
	want := []string{"route model.ts.net:80: upstream moved from 100.64.0.1:80 to 100.64.0.2:80; recreated"}
	if !reflect.DeepEqual(h.said, want) {
		t.Fatalf("said %q, want %q", h.said, want)
	}
	for i := 0; i < 3; i++ {
		h.f.Tick()
	}
	if h.seam.recreate != 1 || len(h.said) != 1 {
		t.Fatalf("after settling: recreated %d, said %q", h.seam.recreate, h.said)
	}
}

func TestRefresherNeverTearsDownOnAFailedLookup(t *testing.T) {
	h := newHarness()
	h.dns.set("model.ts.net") // no answer at all
	for i := 0; i < 5; i++ {
		h.f.Tick()
	}
	h.dns.set("model.ts.net", "127.0.0.2") // loopback only: unusable
	for i := 0; i < 5; i++ {
		h.f.Tick()
	}
	if h.seam.recreate != 0 {
		t.Fatalf("recreated %d times on failed lookups", h.seam.recreate)
	}
}

func TestRefresherIgnoresAFlap(t *testing.T) {
	h := newHarness()
	for i := 0; i < 6; i++ {
		if i%2 == 0 {
			h.dns.set("model.ts.net", "100.64.0.2")
		} else {
			h.dns.set("model.ts.net", "100.64.0.1")
		}
		h.f.Tick()
	}
	if h.seam.recreate != 0 {
		t.Fatalf("recreated %d times on a flapping answer", h.seam.recreate)
	}
}

func TestRefresherCountsOnlySuccessfulLookups(t *testing.T) {
	h := newHarness()
	h.dns.set("model.ts.net", "100.64.0.2")
	h.f.Tick()
	h.dns.set("model.ts.net")
	h.f.Tick()
	if h.seam.recreate != 0 {
		t.Fatal("a failed lookup counted as a confirmation")
	}
	h.dns.set("model.ts.net", "100.64.0.2")
	h.f.Tick()
	if h.seam.recreate != 1 {
		t.Fatalf("recreated %d, want 1 after two successful lookups without the address", h.seam.recreate)
	}
}

func TestRefreshersOfSeveralSessionsRecreateOnce(t *testing.T) {
	h := newHarness()
	a, b := h.refresher(), h.refresher()
	h.dns.set("model.ts.net", "100.64.0.2")
	a.Tick()
	b.Tick()
	var wg sync.WaitGroup
	for _, f := range []*Refresher{a, b} {
		wg.Add(1)
		go func(f *Refresher) { defer wg.Done(); f.Tick() }(f)
	}
	wg.Wait()
	if h.seam.recreate != 1 {
		t.Fatalf("recreated %d times, want once", h.seam.recreate)
	}
}

func TestRefresherLeavesAForwarderAnotherFixed(t *testing.T) {
	h := newHarness()
	h.dns.set("model.ts.net", "100.64.0.2")
	h.f.Tick()
	// Between this refresher's read and its lock, another session's
	// refresher recreates the forwarder.
	reads := 0
	h.seam.onRead = func(key string) {
		if key == "model.ts.net:80" {
			if reads++; reads == 2 {
				h.seam.mu.Lock()
				h.seam.current[key] = "100.64.0.2:80"
				h.seam.mu.Unlock()
			}
		}
	}
	h.f.Tick()
	if h.seam.recreate != 0 {
		t.Fatalf("recreated a forwarder that was already correct")
	}
}

func TestRefresherSaysAFailedRecreationOnce(t *testing.T) {
	h := newHarness()
	h.seam.err = errors.New("its forwarder is kept")
	h.dns.set("model.ts.net", "100.64.0.2")
	for i := 0; i < 8; i++ {
		h.f.Tick()
	}
	if h.seam.current["model.ts.net:80"] != "100.64.0.1:80" {
		t.Fatal("forwarder changed despite the error")
	}
	want := []string{"route model.ts.net:80: upstream 100.64.0.1:80 no longer resolves (now 100.64.0.2:80), but its forwarder is kept"}
	if !reflect.DeepEqual(h.said, want) {
		t.Fatalf("said %q, want %q", h.said, want)
	}
}

func TestRefresherWithoutTheLockChangesNothing(t *testing.T) {
	h := newHarness()
	h.f.Lock = func() (func(), error) { return nil, errors.New("read-only state dir") }
	h.dns.set("model.ts.net", "100.64.0.2")
	for i := 0; i < 4; i++ {
		h.f.Tick()
	}
	if h.seam.recreate != 0 || len(h.said) != 1 || !strings.Contains(h.said[0], "read-only state dir") {
		t.Fatalf("recreated %d, said %q", h.seam.recreate, h.said)
	}
}

func TestRefresherRunStopsOnDone(t *testing.T) {
	h := newHarness()
	ticks := make(chan time.Time)
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() { h.f.Run(ticks, done); close(exited) }()
	h.dns.set("model.ts.net", "100.64.0.2")
	ticks <- time.Now()
	ticks <- time.Now()
	ticks <- time.Now() // received only once the second tick's work is done
	close(done)
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return after done")
	}
	if h.seam.recreate != 1 {
		t.Fatalf("recreated %d, want 1 after the second tick", h.seam.recreate)
	}
}

func TestUpLabelAnswered(t *testing.T) {
	old := lookupHost
	t.Cleanup(func() { lookupHost = old })
	lookupHost = func(name string) ([]string, error) {
		if name == "model.ts.net" {
			return []string{"100.64.0.2", "100.64.0.1"}, nil
		}
		return nil, errors.New("no such host")
	}
	routes := []Route{{Host: "model.ts.net", Port: 80}, {Host: "model.ts.net", Port: 443}}
	for label, want := range map[string]bool{
		"80>100.64.0.1:80,443>100.64.0.1:443":                      true,  // second answer: kept
		"80>100.64.0.2:80,443>100.64.0.1:443":                      true,  // mixed answers: kept
		"80>100.64.0.3:80,443>100.64.0.1:443":                      false, // one port moved
		"80>100.64.0.1:80":                                         false, // a port missing
		"80>100.64.0.1:80,443>100.64.0.1:443,8080>100.64.0.1:8080": false, // a port extra
		"": false,
	} {
		if got := UpLabelAnswered(label, routes); got != want {
			t.Errorf("UpLabelAnswered(%q) = %v, want %v", label, got, want)
		}
	}
	if UpstreamAnswered("100.64.0.1:80", Route{Host: "gone.ts.net", Port: 80}) {
		t.Error("a failed lookup counted as answered")
	}
}

func TestLockForwarders(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &Island{Name: "lk", Engine: "docker"}
	dir, _ := s.StateDir()
	path := filepath.Join(dir, "forwarders.lock")
	// probe reports whether another process could take the lock now: a
	// second open file description conflicts with the held one, as
	// another process's would.
	probe := func() bool {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return false
		}
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return true
	}
	outer, err := s.LockForwarders()
	if err != nil {
		t.Fatal(err)
	}
	inner, err := s.LockForwarders() // reentrant: a refresher's up
	if err != nil {
		t.Fatal(err)
	}
	if probe() {
		t.Fatal("lock not held")
	}
	inner()
	if probe() {
		t.Fatal("inner release dropped the outer hold")
	}
	outer()
	if !probe() {
		t.Fatal("lock still held after release")
	}
}

func TestUpstreamPort(t *testing.T) {
	for _, c := range []struct {
		up   string
		name string
		port int
	}{
		{"", "model", 80},
		{"server.example", "server.example", 80},
		{"server.example:8080", "server.example", 8080},
		{"10.0.0.5:8080", "10.0.0.5", 8080},
		{"fd00::1", "fd00::1", 80},
		{"[fd00::1]:8080", "fd00::1", 8080},
	} {
		r := Route{Host: "model", Port: 80, Upstream: c.up}
		if n, p := r.upstreamTarget(); n != c.name || p != c.port {
			t.Errorf("%q: got %s %d, want %s %d", c.up, n, p, c.name, c.port)
		}
		if err := r.validUpstream(); err != nil {
			t.Errorf("%q: %v", c.up, err)
		}
	}
	if err := (Route{Host: "model", Port: 80, Upstream: "server.example:http"}).validUpstream(); err == nil {
		t.Error("a port that isn't a number: want an error")
	}

	old := lookupHost
	defer func() { lookupHost = old }()
	lookupHost = func(n string) ([]string, error) {
		if n != "server.example" {
			t.Errorf("looked up %q, want the upstream's name without its port", n)
		}
		return []string{"100.64.0.7"}, nil
	}
	r := Route{Host: "model", Port: 80, Upstream: "server.example:8080"}
	if up, err := Upstream(r); err != nil || up != "100.64.0.7:8080" {
		t.Errorf("Upstream: %q %v", up, err)
	}
	if !UpstreamAnswered("100.64.0.7:8080", r) || UpstreamAnswered("100.64.0.7:80", r) {
		t.Error("a forwarder is current when it dials the upstream's port, not the route's")
	}
}
