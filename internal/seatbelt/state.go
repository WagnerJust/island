package seatbelt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// StateRoot is where island keeps runtime state: $XDG_STATE_HOME/island,
// else ~/.local/state/island.
func StateRoot() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "island"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "island"), nil
}

// record is a running session's state file, seatbelt/<pid>.json. Run writes
// it at start and removes it at exit; Sessions removes the ones whose process
// is gone, so a crashed run doesn't show forever.
type record struct {
	Island  string    `json:"island"`
	PID     int       `json:"pid"`
	Cwd     string    `json:"cwd"`
	Started time.Time `json:"started"`
	// ProcStart is ps's lstart for PID when the record was written. A pid
	// the kernel has since given to another process won't match it.
	ProcStart string `json:"procStart"`
	Log       string `json:"log"`
}

func sessionsDir() (string, error) {
	root, err := StateRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "seatbelt"), nil
}

// register writes this process's record and returns its path.
func register(r record) (string, error) {
	dir, err := sessionsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	r.ProcStart = procStart(r.PID)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, strconv.Itoa(r.PID)+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	return path, os.Rename(tmp, path)
}

// procStart is the process's start time as ps prints it, or "" if ps can't
// say (the process is gone).
func procStart(pid int) string {
	out, err := exec.Command("/bin/ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// running reports whether r's process is still the one that wrote it.
func running(r record) bool {
	if r.PID <= 0 {
		return false
	}
	if err := syscall.Kill(r.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if r.ProcStart == "" {
		return true // couldn't tell at start; the pid is alive, so trust it
	}
	return procStart(r.PID) == r.ProcStart
}

// Sessions lists the running seatbelt sessions on this machine, and reaps
// the records of sessions that died without removing theirs.
func (backend) Sessions() ([]island.Session, error) {
	dir, err := sessionsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []island.Session
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var r record
		if err := json.Unmarshal(b, &r); err != nil || !running(r) {
			os.Remove(path)
			continue
		}
		out = append(out, island.Session{
			Island: r.Island, ID: strconv.Itoa(r.PID), Isolation: "seatbelt", Engine: "seatbelt",
			Cwd: r.Cwd, Started: r.Started,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out, nil
}

// sessionTag is what the profile attaches to every denial of one session. It
// is unique per run, and plain enough to sit inside a log predicate string.
func sessionTag(name string, pid int, started time.Time) string {
	return fmt.Sprintf("island-session:%s:%d:%d", name, pid, started.Unix())
}
