package island

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The working directory placeholder (ADR 0012). A definition can say where in
// the working directory a session's state goes, as "${cwd}" or
// "${cwd}/<path>" in an env value or a mount's dst, and nowhere else. It is
// expanded when a session's command line is assembled, to the directory the
// session gets, so it can't be a text/template field: `new` renders those
// once, long before any session.

// CwdVar is the placeholder.
const CwdVar = "${cwd}"

// CwdLabel is how check shows the placeholder: it has no single working
// directory to put in its place.
const CwdLabel = "<working directory>"

// cwdRel reads a value that may use CwdVar: uses is whether it does, and rel
// the cleaned path under the working directory it names ("." for the
// directory itself). The value must be the placeholder alone or the
// placeholder, a slash and a path that stays inside the directory.
func cwdRel(v string) (rel string, uses bool, err error) {
	if !strings.Contains(strings.ToLower(v), strings.ToLower(CwdVar)) {
		return "", false, nil
	}
	rest, ok := strings.CutPrefix(v, CwdVar)
	if !ok || strings.Contains(strings.ToLower(rest), strings.ToLower(CwdVar)) {
		return "", true, fmt.Errorf("%q: %s must begin the value, once, as %s or %s/<path>", v, CwdVar, CwdVar, CwdVar)
	}
	if rest == "" {
		return ".", true, nil
	}
	if rest[0] != '/' {
		return "", true, fmt.Errorf("%q: %s must be followed by / and a path, or nothing", v, CwdVar)
	}
	rel = filepath.Clean(rest[1:])
	if rel == "" || rest == "/" {
		rel = "."
	}
	if !filepath.IsLocal(rel) {
		return "", true, fmt.Errorf("%q leaves the working directory: %s must name a path inside it", v, CwdVar)
	}
	return rel, true, nil
}

