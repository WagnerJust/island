package island

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/ownersetup"
)

// island is a general-purpose tool: nothing in the repo may name one
// person's machines, network, other tools or home directory. The names are
// in the gitignored list ownersetup reads, since a tracked list would
// publish them; without it (a fresh clone, CI) this test skips. Templates
// are left to their own test, and .local/ is personal and untracked.
func TestNoOwnerSetup(t *testing.T) {
	m, err := ownersetup.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		t.Skip("no " + ownersetup.File + ": the owner's names are not in this checkout")
	}
	for _, p := range repoTextFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue // tracked, but deleted in this tree
			}
			t.Fatal(err)
		}
		if bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0 {
			continue // a binary
		}
		for n, line := range strings.Split(string(b), "\n") {
			if got := m.Find(line); got != "" {
				t.Errorf("%s:%d names the owner's setup (%q): %s", p, n+1, got, strings.TrimSpace(line))
			}
		}
	}
}

// repoTextFiles lists the files to check, slash-separated and relative to
// the repo root: the tracked ones when this is a git checkout, otherwise
// every file in the tree, skipping dot-directories other than .github. Either
// way templates/ and .local/ are left out.
func repoTextFiles(t *testing.T) []string {
	var files []string
	if out, err := exec.Command("git", "ls-files", "-z").Output(); err == nil && len(out) > 0 {
		for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
			files = append(files, p)
		}
	} else {
		t.Logf("not listing with git (%v); walking the tree", err)
		err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != "." && strings.HasPrefix(d.Name(), ".") && d.Name() != ".github" {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() != ".git" { // a worktree's .git is a file
				files = append(files, filepath.ToSlash(p))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var keep []string
	for _, p := range files {
		if strings.HasPrefix(p, "templates/") || strings.HasPrefix(p, ".local/") {
			continue
		}
		keep = append(keep, p)
	}
	if len(keep) == 0 {
		t.Fatal("no files to check")
	}
	return keep
}
