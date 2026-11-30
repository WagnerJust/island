package seatbelt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Real kernel reports, copied from `log show` on macOS 27.
func TestParseDenial(t *testing.T) {
	for msg, want := range map[string][2]string{
		"Sandbox: curl(73054) deny(1) network-outbound remote:*:443\nisland-session:x:1:2": {"*:443", "direct connect by curl(73054), bypassing the proxy (macOS doesn't log the address)"},
		"Sandbox: curl(73055) deny(1) network-outbound /private/var/run/mDNSResponder\nt":  {"dns", "name lookup by curl(73055); names resolve only through the proxy"},
		"3 duplicate reports for Sandbox: node(9) deny(1) network-outbound remote:*:80":    {"*:80", "direct connect by node(9), bypassing the proxy (macOS doesn't log the address), 3 more like it"},
	} {
		d, ok := parseDenial(msg)
		if !ok {
			t.Fatalf("parseDenial(%q) failed", msg)
		}
		dest, detail := d.describe()
		if dest != want[0] || detail != want[1] {
			t.Errorf("%q:\n got %q %q\nwant %q %q", msg, dest, detail, want[0], want[1])
		}
	}
	d, ok := parseDenial("Sandbox: ls(73018) deny(1) file-read-data /Users/alice/.ssh\ntag")
	if !ok || d.op != "file-read-data" || d.object != "/Users/alice/.ssh" {
		t.Errorf("file denial parsed as %+v, %v", d, ok)
	}
	if _, ok := parseDenial("Filtering the log data using ..."); ok {
		t.Error("banner parsed as a denial")
	}
}

func TestProfileTagsEveryDeny(t *testing.T) {
	got := Profile(Policy{ProxyPort: 1, DenyRead: []string{"/Users/x"}, Tag: "island-session:t:1:2"})
	denies := strings.Count(got, "(deny ")
	if tags := strings.Count(got, `(with message "island-session:t:1:2")`); denies != 7 || tags != denies {
		t.Errorf("%d deny rules, %d tagged; want 7 and 7:\n%s", denies, tags, got)
	}
	if strings.Contains(Profile(Policy{ProxyPort: 1}), "with message") {
		t.Error("no tag asked for, but the profile has one")
	}
}

func TestLogsBoundedPrunedAndMerged(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t0 := time.Date(2026, 11, 14, 19, 0, 0, 0, time.UTC)

	a, err := openLog("lt", 100, t0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := openLog("lt", 200, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	a.add(t0.Add(1*time.Minute), "allow", "homeserver:80", "CONNECT via 1.2.3.4:80")
	b.add(t0.Add(2*time.Minute), "block", "example.com:443", "CONNECT: not a route")
	a.add(t0.Add(3*time.Minute), "block", "*:443", "direct connect by curl(1)")
	a.Close()
	b.Close()

	s := &island.Island{Name: "lt"}
	var out bytes.Buffer
	if err := (backend{}).Logs(s, t0.Add(90*time.Second), &out); err != nil {
		t.Fatal(err)
	}
	want := island.LogLine(t0.Add(2*time.Minute), "200", "block", "example.com:443", "CONNECT: not a route") + "\n" +
		island.LogLine(t0.Add(3*time.Minute), "100", "block", "*:443", "direct connect by curl(1)") + "\n"
	if out.String() != want {
		t.Errorf("Logs since 19:01:30:\n%s\nwant:\n%s", out.String(), want)
	}

	// The size bound: past it, events are counted, not written.
	c, _ := openLog("lt", 300, t0.Add(2*time.Second))
	big := strings.Repeat("x", 1<<20)
	for i := 0; i < 6; i++ {
		c.add(t0, "allow", "h:1", big)
	}
	if dropped := c.Close(); dropped != 3 {
		t.Errorf("dropped %d of 6 one-MiB events, want 3", dropped)
	}
	if fi, _ := os.Stat(c.Path()); fi.Size() > maxLogBytes {
		t.Errorf("log grew to %d bytes", fi.Size())
	}

	// The count bound: opening one more session prunes to keepLogs.
	dir, _ := logsDir("lt")
	for i := 0; i < keepLogs+5; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("20200101T0000%02dZ-1.log", i)), nil, 0o600)
	}
	old := filepath.Join(dir, "19990101T000000Z-1.log")
	os.WriteFile(old, nil, 0o600)
	os.Chtimes(old, t0.Add(-60*24*time.Hour), t0.Add(-60*24*time.Hour))
	d, _ := openLog("lt", 400, time.Now())
	d.Close()
	if n := len(logFiles(dir)); n != keepLogs {
		t.Errorf("%d log files after pruning, want %d", n, keepLogs)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the oldest file survived pruning")
	}
}

func TestSessionsReapsDeadRecords(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now().Truncate(time.Second)
	live, err := register(record{Island: "me", PID: os.Getpid(), Cwd: "/w", Started: now})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := sessionsDir()
	// A pid that is alive but isn't the process that wrote the record.
	reused, _ := json.Marshal(record{Island: "reused", PID: 1, Started: now, ProcStart: "Thu Jan  1 00:00:00 1970"})
	os.WriteFile(filepath.Join(dir, "1.json"), reused, 0o600)
	gone, _ := json.Marshal(record{Island: "gone", PID: 999999, Started: now})
	os.WriteFile(filepath.Join(dir, "999999.json"), gone, 0o600)

	ss, err := (backend{}).Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 || ss[0].Island != "me" || ss[0].Isolation != "seatbelt" || ss[0].Cwd != "/w" || !ss[0].Started.Equal(now) {
		t.Fatalf("Sessions = %+v, want only this process", ss)
	}
	for _, f := range []string{"1.json", "999999.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s wasn't reaped", f)
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Error("the live record was removed")
	}
}
