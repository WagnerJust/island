package island

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Disclosure: what a session can read that looks like a secret, and which
// routes are a way out through their upstream. Everything here warns; none
// of it refuses. A mounted secret may be exactly what the session needs (PI's
// auth.json), and only the owner can say whether a route's upstream fetches.
// ADR 0007 has the reasons.

// SecretFile reports whether a file name looks like a secret, and what kind.
// It matches the base name only: .env and .env.* (except the usual committed
// templates), ssh private keys (id_* with no extension; id_*.pub is public),
// anything with "credentials" in its name, and auth.json.
func SecretFile(name string) (kind string, ok bool) {
	base := strings.ToLower(filepath.Base(name))
	switch {
	case base == ".env":
		return "an env file", true
	case strings.HasPrefix(base, ".env."):
		switch strings.TrimPrefix(base, ".env.") {
		case "example", "sample", "template", "dist":
			return "", false
		}
		return "an env file", true
	case strings.HasPrefix(base, "id_") && len(base) > 3 && !strings.Contains(base, "."):
		return "an ssh private key", true
	case strings.Contains(base, "credentials"):
		return "credentials", true
	case base == "auth.json":
		return "an auth file", true
	}
	return "", false
}

// secretWords are the name segments that mark an environment variable as a
// likely secret. KEY matches only as a whole segment (API_KEY, not
// KEYBOARD or MONKEY); the others also as a suffix (APITOKEN, CLIENTSECRET).
var secretWords = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD"}

// SecretEnvName reports whether an environment variable's name looks like
// it holds a secret: a segment (split on _ and -) that is KEY or APIKEY, or
// that is or ends with TOKEN, SECRET, PASSWORD or PASSWD, plural included.
func SecretEnvName(name string) bool {
	for _, seg := range strings.FieldsFunc(strings.ToUpper(name), func(r rune) bool { return r == '_' || r == '-' }) {
		seg = strings.TrimSuffix(seg, "S")
		if seg == "KEY" || strings.HasSuffix(seg, "APIKEY") {
			return true
		}
		for _, w := range secretWords {
			if strings.HasSuffix(seg, w) {
				return true
			}
		}
	}
	return false
}

// Bounds on a directory walk, so check stays quick on a mounted tree the
// size of a home directory: entries at most scanDepth levels below the root,
// at most scanEntries entries per root, symlinked directories not followed,
// and the directories in scanSkip not entered. Variables only for tests.
var (
	scanDepth   = 4
	scanEntries = 10000
)

// scanSkip are directories a walk doesn't enter: large, and full of
// third-party files whose names match (aws-sdk's credentials/*.js).
var scanSkip = map[string]bool{".git": true, "node_modules": true}

// SecretHit is one file that looks like a secret, by its path inside the
// session.
type SecretHit struct {
	Path, Kind string
}

// ScanSecrets walks src, reporting files whose names look like secrets by
// their path under dst. If src is a file, only its own name (and dst's) is
// checked. truncated is true when the walk stopped at scanEntries.
func ScanSecrets(src, dst string) (hits []SecretHit, truncated bool) {
	fi, err := os.Stat(src)
	if err != nil {
		return nil, false
	}
	if !fi.IsDir() {
		for _, n := range []string{dst, src} {
			if k, ok := SecretFile(n); ok {
				return []SecretHit{{dst, k}}, false
			}
		}
		return nil, false
	}
	seen := 0
	var walk func(dir, at string, depth int)
	walk = func(dir, at string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if seen >= scanEntries {
				truncated = true
				return
			}
			seen++
			p := filepath.Join(at, e.Name())
			if e.IsDir() {
				if depth > 1 && !scanSkip[e.Name()] {
					walk(filepath.Join(dir, e.Name()), p, depth-1)
				}
				continue
			}
			if k, ok := SecretFile(e.Name()); ok {
				hits = append(hits, SecretHit{p, k})
			}
		}
	}
	walk(src, dst, scanDepth)
	return hits, truncated
}

