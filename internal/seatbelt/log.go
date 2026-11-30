package seatbelt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Bounds on the connection logs. A session's file stops growing at
// maxLogBytes; an island keeps at most keepLogs session files, none older
// than keepLogAge. Pruning happens when a session starts.
const (
	maxLogBytes = 4 << 20
	keepLogs    = 50
	keepLogAge  = 30 * 24 * time.Hour
)

// logsDir is logs/<island>/ under StateRoot.
func logsDir(name string) (string, error) {
	root, err := StateRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "logs", name), nil
}

// connLog is one session's log file: one island.LogLine per event, in the
// order the events happened. Safe for concurrent use.
type connLog struct {
	mu      sync.Mutex
	f       *os.File
	path    string
	session string
	size    int64
	dropped int
}

// openLog prunes the island's old logs and creates this session's file,
// named so that lexical order is start order.
func openLog(name string, pid int, started time.Time) (*connLog, error) {
	dir, err := logsDir(name)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	prune(dir, time.Now())
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.log", started.UTC().Format("20060102T150405Z"), pid))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &connLog{f: f, path: path, session: fmt.Sprint(pid)}, nil
}

// add records one event. Past the size bound it only counts.
func (l *connLog) add(t time.Time, verdict, dest, detail string) {
	if l == nil {
		return
	}
	line := island.LogLine(t, l.session, verdict, dest, detail) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil || l.size+int64(len(line)) > maxLogBytes {
		l.dropped++
		return
	}
	n, _ := l.f.WriteString(line)
	l.size += int64(n)
}

// Path is the log file's path, "" for no log.
func (l *connLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Close closes the file and reports how many events didn't fit.
func (l *connLog) Close() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
	return l.dropped
}

// prune deletes session logs past the age or count bound, oldest first.
func prune(dir string, now time.Time) {
	files := logFiles(dir)
	for i, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		if len(files)-i > keepLogs-1 || now.Sub(fi.ModTime()) > keepLogAge {
			os.Remove(f)
		}
	}
}

// logFiles lists an island's session logs, oldest first.
func logFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".log") && e.Type().IsRegular() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// Logs writes the island's recorded events since a time, oldest first.
//
// Each session's file holds the proxy's decisions (allowed routes, refused
// destinations) and the network attempts Seatbelt denied outright (a
// direct connect, a DNS lookup), taken from the kernel's sandbox reports. Those
// carry only the port: macOS writes the address as "*". File and IPC denials
// aren't connections and aren't listed; Logs says where to find them.
func (backend) Logs(s *island.Island, since time.Time, w io.Writer) error {
	dir, err := logsDir(s.Name)
	if err != nil {
		return err
	}
	files := logFiles(dir)
	if len(files) == 0 {
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "island: no seatbelt sessions of %s recorded in %s\n", s.Name, dir)
			return nil
		}
	}
	type ev struct {
		t    time.Time
		line string
	}
	var evs []ev
	for _, f := range files {
		if fi, err := os.Stat(f); err != nil || fi.ModTime().Before(since) {
			continue // nothing written since
		}
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			line := sc.Text()
			ts, _, _ := strings.Cut(line, "  ")
			t, err := time.Parse(time.RFC3339, ts)
			if err != nil || t.Before(since) {
				continue
			}
			evs = append(evs, ev{t, line})
		}
		fh.Close()
	}
	// Sessions overlap, so merge their files by time.
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].t.Before(evs[j].t) })
	for _, e := range evs {
		if _, err := fmt.Fprintln(w, e.line); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "island: seatbelt logs proxy decisions and denied network attempts (port only; macOS hides the address).\n"+
		"  File and IPC denials: log show --predicate 'sender == \"Sandbox\" AND eventMessage CONTAINS \"island-session:%s:\"'\n", s.Name)
	return nil
}
