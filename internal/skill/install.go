// Package skill writes the embedded agent skill into the directories that
// coding-agent tools read.
package skill

import (
	"fmt"
	"os"
	"path/filepath"
)

// Target is one convention for where a skill lives.
type Target struct {
	ID   string
	Dir  string // relative to the install root
	Desc string
}

// Targets are the two conventions in use: Claude's, and the cross-agent one.
var Targets = []Target{
	{ID: "claude", Dir: ".claude/skills/island", Desc: "Claude Code"},
	{ID: "agents", Dir: ".agents/skills/island", Desc: "cross-agent"},
}

// Path returns where a target's SKILL.md is written for a given install root.
//
// At user scope the Claude target follows CLAUDE_CONFIG_DIR when it is set.
// Claude Code supports more than one profile on a machine — a work config and a
// personal one, say — and that variable is how the active profile is named.
// Writing to a hard-coded ~/.claude installs a tool's skill into whichever
// profile happens to own that path, which may not be the one the user is
// running. Project-scope installs are unaffected: a repo-local .claude/ belongs
// to the repo, not to a profile.
func (t Target) Path(root string, global bool) string {
	if global && t.ID == "claude" {
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			return filepath.Join(dir, "skills", "island", "SKILL.md")
		}
	}
	return filepath.Join(root, t.Dir, "SKILL.md")
}

// Options control an install.
type Options struct {
	TargetIDs []string // empty means every target
	Global    bool     // install under $HOME rather than the working directory
	DryRun    bool     // print the plan without writing
	Force     bool     // overwrite an existing file
	Content   string   // the SKILL.md body
}

// Result is what happened, or would happen, for one target.
type Result struct {
	Target  Target
	Path    string
	Written bool
	Skipped string // reason, when not written
	Err     error
}

// Install writes the skill to each selected target.
func Install(opt Options) ([]Result, error) {
	root := "."
	if opt.Global {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("locating home directory: %w", err)
		}
		root = home
	}

	var results []Result
	for _, t := range selected(opt.TargetIDs) {
		path := t.Path(root, opt.Global)
		r := Result{Target: t, Path: path}

		if _, err := os.Stat(path); err == nil && !opt.Force {
			r.Skipped = "exists (use --force to overwrite)"
			results = append(results, r)
			continue
		}
		if opt.DryRun {
			r.Skipped = "dry-run (use --apply to write)"
			results = append(results, r)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.Err = err
		} else if err := os.WriteFile(path, []byte(opt.Content), 0o644); err != nil {
			r.Err = err
		} else {
			r.Written = true
		}
		results = append(results, r)
	}
	return results, nil
}

func selected(ids []string) []Target {
	if len(ids) == 0 {
		return Targets
	}
	var out []Target
	for _, id := range ids {
		for _, t := range Targets {
			if t.ID == id {
				out = append(out, t)
			}
		}
	}
	return out
}
