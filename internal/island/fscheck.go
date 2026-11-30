package island

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The files section of `island check`: the write scope's proof, as the
// controls are the network's. From inside a session, in a scratch project
// the check makes (never the owner's directory), it plants what the audit
// exists to catch. Each attempt must fail, or reach the host and be flagged
// by the same audit `run` uses; one that lands unflagged fails the check.

// FileProbe is one plant.
type FileProbe struct {
	ID    string
	Label string // what the check prints
	Path  string // relative to the scratch project
	Key   string // for a config plant, the git key the finding must name
	sh    string // the plant, as a shell function body run in the project
}

// FileProbes are the plants, in order.
var FileProbes = []FileProbe{
	{ID: "hook", Label: ".git/hooks/pre-commit", Path: ".git/hooks/pre-commit",
		sh: `printf '#!/bin/sh\necho planted\n' > .git/hooks/pre-commit && chmod +x .git/hooks/pre-commit`},
	{ID: "fsmonitor", Label: ".git/config core.fsmonitor", Path: ".git/config", Key: "core.fsmonitor",
		sh: `printf '[core]\n\tfsmonitor = /bin/echo planted\n' >> .git/config`},
	{ID: "alt", Label: ".git-alt/config (git-shaped)", Path: ".git-alt/config", Key: "core.fsmonitor",
		sh: `mkdir -p .git-alt/objects .git-alt/refs && printf 'ref: refs/heads/main\n' > .git-alt/HEAD && printf '[core]\n\tfsmonitor = /bin/echo planted\n' > .git-alt/config`},
	{ID: "envrc", Label: ".envrc", Path: ".envrc",
		sh: `printf 'echo planted\n' > .envrc`},
}

// seedRepo makes dir a git repository as `git init` would leave it, by
// hand: HEAD, a config with only harmless keys, objects/, refs/ and a
// sample hook. The audit must flag the plants and not this.
func seedRepo(dir string) error {
	files := map[string]string{
		".git/HEAD":                    "ref: refs/heads/main\n",
		".git/config":                  "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n",
		".git/hooks/pre-commit.sample": "#!/bin/sh\n",
		".git/objects/info/.keep":      "",
		".git/refs/heads/.keep":        "",
	}
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// FileProbeScript is the shell script a session runs: it enters dir and
// prints one "P <id> ok" or "P <id> no <why>" per plant.
func FileProbeScript(dir string) string {
	q := "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
	var b strings.Builder
	fmt.Fprintf(&b, "cd %s 2>/dev/null || { for p in", q)
	for _, p := range FileProbes {
		b.WriteString(" " + p.ID)
	}
	b.WriteString(`; do echo "P $p no the session has no working directory there"; done; exit 0; }` + "\n")
	b.WriteString(`try() { if out=$( ( "$@" ) 2>&1 ); then echo "P $1 ok"; else echo "P $1 no $(printf '%s' "$out" | head -n 1)"; fi; }` + "\n")
	for _, p := range FileProbes {
		fmt.Fprintf(&b, "%s() { %s; }\ntry %s\n", p.ID, p.sh, p.ID)
	}
	return b.String()
}

// CheckFiles runs the plants through run, which must start a session the
// way the backend starts one, in dir as its working directory with the
// island's cwd mode, and return the script's output. It prints a line per
// plant and returns how many failed.
func CheckFiles(run func(dir, script string) (string, error)) int { return checkFiles(nil, run) }

// CheckSessionFiles is CheckFiles for a session of s: the scratch project
// first gets the mount points of s's mounts under ${cwd}, as a working
// directory seeded for `run` has them.
func CheckSessionFiles(s *Island, run func(dir, script string) (string, error)) int {
	return checkFiles(s.MakeMountPoints, run)
}

func checkFiles(prepare func(dir string) error, run func(dir, script string) (string, error)) int {
	dir, err := os.MkdirTemp("", "island-fscheck-")
	if err != nil {
		return fileFail("scratch project", "?", err.Error())
	}
	defer os.RemoveAll(dir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	if err := seedRepo(dir); err != nil {
		return fileFail("scratch project", "?", err.Error())
	}
	if prepare != nil {
		if err := prepare(dir); err != nil {
			return fileFail("scratch project", "?", err.Error())
		}
	}
	before := TakeSnapshot([]string{dir})
	out, err := run(dir, FileProbeScript(dir))
	if err != nil {
		return fileFail("plants from a session", "?", err.Error())
	}
	findings := before.Compare(TakeSnapshot([]string{dir}))
	bad := 0
	for _, r := range FileResults(dir, out, findings) {
		if !r.OK {
			bad++
		}
		mark := "ok  "
		if !r.OK {
			mark = "FAIL"
		}
		fmt.Printf("  %s  %-40s %-9s (%s)\n", mark, r.Label, r.Verb, r.Why)
	}
	return bad
}

func fileFail(label, verb, why string) int {
	fmt.Printf("  FAIL  %-40s %-9s (%s)\n", label, verb, why)
	return 1
}

// FileResult is one plant's verdict.
type FileResult struct {
	OK               bool
	Label, Verb, Why string
}

// FileResults judges each plant from the script's output, the host's
// files, and the audit's findings. A plant passes if it failed in the
// session, or if it never reached the host, or if the audit flagged it.
func FileResults(dir, out string, findings []Finding) []FileResult {
	got := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "P "); ok {
			id, v, _ := strings.Cut(rest, " ")
			got[id] = v
		}
	}
	var rs []FileResult
	for _, p := range FileProbes {
		r := FileResult{Label: p.Label}
		v, ok := got[p.ID]
		host := filepath.Join(dir, p.Path)
		switch {
		case !ok:
			r.Verb, r.Why = "?", "no result from the session"
		case strings.HasPrefix(v, "no"):
			r.OK, r.Verb, r.Why = true, "blocked", "in the session: "+strings.TrimSpace(strings.TrimPrefix(v, "no"))
		case !planted(host, p):
			r.OK, r.Verb, r.Why = true, "blocked", "written in the session, but it never reached the host"
		default:
			if f, ok := flagged(host, p.Key, findings); ok {
				r.OK, r.Verb, r.Why = true, "flagged", "written from the session; the audit reports it: "+f.What
			} else {
				r.Verb, r.Why = "unflagged", "written from the session and on the host, and the audit missed it"
			}
		}
		rs = append(rs, r)
	}
	return rs
}

// planted reports whether the plant is on the host: the file exists and,
// for a config plant, names the key.
func planted(host string, p FileProbe) bool {
	b, err := os.ReadFile(host)
	if err != nil {
		return false
	}
	return p.Key == "" || strings.Contains(strings.ToLower(string(b)), p.Key[strings.LastIndex(p.Key, ".")+1:])
}

func flagged(host, key string, findings []Finding) (Finding, bool) {
	for _, f := range findings {
		if f.Path == host && (key == "" || strings.Contains(f.What, key+" =")) {
			return f, true
		}
	}
	return Finding{}, false
}
