package island

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Captured from a docker forwarder at socat -d -d, with -lu's microseconds
// added: one connection that reached its upstream and one that didn't.
const socatLog = `2026/11/15 03:03:56.445930 socat[1] N listening on AF=2 0.0.0.0:80
2026/11/15 03:03:57.948917 socat[1] N accepting connection from AF=2 192.168.80.4:48646 on AF=2 192.168.80.2:80
2026/11/15 03:03:57.949331 socat[1] N forked off child process 7
2026/11/15 03:03:57.949336 socat[1] N listening on AF=2 0.0.0.0:80
2026/11/15 03:03:57.949346 socat[7] N opening connection to 203.0.113.10:80
2026/11/15 03:03:57.961491 socat[7] N successfully connected to 203.0.113.10:80
2026/11/15 03:03:57.968706 socat[7] N exiting with status 0
2026/11/15 03:03:58.971555 socat[1] N accepting connection from AF=2 192.168.80.5:60236 on AF=2 192.168.80.2:80
2026/11/15 03:03:58.971657 socat[1] N forked off child process 8
2026/11/15 03:04:00.978231 socat[8] W connecting to AF=2 203.0.113.10:80: Operation timed out
2026/11/15 03:04:00.978256 socat[8] E TCP:203.0.113.10:80: Operation in progress
`

func TestParseSocat(t *testing.T) {
	cs := ParseSocat(socatLog)
	if len(cs) != 2 {
		t.Fatalf("want 2 connections, got %+v", cs)
	}
	if c := cs[0]; c.Src != "192.168.80.4" || c.Port != 80 || !c.OK || c.Time.Format(time.RFC3339Nano) != "2026-11-15T03:03:57.948917Z" {
		t.Errorf("first: %+v", c)
	}
	if c := cs[1]; c.Src != "192.168.80.5" || c.OK || c.Outcome != "TCP:203.0.113.10:80: Operation in progress" {
		t.Errorf("second: %+v", c)
	}
}

func TestParseSessionLog(t *testing.T) {
	text := "start 2026-11-15T03:11:17.1Z island-x-1 192.168.129.4\n" +
		"block 2026-11-15T03:11:18.2Z island-block IN= OUT=eth0 SRC=192.168.129.4 DST=1.1.1.1 LEN=60 PROTO=TCP SPT=36936 DPT=443 SYN UID=501 GID=20\n" +
		// The SYN's retransmission: the same attempt.
		"block 2026-11-15T03:11:19.2Z island-block IN= OUT=eth0 SRC=192.168.129.4 DST=1.1.1.1 LEN=60 PROTO=TCP SPT=36936 DPT=443 SYN UID=501 GID=20\n" +
		"block 2026-11-15T03:11:20Z island-block IN= OUT=eth0 SRC=fd00::4 DST=2606:4700:0000:0000:0000:0000:0000:1111 PROTO=TCP SPT=1 DPT=443 UID=501\n" +
		"garbage\n"
	text += "allow 2026-11-15T03:11:21Z island-allow IN= OUT=eth0 SRC=192.168.129.4 DST=192.168.129.2 PROTO=TCP SPT=40246 DPT=80 SYN UID=501\n" +
		"end 2026-11-15T03:12:00Z\n"
	l := ParseSessionLog("island-x-1", text)
	if len(l.Starts) != 1 || l.Starts[0].Addr != "192.168.129.4" || l.Starts[0].End.IsZero() {
		t.Errorf("starts: %+v", l.Starts)
	}
	if len(l.Blocks) != 2 || l.Blocks[0].Dest != "1.1.1.1:443" || l.Blocks[0].Detail != "firewall: tcp from uid 501" || l.Blocks[1].Dest != "[2606:4700::1111]:443" {
		t.Errorf("blocks: %+v", l.Blocks)
	}
	if l.Sources["192.168.129.4:40246"].Session != "island-x-1" || len(l.Sources) != 1 {
		t.Errorf("sources: %+v", l.Sources)
	}
}

func TestAttribute(t *testing.T) {
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }
	// Three short sessions in a row on one address, as docker hands it out.
	starts := []SessionStart{
		{Time: at("2026-11-15T03:20:12.6Z"), End: at("2026-11-15T03:20:13.1Z"), Session: "s1", Addr: "10.0.0.4"},
		{Time: at("2026-11-15T03:20:13.2Z"), End: at("2026-11-15T03:20:13.6Z"), Session: "s2", Addr: "10.0.0.4"},
		{Time: at("2026-11-15T03:20:13.7Z"), Session: "s3", Addr: "10.0.0.4"}, // still running
		{Time: at("2026-11-15T03:00:00Z"), End: at("2026-11-15T03:01:00Z"), Session: "gone", Addr: "10.0.0.9"},
	}
	for when, want := range map[string]string{
		"2026-11-15T03:20:12.9Z": "s1",
		"2026-11-15T03:20:13.3Z": "s2",
		"2026-11-15T03:20:14Z":   "s3",
		"2026-11-15T05:00:00Z":   "s3",
		"2026-11-15T03:20:12.2Z": "s1", // a skewed clock: just before any start
		"2026-11-15T03:00:00Z":   "",
	} {
		if got := Attribute(starts, "10.0.0.4", at(when), time.Second); got != want {
			t.Errorf("%s: got %q, want %q", when, got, want)
		}
	}
	if got := Attribute(starts, "10.0.0.9", at("2026-11-15T03:30:00Z"), time.Second); got != "" {
		t.Errorf("a session that ended long before must not claim a connection: %q", got)
	}
}

