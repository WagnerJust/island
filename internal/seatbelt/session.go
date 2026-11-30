package seatbelt

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// SandboxExec is the Seatbelt launcher. Apple marks it deprecated, but it is
// the only command-line way in, and it works on macOS 27.
const SandboxExec = "/usr/bin/sandbox-exec"

// layout is everything about a session that doesn't need it to be running:
// what the profile allows and where the command is.
type layout struct {
	cwd     string // working directory; "" when cwd is "none"
	command []string
	write   []string
	read    []string
	ro      []string // read-only mounts and a read-only cwd, also in read
	deny    []string
}

// plan works out a session's paths from the definition. cwd is where the
// session starts; Check passes a scratch directory of its own.
func plan(s *island.Island, cmd []string, cwd string) (*layout, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("no command to run")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	mounts, err := s.ResolveMounts()
	if err != nil {
		return nil, err
	}
	l := &layout{deny: denyRoots(home)}
	for _, m := range mounts {
		if m.CwdRel != "" {
			return nil, fmt.Errorf("mount %s -> %s/%s: seatbelt runs on the host and can't remap paths, so it can't mount anything into the working directory; "+
				"%s works in env values here, not in a mount's dst", m.Src, island.CwdVar, m.CwdRel, island.CwdVar)
		}
		if filepath.Clean(m.Src) != filepath.Clean(m.Dst) {
			return nil, fmt.Errorf("mount %s -> %s: seatbelt runs on the host and can't remap paths; "+
				"a mount's dst must equal its src (or leave dst out)", m.Src, m.Dst)
		}
		if m.RO {
			l.read = append(l.read, m.Src)
			l.ro = append(l.ro, m.Src)
		} else {
			l.write = append(l.write, m.Src)
		}
	}
	switch s.Cwd {
	case "rw", "ro":
		if err := island.SafeCwd(cwd); err != nil {
			return nil, err
		}
		l.cwd = cwd
		if s.Cwd == "rw" {
			l.write = append(l.write, cwd)
		} else {
			l.read = append(l.read, cwd)
			l.ro = append(l.ro, cwd)
		}
	}

	bin, err := lookPath(cmd[0], os.Getenv("PATH"))
	if err != nil {
		return nil, err
	}
	if !readable(bin, l) {
		return nil, fmt.Errorf("%s is under %s, which the session can't read; mount it (or its directory) read-only", bin, home)
	}
	l.command = append([]string{bin}, cmd[1:]...)
	return l, nil
}

// denyRoots are where a user's private files live: the home directory, the
// per-user temp and cache dirs under /var/folders, /tmp, and other volumes.
func denyRoots(home string) []string {
	roots := []string{home, "/private/tmp", "/Volumes"}
	// os.TempDir is /var/folders/xx/yyyy/T/; its parent also holds C/ (caches).
	if t := os.TempDir(); strings.HasPrefix(t, "/var/folders/") || strings.HasPrefix(t, "/private/var/folders/") {
		roots = append(roots, filepath.Dir(filepath.Clean(t)))
	}
	return roots
}

