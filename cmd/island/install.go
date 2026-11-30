package main

import (
	"fmt"
	"os"
	"strings"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/skill"
)

// runInstallSkill writes the embedded skill into the agent skill directories.
//
// It is a dry run unless --apply, on the same reasoning as the other tools
// here: a command that writes into $HOME should say what it is about to do
// before it does it.
func runInstallSkill(args []string) error {
	var (
		opt  = skill.Options{Global: true, DryRun: true, Content: root.SkillMD}
		list bool
		ids  []string
	)
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--apply":
			opt.DryRun = false
		case "--force":
			opt.Force = true
		case "--local":
			opt.Global = false
		case "--list":
			list = true
		case "--target":
			if i+1 >= len(args) {
				return fmt.Errorf("--target: missing value")
			}
			i++
			if args[i] != "both" && args[i] != "all" {
				ids = append(ids, strings.Split(args[i], ",")...)
			}
		default:
			return fmt.Errorf("install-skill: unknown flag %q", a)
		}
	}

	if list {
		// Show the effective destination rather than the convention, so a
		// CLAUDE_CONFIG_DIR pointing at a non-default profile is visible before
		// anything is written.
		root := "."
		if opt.Global {
			if home, err := os.UserHomeDir(); err == nil {
				root = home
			}
		}
		for _, t := range skill.Targets {
			fmt.Printf("  %-8s %s (%s)\n", t.ID, t.Path(root, opt.Global), t.Desc)
		}
		return nil
	}

	for _, id := range ids {
		known := false
		for _, t := range skill.Targets {
			known = known || t.ID == id
		}
		if !known {
			return fmt.Errorf("--target: unknown value %q (want claude, agents, or omit for both)", id)
		}
	}
	opt.TargetIDs = ids

	results, err := skill.Install(opt)
	if err != nil {
		return err
	}

	scope := "global ($HOME)"
	if !opt.Global {
		scope = "local (cwd)"
	}
	mode := "dry-run"
	if !opt.DryRun {
		mode = "apply"
	}
	fmt.Printf("island install-skill — scope: %s, mode: %s\n\n", scope, mode)

	var failed bool
	for _, r := range results {
		switch {
		case r.Err != nil:
			failed = true
			fmt.Fprintf(os.Stderr, "  error   %s: %v\n", r.Path, r.Err)
		case r.Written:
			fmt.Printf("  wrote   %s\n", r.Path)
		default:
			fmt.Printf("  skip    %s — %s\n", r.Path, r.Skipped)
		}
	}
	if failed {
		return fmt.Errorf("one or more targets failed")
	}
	return nil
}