// Warning is one line of check's disclosure report.
type Warning struct {
	Target, Verb, Why string
}

// maxFileWarnings caps the per-file lines, so one mounted tree full of
// matches doesn't bury the rest of the report.
const maxFileWarnings = 20

// Disclosures lists what a session of s can read that looks like a secret,
// and the routes whose upstream can fetch arbitrary URLs: the mounts (files,
// and files inside directories, within the walk's bounds), env and passEnv
// names, and every route marked fetches. The working directory isn't
// included: it is only known at run, which warns about it (CwdSecrets).
func (s *Island) Disclosures() []Warning {
	var out []Warning
	if mounts, err := s.ResolveMounts(); err == nil {
		var files []Warning
		for _, m := range mounts {
			mode := "read-write"
			if m.RO {
				mode = "read-only"
			}
			hits, truncated := ScanSecrets(m.Src, m.Dst)
			for _, h := range hits {
				files = append(files, Warning{h.Path, "mounted", "looks like " + h.Kind + "; " + mode + " in the session"})
			}
			if truncated {
				out = append(out, Warning{m.Dst, "partly", fmt.Sprintf("stopped after %d entries; the rest weren't checked", scanEntries)})
			}
		}
		if len(files) > maxFileWarnings {
			n := len(files) - maxFileWarnings
			files = append(files[:maxFileWarnings], Warning{"…", "mounted", fmt.Sprintf("and %d more files that look like secrets", n)})
		}
		out = append(out, files...)
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if SecretEnvName(k) {
			out = append(out, Warning{"env " + k, "set", "name looks like a secret, and its value is in " + ConfigFile})
		}
	}
	for _, k := range s.PassEnv {
		if SecretEnvName(k) {
			out = append(out, Warning{"passEnv " + k, "passed", "name looks like a secret; the session can read it"})
		}
	}
	seen := map[string]bool{}
	for _, r := range s.Routes {
		t := fmt.Sprintf("%s:%d", r.Host, r.Port)
		if r.Fetches && !seen[t] {
			seen[t] = true
			out = append(out, Warning{t, "fetches", "its upstream can fetch arbitrary URLs: a way out of the boundary"})
		}
	}
	return out
}

// PrintDisclosures writes, in check's line format, each use of ${cwd}
// (CwdUses), with the placeholder shown since check has no working
// directory, then Disclosures.
func (s *Island) PrintDisclosures(w io.Writer) {
	for _, u := range s.CwdUses() {
		fmt.Fprintf(w, "  %s  %s = %s (%s)\n", "cwd ", u.What, u.Shown, u.Note)
	}
	for _, d := range s.Disclosures() {
		fmt.Fprintf(w, "  %s  %-40s %-9s (%s)\n", "warn", d.Target, d.Verb, d.Why)
	}
}

// CwdSecrets is ScanSecrets over the working directory a session gets, or
// nothing when cwd is "none".
func (s *Island) CwdSecrets(cwd string) []SecretHit {
	if s.Cwd == "none" || cwd == "" {
		return nil
	}
	hits, _ := ScanSecrets(cwd, cwd)
	return hits
}

// maxCwdWarnings caps the lines run prints before a session starts.
const maxCwdWarnings = 5

// WarnCwdSecrets prints a warning to w for each file in the working
// directory that looks like a secret, since the session can read them all.
func (s *Island) WarnCwdSecrets(w io.Writer, cwd string) {
	hits := s.CwdSecrets(cwd)
	for i, h := range hits {
		if i == maxCwdWarnings {
			fmt.Fprintf(w, "island: warning: and %d more files in the working directory that look like secrets\n", len(hits)-i)
			return
		}
		fmt.Fprintf(w, "island: warning: %s looks like %s, and the session can read it (it is in the working directory)\n", h.Path, h.Kind)
	}
}
