package seatbelt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LogCommand is macOS's unified log tool. The kernel reports every Seatbelt
// denial there, and the profile's tag ties each report to its session.
const LogCommand = "/usr/bin/log"

// tap follows the unified log for one session's denials while it runs.
//
// `log stream` takes a moment to go live and says nothing when it has, so
// the tap proves it with a canary: a tagged write the profile denies, run
// under the session's own profile. Once the canary's report arrives the tap
// is live. At the end a second canary marks the point by which everything
// the session did has been delivered.
type tap struct {
	cmd     *exec.Cmd
	canary  string // a path under the host's temp dir, which the profile denies
	profile string
	sink    func(t time.Time, verdict, dest, detail string)

	mu     sync.Mutex
	seen   int // canary reports received
	notify chan struct{}
	done   chan struct{}
}

// startTap starts following tag's reports and waits until it is live. On
// error the session runs untapped and says so.
func startTap(tag, profile string, sink func(t time.Time, verdict, dest, detail string)) (*tap, error) {
	if _, err := os.Stat(LogCommand); err != nil {
		return nil, err
	}
	pred := fmt.Sprintf(`sender == "Sandbox" AND eventMessage CONTAINS "%s"`, tag)
	c := exec.Command(LogCommand, "stream", "--style", "ndjson", "--predicate", pred)
	// Its own process group, so a ^C meant for the session doesn't stop the
	// tap before the session's last reports are in.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	t := &tap{cmd: c, profile: profile, sink: sink, notify: make(chan struct{}, 1), done: make(chan struct{}),
		canary: filepath.Join(os.TempDir(), fmt.Sprintf("island-canary-%d", os.Getpid()))}
	go t.read(bufio.NewScanner(out))
	if !t.await(1, 5*time.Second) {
		t.stop()
		return nil, fmt.Errorf("the unified log didn't deliver this session's reports within 5s")
	}
	return t, nil
}

// await fires canaries until n canary reports have arrived, or the timeout.
func (t *tap) await(n int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c := exec.Command(SandboxExec, "-f", t.profile, "/usr/bin/touch", t.canary)
		c.Env = []string{} // under the session's profile, so none of the host's environment
		c.Run()
		os.Remove(t.canary) // only there if the profile let it through
		select {
		case <-t.notify:
		case <-time.After(400 * time.Millisecond):
		}
		t.mu.Lock()
		got := t.seen
		t.mu.Unlock()
		if got >= n {
			return true
		}
	}
	return false
}

// Close waits for the session's last reports to arrive, then stops.
func (t *tap) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	n := t.seen + 1
	t.mu.Unlock()
	t.await(n, 3*time.Second)
	t.stop()
}

func (t *tap) stop() {
	t.cmd.Process.Kill()
	t.cmd.Wait()
	<-t.done
}

func (t *tap) read(sc *bufio.Scanner) {
	defer close(t.done)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e struct {
			Timestamp    string `json:"timestamp"`
			EventMessage string `json:"eventMessage"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.EventMessage == "" {
			continue // the "Filtering the log data" banner
		}
		ts, err := time.Parse("2006-01-02 15:04:05.000000-0700", e.Timestamp)
		if err != nil {
			ts = time.Now()
		}
		if strings.Contains(e.EventMessage, filepath.Base(t.canary)) {
			t.mu.Lock()
			t.seen++
			t.mu.Unlock()
			select {
			case t.notify <- struct{}{}:
			default:
			}
			continue
		}
		if d, ok := parseDenial(e.EventMessage); ok && strings.HasPrefix(d.op, "network") {
			dest, detail := d.describe()
			t.sink(ts, "block", dest, detail)
		}
	}
}

// denial is one kernel Seatbelt report:
//
//	Sandbox: curl(73054) deny(1) network-outbound remote:*:443
//	3 duplicate reports for Sandbox: ls(73018) deny(1) file-read-data /Users/x/.ssh
//
// followed, on its own line, by the profile's message.
type denial struct {
	proc, pid, op, object string
	repeats               string
}

var denialRE = regexp.MustCompile(`^(?:(\d+) duplicate reports? for )?Sandbox: (.+)\((\d+)\) deny\(\d+\) (\S+)(?: (.*))?$`)

func parseDenial(msg string) (denial, bool) {
	first, _, _ := strings.Cut(msg, "\n")
	m := denialRE.FindStringSubmatch(strings.TrimSpace(first))
	if m == nil {
		return denial{}, false
	}
	return denial{repeats: m[1], proc: m[2], pid: m[3], op: m[4], object: m[5]}, true
}

// describe turns a network denial into a log line's dest and detail.
func (d denial) describe() (dest, detail string) {
	who := d.proc + "(" + d.pid + ")"
	switch {
	case strings.HasSuffix(d.object, "/mDNSResponder"):
		dest, detail = "dns", "name lookup by "+who+"; names resolve only through the proxy"
	case strings.HasPrefix(d.object, "remote:"):
		dest = strings.TrimPrefix(d.object, "remote:")
		detail = "direct connect by " + who + ", bypassing the proxy"
		if strings.HasPrefix(dest, "*:") {
			detail += " (macOS doesn't log the address)"
		}
	case strings.HasPrefix(d.object, "local:"):
		dest, detail = strings.TrimPrefix(d.object, "local:"), d.op+" by "+who
	default:
		dest, detail = d.object, d.op+" by "+who
	}
	if dest == "" {
		dest = "-"
	}
	if d.repeats != "" {
		detail += ", " + d.repeats + " more like it"
	}
	return dest, detail
}