func TestWriteConnLog(t *testing.T) {
	fwds := []ForwarderLog{{Host: "homeserver", Up: map[int]string{80: "203.0.113.10:80"}, Text: socatLog}}
	l := SessionLogs{
		Starts: []SessionStart{{Time: time.Date(2026, 11, 15, 3, 0, 0, 0, time.UTC), Session: "island-demo-1", Addr: "192.168.80.4"}},
		Blocks: []Blocked{{Time: time.Date(2026, 11, 15, 3, 3, 58, 0, time.UTC), Session: "island-demo-1", Dest: "1.1.1.1:443", Detail: "firewall: tcp"}},
	}
	var b bytes.Buffer
	WriteConnLog(&b, time.Time{}, fwds, l, 0)
	want := "2026-11-15T03:03:57Z  island-demo-1  allow  homeserver:80  via 203.0.113.10:80\n" +
		"2026-11-15T03:03:58Z  island-demo-1  block  1.1.1.1:443  firewall: tcp\n" +
		"2026-11-15T03:03:58Z  -  allow  homeserver:80  forwarder could not reach 203.0.113.10:80: TCP:203.0.113.10:80: Operation in progress (from 192.168.80.5)\n"
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
	b.Reset()
	WriteConnLog(&b, time.Date(2026, 11, 15, 3, 3, 58, 500, time.UTC), fwds, l, 0)
	if strings.Count(b.String(), "\n") != 1 {
		t.Errorf("since should leave one line:\n%s", b.String())
	}
	// A firewall's record of the source port beats any start record.
	l.Sources = map[string]Source{"192.168.80.4:48646": {Session: "exact", Time: time.Date(2026, 11, 15, 3, 3, 59, 0, time.UTC)}}
	b.Reset()
	WriteConnLog(&b, time.Time{}, fwds, l, 0)
	if !strings.Contains(b.String(), "2026-11-15T03:03:59Z  exact  allow  homeserver:80") {
		t.Errorf("source match not used:\n%s", b.String())
	}
}

func TestCloseReused(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 11, 15, 3, m, 0, 0, time.UTC) }
	// "crashed" never wrote its end; "next" took its address later.
	out := closeReused([]SessionStart{
		{Time: at(30), Session: "next", Addr: "10.0.0.4"},
		{Time: at(0), Session: "crashed", Addr: "10.0.0.4"},
		{Time: at(10), End: at(12), Session: "other", Addr: "10.0.0.5"},
	})
	if got := Attribute(out, "10.0.0.4", at(40), 0); got != "next" {
		t.Errorf("at 40: %q", got)
	}
	if got := Attribute(out, "10.0.0.4", at(20), 0); got != "crashed" {
		t.Errorf("at 20: %q", got)
	}
	for _, s := range out {
		if s.Session == "crashed" && !s.End.Equal(at(30)) {
			t.Errorf("crashed should end when next starts: %+v", s)
		}
		if s.Session == "other" && !s.End.Equal(at(12)) {
			t.Errorf("other keeps its own end: %+v", s)
		}
	}
}

func TestArchivedForwarderLogs(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &Island{Name: "x", Config: Config{Isolation: "container"}}
	if err := s.ArchiveForwarderLog("island-x-fwd-homeserver-80", ForwarderLog{Host: "homeserver", Up: map[int]string{80: "1.2.3.4:80"}, Text: socatLog}); err != nil {
		t.Fatal(err)
	}
	ls, err := s.ArchivedForwarderLogs()
	if err != nil || len(ls) != 1 || ls[0].Host != "homeserver" || ls[0].Up[80] != "1.2.3.4:80" || len(ParseSocat(ls[0].Text)) != 2 {
		t.Fatalf("%v %+v", err, ls)
	}
	p, err := s.SessionLogPath("island-x-1")
	if err != nil || filepath.Dir(p) != filepath.Join(os.Getenv("XDG_STATE_HOME"), "island", "x", "docker", "sessions") {
		t.Fatal(p, err)
	}
	// Another engine keeps its own records and archived forwarders.
	vm := &Island{Name: "x", Engine: "apple-container", Config: Config{Isolation: "vm"}}
	if ls, _ := vm.ArchivedForwarderLogs(); len(ls) != 0 {
		t.Errorf("apple-container sees docker's archive: %+v", ls)
	}
}

func TestUpLabel(t *testing.T) {
	up := map[int]string{8443: "b:8443", 443: "a:443"}
	if l := UpLabel(up); l != "443>a:443,8443>b:8443" {
		t.Error(l)
	}
	if got := ParseUpLabel("443>a:443,8443>b:8443"); got[443] != "a:443" || got[8443] != "b:8443" {
		t.Error(got)
	}
}
