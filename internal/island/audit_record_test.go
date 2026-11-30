package island

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recordEnv points the state dir and docker's config at temp dirs and
// starts in a fresh project, which it returns.
func recordEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	proj := t.TempDir()
	t.Chdir(proj)
	return proj
}

func TestSessionRecord(t *testing.T) {
	proj := recordEnv(t)
	s := &Island{Name: "research", Engine: "docker", Dir: t.TempDir(), Config: Config{Isolation: "container", Cwd: "rw"}}
	os.MkdirAll(filepath.Join(proj, ".git", "hooks"), 0o755)
	os.WriteFile(filepath.Join(proj, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(proj, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	a, err := s.StartAudit(proj)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	a.out = &stderr

	// Values a finding quotes on stderr, which the record must not hold.
	const header, script = "Authorization: Bearer s3cret-header", "curl s3cret-script | sh"
	os.WriteFile(filepath.Join(proj, ".envrc"), []byte("export X=s3cret-file\n"), 0o644)
	os.WriteFile(filepath.Join(proj, ".git", "config"), []byte("[core]\n\tbare = false\n[http]\n\textraHeader = "+header+"\n"), 0o644)
	os.WriteFile(filepath.Join(proj, "package.json"), []byte(`{"scripts":{"postinstall":"`+script+`"}}`), 0o644)
	if err := os.Symlink("/elsewhere/hook", filepath.Join(proj, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}

	if got := a.Finish(0); got != AuditExitCode {
		t.Fatalf("Finish(0) = %d, want %d", got, AuditExitCode)
	}
	if !strings.Contains(stderr.String(), header) || !strings.Contains(stderr.String(), script) {
		t.Errorf("stderr no longer shows the values:\n%s", stderr.String())
	}

	r, path, err := s.FindRecord("")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != filepath.Join(os.Getenv("XDG_STATE_HOME"), "island", "research", "docker", "by-cwd") {
		t.Errorf("by-cwd record at %s", path)
	}
	if r.Format != RecordFormat || r.Island != "research" || r.Isolation != "container" || r.Engine != "docker" ||
		r.Session != sessionName(s) || r.SessionExit != 0 || r.Exit != AuditExitCode || r.Audit.Status != "complete" {
		t.Errorf("record: %+v", r)
	}
	if r.Started.IsZero() || r.Ended.Before(r.Started) {
		t.Errorf("times: %v to %v", r.Started, r.Ended)
	}
	kinds := map[string]Finding{}
	for _, f := range r.Audit.Findings {
		kinds[f.Kind+" "+filepath.Base(f.Path)] = f
	}
	if f := kinds["file .envrc"]; f.Change != "new" || f.Why != "direnv runs it on cd" {
		t.Errorf(".envrc: %+v", f)
	}
	if f := kinds["file pre-commit"]; f.Link != "/elsewhere/hook" || f.Why != "git hook" {
		t.Errorf("hook link: %+v", f)
	}
	if f := kinds["git-config config"]; f.Key != "http.extraheader" || f.Change != "new" || f.Why == "" {
		t.Errorf("git config: %+v", f)
	}
	if f := kinds["script package.json"]; f.Key != "postinstall" || f.Change != "new" {
		t.Errorf("script: %+v", f)
	}
	if r.Audit.FindingCount != len(r.Audit.Findings) || len(r.Audit.Findings) != 4 {
		t.Errorf("findings: %d of %d: %+v", len(r.Audit.Findings), r.Audit.FindingCount, r.Audit.Findings)
	}

	// Neither file holds a value from the scope, nor does the text form.
	own := filepath.Join(os.Getenv("XDG_STATE_HOME"), "island", "research", "docker", "sessions", sessionName(s)+".audit.json")
	var text bytes.Buffer
	r.WriteText(&text)
	for _, p := range []string{path, own} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(p)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %o", p, fi.Mode().Perm())
		}
		for _, secret := range []string{"s3cret", "Bearer"} {
			if bytes.Contains(b, []byte(secret)) || strings.Contains(text.String(), secret) {
				t.Errorf("%s holds %q:\n%s", p, secret, b)
			}
		}
	}
	if !strings.Contains(text.String(), "git config http.extraheader") || !strings.Contains(text.String(), `new script "postinstall"`) {
		t.Errorf("text:\n%s", text.String())
	}

	// By id, by directory, and by the directory's other spelling.
	for _, sel := range []string{sessionName(s), proj, realPath(proj), "."} {
		got, _, err := s.FindRecord(sel)
		if err != nil || got.Session != r.Session {
			t.Errorf("FindRecord(%q): %v %v", sel, got, err)
		}
	}
	if _, _, err := s.FindRecord(t.TempDir()); !errors.Is(err, ErrNoRecord) {
		t.Errorf("another directory: %v", err)
	}
	if _, _, err := s.FindRecord("island-research-1"); !errors.Is(err, ErrNoRecord) {
		t.Errorf("an unknown id: %v", err)
	}
	// No temp files are left beside the records.
	for _, sub := range []string{"sessions", "by-cwd"} {
		es, _ := os.ReadDir(filepath.Join(filepath.Dir(filepath.Dir(own)), sub))
		for _, e := range es {
			if strings.HasPrefix(e.Name(), ".") {
				t.Errorf("left behind: %s/%s", sub, e.Name())
			}
		}
	}

	// The next session in the same directory replaces the latest, and
	// reviewed changes aren't reported again.
	b, err := s.StartAudit(proj)
	if err != nil {
		t.Fatal(err)
	}
	b.out = &bytes.Buffer{}
	b.Record.Session = "4242"
	if got := b.Finish(7); got != 7 {
		t.Errorf("clean session exiting 7: %d", got)
	}
	latest, _, err := s.FindRecord("")
	if err != nil || latest.Session != "4242" || latest.SessionExit != 7 || latest.Exit != 7 ||
		latest.Audit.FindingCount != 0 || latest.Audit.Findings == nil {
		t.Errorf("latest: %+v %v", latest, err)
	}
	if old, _, err := s.FindRecord(sessionName(s)); err != nil || old.Audit.FindingCount != 4 {
		t.Errorf("the first session's own record: %+v %v", old, err)
	}
}

func TestSessionRecordSkipped(t *testing.T) {
	proj := recordEnv(t)
	s := &Island{Name: "research", Engine: "apple-container", Dir: t.TempDir(), Config: Config{Isolation: "vm", Cwd: "none"}}
	a, err := s.StartAudit("")
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Finish(130); got != 130 {
		t.Errorf("Finish(130) = %d", got)
	}
	r, _, err := s.FindRecord(proj)
	if err != nil {
		t.Fatal(err)
	}
	if r.Audit.Status != "skipped" || r.Audit.Reason == "" || r.SessionExit != 130 || r.Exit != 130 || r.Cwd == "" {
		t.Errorf("record: %+v", r)
	}
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"findings":[]`) || !strings.Contains(string(b), `"scope":[]`) {
		t.Errorf("empty lists must be [], not null: %s", b)
	}
}

func TestSessionRecordBounded(t *testing.T) {
	recordEnv(t)
	state := t.TempDir()
	fs := make([]Finding, maxRecordFindings+5)
	for i := range fs {
		fs[i] = Finding{Path: "/p", Kind: "file", Change: "new"}
	}
	a := &Audit{before: TakeSnapshot(nil), out: &bytes.Buffer{}, stateDir: state, Record: Record{Session: "s", Cwd: "/home/you/research"}}
	a.record(0, AuditExitCode, "complete", "", fs)
	r, err := readRecord(filepath.Join(state, "sessions", "s.audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Audit.Findings) != maxRecordFindings || r.Audit.FindingCount != maxRecordFindings+5 {
		t.Errorf("%d listed of %d", len(r.Audit.Findings), r.Audit.FindingCount)
	}
	if _, err := os.Stat(filepath.Join(state, "by-cwd", CwdKey("/home/you/research"))); err != nil {
		t.Error(err)
	}
	// Pruned with the rest of the state.
	old := time.Now().Add(-keepStateAge - time.Hour)
	for _, p := range []string{filepath.Join(state, "sessions", "s.audit.json"), filepath.Join(state, "by-cwd", CwdKey("/home/you/research"))} {
		os.Chtimes(p, old, old)
	}
	if removed := pruneState(state, time.Now()); len(removed) != 2 {
		t.Errorf("pruned %v", removed)
	}
}

func TestCwdKey(t *testing.T) {
	// printf %s /home/you/research | sha256sum
	if got := CwdKey("/home/you/research"); got != "cb730a9ff3cdd3f5b0d8d1d9ae1ef5f6583345359d322b1d5aaf2d3cad40632e.json" {
		t.Errorf("CwdKey = %s", got)
	}
}

func TestRecordNewerFormat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(p, []byte(`{"format":99}`), 0o600)
	if _, err := readRecord(p); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("format 99: %v", err)
	}
}
