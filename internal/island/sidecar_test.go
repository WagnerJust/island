package island

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A real sidecar capture (Docker Desktop, arm64), from a session that ran
// curl to https://1.1.1.1, https://example.com, http://203.0.113.10,
// http://homeserver (a route) and https://9.9.9.9, in that order. It holds
// four SYNs and the lookups of example.com (A and AAAA, each logged twice)
// and homeserver. The route's name and address were rewritten in place, same
// lengths, with the IPv4 header checksums and the (offload-partial) TCP and
// UDP checksums recomputed to match.
const sidecarPcap = `
1MOyoQIABAAAAAAAAAAAAAAABADvAAAAtjr5agtdBABsAAAAbAAAAAIAAAcIAAEACAADAAUACgAA
AAAACAAFAAAAAAsIAAsAAAAB9QgADgAAAAAUQAAJAEUAADzsakAAQAY7pMCoUAMBAQEBrg4Bu4tx
YbwAAAAAoAL68BLcAAACBAW0BAIICmsnCSUAAAAAAQMDB7Y6+WrodgQAbAAAAGwAAAACAAAHCAAB
AAgAAwAFAAoAAAAAAAgABQAAAAABCAALAAAAAfUIAA4AAAAAFD0ACQBFAAA5zetAAEARbrx/AAAB
fwAAC474wioAJf5CeWwBAAABAAAAAAAAB2V4YW1wbGUDY29tAAABAAEvc3m2Ovlqc4IEAGwAAABs
AAAAAgAABwgAAQAIAAMABQAKAAAAAAAIAAUAAAAAAQgACwAAAAH1CAAOAAAAABQ9AAkARQAAOc3s
QABAEW67fwAAAX8AAAuO+MIqACX+QtpvAQAAAQAAAAAAAAdleGFtcGxlA2NvbQAAHAABL3N5tjr5
aqmCBABsAAAAbAAAAAIAAAcIAAEACAADAAUACgAAAAAACAAFAAAAAAEIAAsAAAAB9QgADgAAAAAU
PQAJAEUAADnN7UAAQBFuun8AAAF/AAALjvjCKgAl/kJ5bAEAAAEAAAAAAAAHZXhhbXBsZQNjb20A
AAEAAS9zebY6+WreggQAbAAAAGwAAAACAAAHCAABAAgAAwAFAAoAAAAAAAgABQAAAAABCAALAAAA
AfUIAA4AAAAAFD0ACQBFAAA5ze5AAEARbrl/AAABfwAAC474wioAJf5C2m8BAAABAAAAAAAAB2V4
YW1wbGUDY29tAAAcAAEvc3m2Ovlqr40EAGwAAABsAAAAAgAABwgAAQAIAAMABQAKAAAAAAAIAAUA
AAAACwgACwAAAAH1CAAOAAAAABRAAAkARQAAPE6lQABABp9gwKhQA8sAcQqmTgBQSf8YhwAAAACg
AvrwTOUAAAIEBbQEAggKfC90xQAAAAABAwMHtjr5akKiBABoAAAAaAAAAAIAAAcIAAEACAADAAUA
CgAAAAAACAAFAAAAAAEIAAsAAAAB9QgADgAAAAAUPAAJAEUAADhmgkAAQBHWJn8AAAF/AAALn+zC
KgAk/kGymQEAAAEAAAAAAAAKaG9tZXNlcnZlcgAAAQABtjr5aoeiBABoAAAAaAAAAAIAAAcIAAEA
CAADAAUACgAAAAAACAAFAAAAAAEIAAsAAAAB9QgADgAAAAAUPAAJAEUAADhmg0AAQBHWJX8AAAF/
AAALn+zCKgAk/kFAngEAAAEAAAAAAAAKaG9tZXNlcnZlcgAAHAABtjr5amnxBABsAAAAbAAAAAIA
AAcIAAEACAADAAUACgAAAAAACAAFAAAAAAsIAAsAAAAB9QgADgAAAAAUQAAJAEUAADwYuUAAQAb/
RcCoUAMJCQkJmqwBu8e4hNgAAAAAoAL68CLsAAACBAW0BAIICnQ98EsAAAAAAQMDBw==
`

