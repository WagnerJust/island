package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

func TestAuditCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_ISOLATION", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	os.MkdirAll(filepath.Join(home, "research"), 0o755)
	os.WriteFile(filepath.Join(home, "research", "island.json"), []byte(`{"command":["x"]}`), 0o644)
	proj := t.TempDir()
	t.Chdir(proj)
	cwd, _ := os.Getwd()

	if _, err := capture(t, func() error { return run([]string{"audit", "research"}) }); !errors.Is(err, island.ErrNoRecord) {
		t.Errorf("no record: %v", err)
	}

	s, err := island.LoadWith("research", island.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state, _ := s.StateDir()
	now := time.Now().UTC()
	r := &island.Record{Format: island.RecordFormat, Island: "research", Isolation: s.Isolation, Engine: s.Engine,
		Session: "island-research-7", Cwd: cwd, Started: now, Ended: now, Exit: 3,
		Audit: island.RecordAudit{Status: "complete", FindingCount: 1,
			Findings: []island.Finding{{Path: filepath.Join(cwd, ".envrc"), Kind: "file", Change: "new", Why: "direnv runs it on cd"}}}}
	if err := island.WriteRecord(state, r); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return run([]string{"audit", "research"}) })
	var st exitStatus
	if !errors.As(err, &st) || st != 3 || !strings.Contains(out, ".envrc") || !strings.Contains(out, "new: direnv runs it on cd") {
		t.Errorf("findings: %v\n%s", err, out)
	}
	out, err = capture(t, func() error { return run([]string{"audit", "--json", "research", "island-research-7"}) })
	if !errors.As(err, &st) || st != 3 || !strings.HasPrefix(out, `{"format":1,`) || strings.Count(out, "\n") != 1 {
		t.Errorf("--json by id: %v\n%s", err, out)
	}

	r.Session, r.Exit, r.Audit = "island-research-8", 0, island.RecordAudit{Status: "complete"}
	if err := island.WriteRecord(state, r); err != nil {
		t.Fatal(err)
	}
	if out, err := capture(t, func() error { return run([]string{"audit", "research", cwd}) }); err != nil || !strings.Contains(out, "no findings") {
		t.Errorf("clean: %v\n%s", err, out)
	}
	if _, err := capture(t, func() error { return run([]string{"audit", "research", "a", "b"}) }); err == nil {
		t.Error("two selectors accepted")
	}
	if _, err := capture(t, func() error { return run([]string{"audit", "research", "--jsn"}) }); err == nil {
		t.Error("an unknown flag accepted")
	}
}

func TestPsJSON(t *testing.T) {
	b, err := psJSON(nil)
	if err != nil || string(b) != "[]" {
		t.Errorf("nothing running: %s %v", b, err)
	}
	at := time.Date(2026, 11, 22, 10, 4, 5, 0, time.FixedZone("x", -7*3600))
	b, _ = psJSON([]island.Session{
		{Island: "research", ID: "island-research-7", Isolation: "container", Engine: "docker", Cwd: "/home/you/research", Started: at},
		{Island: "research", ID: "8", Isolation: "seatbelt", Engine: "seatbelt", Cwd: "/home/you/x"},
	})
	want := `[{"island":"research","isolation":"container","engine":"docker","id":"island-research-7","started":"2026-11-22T17:04:05Z","cwd":"/home/you/research"},` +
		`{"island":"research","isolation":"seatbelt","engine":"seatbelt","id":"8","cwd":"/home/you/x"}]`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if err := run([]string{"ps", "--jsn"}); err == nil {
		t.Error("ps took an unknown flag")
	}
}
