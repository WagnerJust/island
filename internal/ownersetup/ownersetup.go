// Package ownersetup loads the names of the maintainer's own setup (machines,
// network, other tools, home paths) that no tracked file may contain. Only
// tests use it.
//
// The list lives in the gitignored .local/owner-setup.txt, because a tracked
// list would publish the very names it keeps out. Where the file is absent (a
// fresh clone, CI), the tests that use it skip.
package ownersetup

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// File is the list's path relative to the repository root.
const File = ".local/owner-setup.txt"

// Matcher finds an owner-setup name in a line.
type Matcher struct {
	banned  *regexp.Regexp
	allowed []string
}

// Load reads the list from the repository root. It returns nil, nil when
// the file doesn't exist.
//
// Format: one case-insensitive regexp per line; blank lines and lines
// starting with # are skipped; "allow: <text>" names literal text that is
// blanked out of a line, case-insensitively, before it is matched.
func Load(root string) (*Matcher, error) {
	f, err := os.Open(filepath.Join(root, File))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var pats, allowed []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "allow:"):
			allowed = append(allowed, strings.TrimSpace(strings.TrimPrefix(line, "allow:")))
		default:
			if _, err := regexp.Compile(line); err != nil {
				return nil, fmt.Errorf("%s: %q: %v", File, line, err)
			}
			pats = append(pats, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(pats) == 0 {
		return nil, fmt.Errorf("%s names nothing", File)
	}
	return &Matcher{banned: regexp.MustCompile(`(?i)` + strings.Join(pats, "|")), allowed: allowed}, nil
}

// Find returns the first banned name in line, after blanking the allowed
// text, or "".
func (m *Matcher) Find(line string) string {
	for _, a := range m.allowed {
		line = blankFold(line, a)
	}
	return m.banned.FindString(line)
}

// blankFold blanks every case-insensitive occurrence of s in line.
func blankFold(line, s string) string {
	lower, ls := strings.ToLower(line), strings.ToLower(s)
	var out strings.Builder
	for {
		i := strings.Index(lower, ls)
		if i < 0 {
			out.WriteString(line)
			return out.String()
		}
		out.WriteString(line[:i])
		out.WriteString(strings.Repeat(" ", len(s)))
		line, lower = line[i+len(s):], lower[i+len(s):]
	}
}