func TestParseNflogPcap(t *testing.T) {
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(sidecarPcap, "\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	bs := ParseNflogPcap("island-r3sc-2116", b)
	var got []string
	for _, x := range bs {
		got = append(got, x.Dest+" "+x.Detail)
	}
	want := []string{
		"1.1.1.1:443 sidecar: tcp",
		"example.com sidecar: looked up, and no route has that name",
		"203.0.113.10:80 sidecar: tcp",
		"homeserver sidecar: looked up, and no route has that name",
		"9.9.9.9:443 sidecar: tcp",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if ts := bs[0].Time.Format(time.RFC3339Nano); ts != "2026-11-15T04:53:10.285963Z" || bs[0].Session != "island-r3sc-2116" {
		t.Errorf("first: %s %s", ts, bs[0].Session)
	}
	// The route's own lookup goes; the rest stay.
	kept := dropRouteLookups(bs, []Route{{Host: "homeserver", Port: 80}})
	if len(kept) != 4 || kept[3].Dest != "9.9.9.9:443" {
		t.Errorf("dropRouteLookups: %+v", kept)
	}
	// A file being written ends mid-record; what came before still counts.
	if n := len(ParseNflogPcap("s", b[:len(b)-10])); n != 4 {
		t.Errorf("cut short: %d attempts, want 4", n)
	}
	if ParseNflogPcap("s", b[:24]) != nil || ParseNflogPcap("s", []byte("not a pcap file at all, no")) != nil {
		t.Error("empty or foreign files must yield nothing")
	}
}

func TestDropRouteLookupsSearchDomains(t *testing.T) {
	look := func(session, name string) Blocked {
		return Blocked{Session: session, Dest: name, Detail: "sidecar: looked up, and no route has that name"}
	}
	in := []Blocked{
		look("a", "example.com"),
		look("a", "example.com.corp.example"), // the same lookup with a search domain
		look("b", "example.com"),              // another session's own
		look("a", "homeserver.home.example"),  // a route's name with a search domain
		{Session: "a", Dest: "1.1.1.1:443", Detail: "sidecar: tcp"},
	}
	out := dropRouteLookups(in, []Route{{Host: "Homeserver", Port: 80}})
	var got []string
	for _, b := range out {
		got = append(got, b.Session+" "+b.Dest)
	}
	if strings.Join(got, ",") != "a example.com,b example.com,a 1.1.1.1:443" {
		t.Errorf("got %v", got)
	}
}

func TestStaleSidecar(t *testing.T) {
	for _, c := range []struct {
		kind, state string
		running     bool
		age         time.Duration
		want        bool
	}{
		{"session", "running", true, time.Hour, false},         // its session is still going
		{"session", "running", false, 10 * time.Second, false}, // its session hasn't started yet
		{"session", "running", false, 3 * time.Minute, true},   // its watcher died
		{"session", "exited", true, time.Second, true},
		{"check", "running", false, 5 * time.Minute, false}, // a check in progress
		{"check", "running", false, 20 * time.Minute, true},
	} {
		if got := staleSidecar(c.kind, c.state, c.running, c.age); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

func TestPruneState(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 15, 4, 0, 0, 0, time.UTC)
	write := func(rel string, size int, age time.Duration) string {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, now.Add(-age), now.Add(-age))
		return p
	}
	old := write("sessions/island-x-1.log", 10, 31*24*time.Hour)
	oldFwd := write("forwarders/island-x-fwd-a-80-1.log", 10, 40*24*time.Hour)
	recent := write("sessions/island-x-2.pcap", 10, 29*24*time.Hour)
	// Over the total, files go oldest first, whatever their size, until the
	// rest fit: the 29-day-old one, then the oldest big one.
	big1 := write("forwarders/island-x-fwd-a-80-2.log", 30<<20, 3*time.Hour)
	big2 := write("forwarders/island-x-fwd-a-80-3.log", 30<<20, 2*time.Hour)
	big3 := write("sessions/island-x-3.pcap", 30<<20, time.Hour)
	write("sessions/unrelated/keep", 1, 90*24*time.Hour) // not a direct file of the dir

	removed := pruneState(dir, now)
	gone := map[string]bool{}
	for _, p := range removed {
		gone[p] = true
	}
	for p, want := range map[string]bool{old: true, oldFwd: true, recent: true, big1: true, big2: false, big3: false} {
		if gone[p] != want {
			t.Errorf("%s: removed %v, want %v", filepath.Base(p), gone[p], want)
		}
		if _, err := os.Stat(p); (err == nil) == want {
			t.Errorf("%s: on disk %v", filepath.Base(p), err == nil)
		}
	}
	if len(removed) != 4 {
		t.Errorf("removed %v", removed)
	}
}

func TestArchiveKeepsTail(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &Island{Name: "x", Config: Config{Isolation: "container"}}
	big := strings.Repeat("2026/11/15 03:03:56.445930 socat[1] N listening on AF=2 0.0.0.0:80\n", (maxStateFile/60)+1000)
	if err := s.ArchiveForwarderLog("island-x-fwd-homeserver-80", ForwarderLog{Host: "homeserver", Up: map[int]string{80: "1.2.3.4:80"}, Text: big + socatLog}); err != nil {
		t.Fatal(err)
	}
	dir, _ := s.StateDir()
	ps, _ := filepath.Glob(filepath.Join(dir, "forwarders", "*.log"))
	fi, err := os.Stat(ps[0])
	if err != nil || fi.Size() > maxStateFile {
		t.Fatalf("archive is %d bytes, bound %d (%v)", fi.Size(), maxStateFile, err)
	}
	ls, _ := s.ArchivedForwarderLogs()
	if len(ls) != 1 || len(ParseSocat(ls[0].Text)) != 2 || !strings.HasPrefix(ls[0].Text, "2026/") {
		t.Errorf("the tail must keep the newest connections, from a line start")
	}
}

func TestRunArgsSidecar(t *testing.T) {
	s := &Island{Name: "x", Config: Config{Image: "island-x", Isolation: "container", Cwd: "none"}}
	plain, err := s.RunArgs([]string{"bash"}, false, "/tmp/w")
	if err != nil {
		t.Fatal(err)
	}
	joined, err := s.runArgs([]string{"bash"}, false, "/tmp/w", "island-x-1-net")
	if err != nil {
		t.Fatal(err)
	}
	if p, j := strings.Join(plain, " "), strings.Join(joined, " "); !strings.Contains(p, "--network island-x ") ||
		!strings.Contains(j, "--network container:island-x-1-net ") || strings.Contains(j, "--network island-x ") {
		t.Errorf("plain: %s\njoined: %s", p, j)
	}
}