// readable reports whether the profile lets the session read p.
func readable(p string, l *layout) bool {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		real = p
	}
	for _, c := range []string{p, real} {
		denied := false
		for _, d := range expandPaths(l.deny) {
			if within(c, d) {
				denied = true
			}
		}
		if !denied {
			continue
		}
		ok := false
		for _, a := range expandPaths(append(append([]string{}, l.read...), l.write...)) {
			if within(c, a) {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// lookPath finds a command on the host PATH, as the session will.
func lookPath(name, path string) (string, error) {
	if strings.ContainsRune(name, '/') {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		if fi, err := os.Stat(abs); err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			return "", fmt.Errorf("%s is not an executable file", abs)
		}
		return abs, nil
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return filepath.Abs(p)
		}
	}
	return "", fmt.Errorf("%s not found on the host PATH; seatbelt runs host binaries, so install it here", name)
}

// env is the session's environment: a minimal base, never the host's whole
// environment (it can hold secrets), then the proxy, then island.json's env
// and passEnv. A later source overrides an earlier one. cwd is the
// session's working directory, for ${cwd} in env values ("" for none).
func env(s *island.Island, cwd, tmp, proxy string) []string {
	m := map[string]string{}
	for _, k := range []string{"PATH", "HOME", "USER", "TERM", "LANG", "SHELL"} {
		if v, ok := os.LookupEnv(k); ok {
			m[k] = v
		}
	}
	m["TMPDIR"] = tmp
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
		m[k] = proxy
	}
	m["NODE_USE_ENV_PROXY"] = "1"
	for k, v := range s.SessionEnv(cwd) {
		m[k] = v
	}
	for _, k := range s.PassEnv {
		if v, ok := os.LookupEnv(k); ok {
			m[k] = v
		}
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// session is a running proxy plus a temp dir holding the profile. Close
// removes both.
type session struct {
	*layout
	dir     string
	profile string
	proxy   *Proxy
	env     []string
}

func start(s *island.Island, cmd []string, cwd string, debug io.Writer, sink Sink, tag string) (*session, error) {
	l, err := plan(s, cmd, cwd)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(SandboxExec); err != nil {
		return nil, fmt.Errorf("%s: %w (seatbelt isolation needs macOS)", SandboxExec, err)
	}
	dir, err := os.MkdirTemp("", "island-"+s.Name+"-")
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	ss := &session{layout: l, dir: dir}
	ss.proxy, err = StartProxy(s.Routes, debug, sink)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	ss.env = env(s, l.cwd, dir, "http://"+ss.proxy.Addr)
	httpEnv, err := ss.proxy.enableHTTP(s, l, dir)
	if err != nil {
		ss.Close()
		return nil, err
	}
	ss.env = append(ss.env, httpEnv...)
	pol := Policy{
		ProxyPort: ss.proxy.Port(),
		Write:     append([]string{dir}, l.write...),
		Read:      l.read,
		ReadOnly:  l.ro,
		DenyRead:  l.deny,
		Devices:   ownTTY(),
		Tag:       tag,
	}
	ss.profile = filepath.Join(dir, "profile.sb")
	if err := os.WriteFile(ss.profile, []byte(Profile(pol)), 0o600); err != nil {
		ss.Close()
		return nil, err
	}
	return ss, nil
}

func (ss *session) Close() {
	if ss.proxy != nil {
		ss.proxy.Close()
	}
	os.RemoveAll(ss.dir)
}

// argv is the sandbox-exec command line for cmd, which is already resolved.
func (ss *session) argv(cmd []string) []string {
	return append([]string{SandboxExec, "-f", ss.profile}, cmd...)
}

// execCmd builds an exec.Cmd for cmd under the session's profile and env.
func (ss *session) execCmd(cmd ...string) *exec.Cmd {
	a := ss.argv(cmd)
	c := exec.Command(a[0], a[1:]...)
	c.Env = ss.env
	c.Dir = ss.cwd
	if c.Dir == "" {
		c.Dir = ss.dir
	}
	return c
}

// ownTTY is the terminal device on stdin, stdout or stderr, if any: the only
// /dev/ttys* node the session may write, so it can't scribble on others.
func ownTTY() []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		if name := ttyName(f); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// ttyName finds f's device under /dev by matching its device number.
func ttyName(f *os.File) string {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return ""
	}
	want, ok := rdev(fi)
	if !ok {
		return ""
	}
	matches, _ := filepath.Glob("/dev/ttys*")
	for _, m := range matches {
		if mi, err := os.Stat(m); err == nil {
			if got, ok := rdev(mi); ok && got == want {
				return m
			}
		}
	}
	return ""
}

func quoteEnv(kv string) string {
	if strings.ContainsAny(kv, " \t\n'\"$`\\") {
		return strconv.Quote(kv)
	}
	return kv
}
