package island

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The session record: what the audit found, written where a script can read
// it without scraping a terminal (ADR 0006, addendum 2026-11-22). Its path
// scheme and fields are an interface, stable within RecordFormat:
//
//	<StateDir>/sessions/<session id>.audit.json   one per finished session
//	<StateDir>/by-cwd/<sha256 of the cwd>.json    the latest one per directory
//
// The id is the one `island ps` shows. The cwd is the directory island was
// started in, as the shell's `pwd` printed it: the hash is lowercase hex of
// its bytes, `printf %s "$PWD" | sha256sum`. When that spelling has links in
// it, the real path gets a copy too. Both are whole-file replacements
// (temp file and rename), so a reader sees an old record or a new one,
// never part of one.

// RecordFormat is the session record's format version. A field is never
// removed or changes meaning within one; a new field may appear.
const RecordFormat = 1

// maxRecordFindings bounds the findings one record lists; FindingCount
// keeps the true total, and stderr lists them all.
const maxRecordFindings = 1000

// Record is one finished session and its audit.
type Record struct {
	Format    int    `json:"format"`
	Island    string `json:"island"`
	Isolation string `json:"isolation"`
	Engine    string `json:"engine"`
	Session   string `json:"session"`
	// Cwd is the directory island was started in, mounted or not.
	Cwd string `json:"cwd"`
	// Scope is the write scope the audit compared: Cwd when it is mounted
	// read-write, and each read-write mount's source, as real paths.
	Scope   []string  `json:"scope"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	// SessionExit is the session command's own exit status, 128+n for a
	// signal.
	SessionExit int         `json:"sessionExit"`
	Audit       RecordAudit `json:"audit"`
	// Exit is the status island itself exited with.
	Exit int `json:"exit"`
}

// RecordAudit is how far the audit got and what it found.
type RecordAudit struct {
	// Status is complete; early, when the session was still running after
	// its client exited (a detached session), which is also a finding; or
	// skipped, when there was no write scope to audit.
	Status   string    `json:"status"`
	Reason   string    `json:"reason,omitempty"`
	Findings []Finding `json:"findings"`
	// FindingCount is every finding, Findings holds at most
	// maxRecordFindings of them.
	FindingCount int `json:"findingCount"`
}

// CwdKey is the by-cwd file name for dir.
func CwdKey(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:]) + ".json"
}

// sessionRecordFile is the per-session record's name.
func sessionRecordFile(session string) string { return session + ".audit.json" }

// WriteRecord writes r under the state dir: its own file, then the by-cwd
// copies. It prunes the state dir first, as every session start does.
func WriteRecord(stateDir string, r *Record) error {
	pruneState(stateDir, time.Now())
	if r.Audit.Findings == nil {
		r.Audit.Findings = []Finding{}
	}
	if r.Scope == nil {
		r.Scope = []string{}
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := writeRecordFile(filepath.Join(stateDir, "sessions"), sessionRecordFile(r.Session), b); err != nil {
		return err
	}
	keys := []string{r.Cwd}
	if real := realPath(r.Cwd); real != r.Cwd {
		keys = append(keys, real)
	}
	for _, k := range keys {
		if err := writeRecordFile(filepath.Join(stateDir, "by-cwd"), CwdKey(k), b); err != nil {
			return err
		}
	}
	return nil
}

// writeRecordFile replaces dir/name with b, 0600, creating dir 0700.
func writeRecordFile(dir, name string, b []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, name), b, 0o600)
}

// ErrNoRecord is what FindRecord returns when nothing was recorded.
var ErrNoRecord = errors.New("no session record")

// FindRecord reads the record sel names: "" for the current directory, a
// session id, or a directory. An id is tried first unless sel has a slash
// in it or is "." or "..".
func (s *Island) FindRecord(sel string) (*Record, string, error) {
	dir, err := s.StateDir()
	if err != nil {
		return nil, "", err
	}
	if sel != "" && sel != "." && sel != ".." && !strings.ContainsRune(sel, filepath.Separator) {
		p := filepath.Join(dir, "sessions", sessionRecordFile(sel))
		if r, err := readRecord(p); !errors.Is(err, fs.ErrNotExist) {
			return r, p, err
		}
	}
	cwd := sel
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return nil, "", err
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, "", err
	}
	for _, k := range []string{abs, realPath(abs)} {
		p := filepath.Join(dir, "by-cwd", CwdKey(k))
		r, err := readRecord(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return r, p, err
	}
	what := "for " + abs
	if sel != "" && sel == filepath.Base(sel) {
		what = "for a session " + sel + " or for " + abs
	}
	return nil, "", fmt.Errorf("%w %s (island %s, %s): a session that never started, is still running, or was killed before its audit leaves none",
		ErrNoRecord, what, s.Name, dir)
}

func readRecord(p string) (*Record, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if r.Format > RecordFormat {
		return nil, fmt.Errorf("%s: record format %d is newer than this island reads (%d)", p, r.Format, RecordFormat)
	}
	return &r, nil
}

// WriteText writes r for a person: the session, then each finding as stderr
// lists it, from the structured fields, so without the values stderr quotes.
func (r *Record) WriteText(w io.Writer) {
	fmt.Fprintf(w, "island %s, session %s (%s, %s)\n", r.Island, r.Session, r.Isolation, r.Engine)
	fmt.Fprintf(w, "  in %s\n", r.Cwd)
	fmt.Fprintf(w, "  %s to %s\n", r.Started.Local().Format("2006-01-02 15:04:05"), r.Ended.Local().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(w, "  the session exited %d; island exited %d\n", r.SessionExit, r.Exit)
	switch {
	case r.Audit.Status == "skipped":
		fmt.Fprintf(w, "audit: skipped: %s\n", r.Audit.Reason)
		return
	case r.Audit.FindingCount == 0:
		fmt.Fprintf(w, "audit: %s, no findings\n", r.Audit.Status)
		return
	}
	fmt.Fprintf(w, "audit: %s, %d finding(s): review them before running git, direnv, just, make or an editor there.\n", r.Audit.Status, r.Audit.FindingCount)
	for _, f := range r.Audit.Findings {
		fmt.Fprintf(w, "  %s\n      %s\n", f.Path, f.Text())
	}
	if n := r.Audit.FindingCount - len(r.Audit.Findings); n > 0 {
		fmt.Fprintf(w, "  ... and %d more, listed only on the session's stderr\n", n)
	}
}

// Text is a finding in words, from its structured fields only.
func (f Finding) Text() string {
	switch f.Kind {
	case "file":
		t := f.Change + ": " + f.Why
		if f.Link != "" {
			t += " (a link to " + f.Link + ")"
		}
		return t
	case "git-config":
		t := "git config " + f.Key + " (" + f.Why
		if f.Via != "" {
			t += "; from " + f.Via
		}
		return t + ")"
	case "script":
		return fmt.Sprintf("%s script %q (%s)", f.Change, f.Key, f.Why)
	case "unreadable":
		if f.Why != "" {
			return f.Why + " can't be read, so it can't be audited: " + f.Error
		}
		return "can't be read, so it can't be audited: " + f.Error
	case "still-running":
		return "the session is still running (detached?), so this audit is not its last word"
	}
	return f.Kind
}