// validateCwdVar is LoadWith's check of every use of CwdVar.
func (s *Island) validateCwdVar() error {
	uses := 0
	for _, k := range sortedKeys(s.Env) {
		_, u, err := cwdRel(s.Env[k])
		if err != nil {
			return fmt.Errorf("%s: env %s: %w", ConfigFile, k, err)
		}
		if u {
			uses++
		}
	}
	for _, m := range s.Mounts {
		rel, u, err := cwdRel(m.Dst)
		if err != nil {
			return fmt.Errorf("%s: mount %q: dst %w", ConfigFile, m.Src, err)
		}
		if !u {
			continue
		}
		uses++
		if rel == "." {
			return fmt.Errorf("%s: mount %q: dst %s would cover the working directory itself; name a path inside it", ConfigFile, m.Src, CwdVar)
		}
	}
	// Anywhere else it would be passed on as it is, which is never what was
	// meant: a source, a route or a command naming a literal "${cwd}". The
	// description is prose, and may mention it.
	c := s.Config
	c.Description = ""
	c.Env = map[string]string{}
	for k := range s.Env {
		c.Env[k] = ""
	}
	c.Mounts = make([]Mount, len(s.Mounts))
	for i, m := range s.Mounts {
		c.Mounts[i] = Mount{Src: m.Src}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if strings.Contains(strings.ToLower(string(b)), strings.ToLower(CwdVar)) {
		return fmt.Errorf("%s: %s is expanded only in env values and in a mount's dst; it appears somewhere else", ConfigFile, CwdVar)
	}
	if uses > 0 && s.Cwd == "none" {
		return fmt.Errorf("%s: \"cwd\": \"none\" gives a session no working directory, so %s has nothing to name", ConfigFile, CwdVar)
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// expandCwd puts the working directory in place of CwdVar. cwd "" leaves
// the value as it is: there is no directory to name.
func expandCwd(v, cwd string) string {
	rel, uses, err := cwdRel(v)
	if !uses || err != nil || cwd == "" {
		return v
	}
	return filepath.Join(cwd, rel)
}

// SessionEnv is the definition's env for a session in cwd, CwdVar expanded:
// what every backend sets. cwd "" (no working directory) leaves CwdVar in
// place, which only a check's network probes do.
func (s *Island) SessionEnv(cwd string) map[string]string {
	out := make(map[string]string, len(s.Env))
	for k, v := range s.Env {
		out[k] = expandCwd(v, cwd)
	}
	return out
}

// SessionMounts are the mounts for a session in cwd, for every backend to
// assemble the same way: outer goes before the working directory's own
// mount, and nested, the mounts whose dst is under CwdVar, after it, so
// each lands on top of the directory it is inside.
//
// A nested mount's mount point must already exist in the working
// directory, as a directory or file like its source, with no symlink on
// the way. Docker would otherwise create it, as root, on the host (the
// working directory is a bind mount); and a link there, which an earlier
// session could have made, would put the mount somewhere else.
func (s *Island) SessionMounts(cwd string) (outer, nested []ResolvedMount, err error) {
	ms, err := s.resolveMounts(cwd)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		if m.CwdRel == "" {
			outer = append(outer, m)
			continue
		}
		if cwd == "" {
			return nil, nil, fmt.Errorf("mount %s -> %s/%s: the session has no working directory", m.Src, CwdVar, m.CwdRel)
		}
		if err := mountPoint(cwd, m); err != nil {
			return nil, nil, err
		}
		nested = append(nested, m)
	}
	return outer, nested, nil
}

// mountPoint checks a nested mount's mount point (SessionMounts).
func mountPoint(cwd string, m ResolvedMount) error {
	src, err := os.Stat(m.Src)
	if err != nil {
		return fmt.Errorf("mount source %s: %w", m.Src, err)
	}
	p := cwd
	parts := strings.Split(m.CwdRel, string(filepath.Separator))
	for i, part := range parts {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		last := i == len(parts)-1
		switch {
		case errors.Is(err, fs.ErrNotExist):
			fix := "mkdir -p " + m.Dst
			if !src.IsDir() {
				fix = "mkdir -p " + filepath.Dir(m.Dst) + " && touch " + m.Dst
			}
			return fmt.Errorf("mount point %s isn't in the working directory: create it before the session (%s); island won't let docker make it as root", m.Dst, fix)
		case err != nil:
			return fmt.Errorf("mount point %s: %w", m.Dst, err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("mount point %s: %s is a symlink, and a mount point inside the working directory must not go through one", m.Dst, p)
		case !last && !fi.IsDir():
			return fmt.Errorf("mount point %s: %s isn't a directory", m.Dst, p)
		case last && fi.IsDir() != src.IsDir():
			want := "a directory"
			if !src.IsDir() {
				want = "a file"
			}
			return fmt.Errorf("mount point %s must be %s, like its source %s", m.Dst, want, m.Src)
		}
	}
	return nil
}

// MakeMountPoints creates the nested mounts' mount points under dir, a
// scratch project of check's own, so its file probes start a session there
// as run would in a seeded working directory.
func (s *Island) MakeMountPoints(dir string) error {
	ms, err := s.resolveMounts(dir)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.CwdRel == "" {
			continue
		}
		fi, err := os.Stat(m.Src)
		if err != nil {
			return err
		}
		if fi.IsDir() {
			err = os.MkdirAll(m.Dst, 0o755)
		} else if err = os.MkdirAll(filepath.Dir(m.Dst), 0o755); err == nil {
			err = os.WriteFile(m.Dst, nil, 0o644)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// CwdUse is one use of CwdVar, as check lists them.
type CwdUse struct {
	What  string // "env NAME" or "mount SRC"
	Shown string // the value with CwdLabel in place of CwdVar
	Note  string
}

// CwdUses lists every use of CwdVar, env first, for check: with the
// placeholder shown, since check has no working directory of its own, and
// what the session can do there.
func (s *Island) CwdUses() []CwdUse {
	mode := map[string]string{
		"rw": "inside the working directory, read-write: the session can change it, and it stays with the session's results",
		"ro": "inside the working directory, which is read-only: the session can read it but not write it",
	}[s.Cwd]
	var out []CwdUse
	for _, k := range sortedKeys(s.Env) {
		if rel, uses, err := cwdRel(s.Env[k]); uses && err == nil {
			out = append(out, CwdUse{What: "env " + k, Shown: filepath.Join(CwdLabel, rel), Note: mode + autorunNote(rel)})
		}
	}
	home, _ := os.UserHomeDir()
	for _, m := range s.Mounts {
		if rel, uses, err := cwdRel(m.Dst); uses && err == nil {
			how := "read-only"
			if m.Writable() {
				how = "read-write"
			}
			src := expand(m.Src, home)
			if !filepath.IsAbs(src) {
				src = filepath.Join(s.Dir, src)
			}
			out = append(out, CwdUse{What: "mount " + src, Shown: filepath.Join(CwdLabel, rel),
				Note: how + " mount inside the working directory; its mount point must exist there before a session starts" + autorunNote(rel)})
		}
	}
	return out
}

// autorunNote warns when a path under the working directory is inside a
// directory host tools load by themselves (the audit's autorunDirs): every
// file a session writes there is then an audit finding, and a host tool
// started in that directory loads it.
func autorunNote(rel string) string {
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if why, ok := autorunDirs[strings.ToLower(part)]; ok {
			return "; " + part + " is a directory host tools load (" + why + "): the audit reports every file a session writes there, so pick another name"
		}
	}
	return ""
}
