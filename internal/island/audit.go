package island

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The audit: what a session left in its write scope that the host runs by
// itself afterwards, when the owner runs git, direnv, just or an editor
// there (ADR 0006). A snapshot taken before the session is compared with
// one taken after it; only what is new or changed is a finding.
//
// It never runs anything in the scope, git least of all, and never follows
// a symlink while walking. A candidate that is a symlink is fingerprinted by
// its target string and, read-only, by what it points at.

// Finding is one thing the audit reports. What is the line stderr shows;
// the other fields are the same finding structured for the session record
// (audit_record.go), and never hold a value from a file: What may quote a
// git config value or an npm script, which can be a secret, and they don't.
type Finding struct {
	Path string `json:"path"`
	What string `json:"-"`
	// Kind is file, git-config, script, unreadable or still-running.
	Kind string `json:"kind"`
	// Change is new or changed, for a file or a script.
	Change string `json:"change,omitempty"`
	// Why is the reason the place matters: what runs it on the host.
	Why string `json:"why,omitempty"`
	// Key is the git config key, or the package.json script's name.
	Key string `json:"key,omitempty"`
	// Via is the include file a git config key came from.
	Via string `json:"via,omitempty"`
	// Link is a symlink's target string.
	Link string `json:"link,omitempty"`
	// Error is why an unreadable path couldn't be audited.
	Error string `json:"error,omitempty"`
}

func (f Finding) String() string { return f.Path + ": " + f.What }

// autorunFiles are file names, compared lowercased (macOS volumes are
// case-insensitive, so direnv opening .envrc reads .ENVRC), that a host tool
// reads or runs without being asked to.
var autorunFiles = map[string]string{
	".envrc":                  "direnv runs it on cd",
	".env":                    "direnv's dotenv and just's dotenv-load read it",
	"justfile":                "just runs its recipes",
	".justfile":               "just runs its recipes",
	"makefile":                "make runs it",
	"gnumakefile":             "make runs it",
	".npmrc":                  "npm config can run code (script-shell, node-options)",
	".yarnrc":                 "yarn config can run code",
	".yarnrc.yml":             "yarn config can run code (yarnPath)",
	".pnpmfile.cjs":           "pnpm runs it",
	".pnpmfile.mjs":           "pnpm runs it",
	"bunfig.toml":             "bun config can preload code",
	"flake.nix":               "nix-direnv evaluates it on cd",
	"flake.lock":              "nix-direnv evaluates it on cd",
	"shell.nix":               "nix-direnv evaluates it on cd",
	"default.nix":             "nix-direnv evaluates it on cd",
	"devenv.nix":              "devenv evaluates it on cd",
	"devenv.yaml":             "devenv evaluates it on cd",
	"mise.toml":               "mise runs its hooks on cd",
	".mise.toml":              "mise runs its hooks on cd",
	"mise.local.toml":         "mise runs its hooks on cd",
	".mise.local.toml":        "mise runs its hooks on cd",
	".pre-commit-config.yaml": "the pre-commit hook runs what it names",
	"lefthook.yml":            "the lefthook hook runs what it names",
	".lefthook.yml":           "the lefthook hook runs what it names",
	"lefthook.yaml":           "the lefthook hook runs what it names",
	".lefthook.yaml":          "the lefthook hook runs what it names",
	"lefthook-local.yml":      "the lefthook hook runs what it names",
	".lefthook-local.yml":     "the lefthook hook runs what it names",
	".exrc":                   "vim and neovim read it (exrc)",
	".nvimrc":                 "neovim reads it (exrc)",
	".nvim.lua":               "neovim reads it (exrc)",
	".dir-locals.el":          "Emacs evaluates it",
	".dir-locals-2.el":        "Emacs evaluates it",
	".mcp.json":               "agents start the servers it names",
	"opencode.json":           "opencode starts what it names",
	"opencode.jsonc":          "opencode starts what it names",
	"rust-toolchain":          "rustup reads it (a toolchain path runs)",
	"rust-toolchain.toml":     "rustup reads it (a toolchain path runs)",
	".devcontainer.json":      "dev containers run its initializeCommand on the host",
}

// autorunSuffixes are file name endings with the same meaning.
var autorunSuffixes = map[string]string{
	".just":           "just imports it",
	".mk":             "make includes it",
	".code-workspace": "VS Code reads its tasks and settings",
}

// autorunDirs are directories whose every file counts: editor and agent
// config, which can name commands to run on open or on a hook.
var autorunDirs = map[string]string{
	".vscode":       "VS Code runs its tasks and settings",
	".zed":          "Zed runs its tasks and settings",
	".idea":         "JetBrains IDEs read it",
	".devcontainer": "dev containers run its initializeCommand on the host",
	".claude":       "Claude Code runs its hooks",
	".pi":           "PI loads its extensions",
	".cursor":       "Cursor runs its hooks and MCP servers",
	".codex":        "Codex reads its config",
	".gemini":       "Gemini CLI reads its config",
	".opencode":     "opencode loads its plugins",
	".husky":        "husky's git hooks",
	".cargo":        "cargo runs its wrappers, runners and aliases",
	".mise":         "mise runs its hooks on cd",
}

// noNameDirs are where package managers unpack other people's trees. A
// Makefile there is not run by cd-ing into the project, so file names
// aren't candidates below them; git-shaped directories still are.
var noNameDirs = map[string]bool{"node_modules": true, "site-packages": true}

// hashLimit bounds how much of one candidate is read: a planted 100 GB
// Makefile must not stall the audit. Beyond it, size and mtime stand in.
const hashLimit = 16 << 20

// Snapshot is the audit's view of a write scope at one moment.
type Snapshot struct {
	Roots []string
	// files maps each candidate path to its fingerprint and reason.
	files map[string]candidate
	// configs maps each git config file to the set of "name\x00value" it
	// holds, includes followed, minus the keys gitKeySafe allows.
	configs map[string]map[string]gitFinding
	// configErrs maps a git config file that doesn't parse to its digest
	// and error.
	configErrs map[string]string
	// scripts maps each package.json to its scripts, or to nil with a
	// parse error in scriptErrs.
	scripts    map[string]map[string]string
	scriptErrs map[string]string
	// errs maps a path the walk couldn't read to the error.
	errs map[string]string

	home       string
	globalHook []string // core.hooksPath values from the owner's global config
}

type candidate struct {
	fp, why string
}

// gitFinding is one git config key a session must not add: desc is the
// stderr text, which quotes the value; key, why and via are what the
// session record keeps.
type gitFinding struct {
	desc, key, why, via string
}

// TakeSnapshot walks roots. It never fails: what it can't read is recorded,
// and a path that becomes unreadable during a session is itself a finding.
func TakeSnapshot(roots []string) *Snapshot {
	sn := &Snapshot{
		files: map[string]candidate{}, configs: map[string]map[string]gitFinding{},
		configErrs: map[string]string{}, scripts: map[string]map[string]string{},
		scriptErrs: map[string]string{}, errs: map[string]string{},
	}
	sn.home, _ = os.UserHomeDir()
	sn.globalHook = globalHooksPaths(sn.home)
	for _, r := range roots {
		sn.Roots = append(sn.Roots, realPath(r))
	}
	sn.Roots = outermost(sn.Roots)
	for _, r := range sn.Roots {
		// A mount can be a single file, such as ~/.gitconfig: any change to
		// it counts, since a host program loads it.
		if fi, err := os.Lstat(r); err == nil && !fi.IsDir() {
			sn.files[r] = candidate{fp: fingerprint(r), why: "a read-write mounted file, which host programs may load"}
			continue
		}
		sn.walk(r, rootCtx(r))
	}
	return sn
}

// realPath resolves links in p's longest existing prefix, so two spellings
// of one place (macOS /var and /private/var) compare equal even when the
// rest doesn't exist.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}

// outermost drops roots inside other roots, so nothing is walked twice.
func outermost(roots []string) []string {
	sort.Strings(roots)
	var out []string
	for _, r := range roots {
		if len(out) > 0 && within(r, out[len(out)-1]) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (sn *Snapshot) inScope(p string) bool {
	for _, r := range sn.Roots {
		if within(p, r) {
			return true
		}
	}
	return false
}

// walkCtx is what a directory's ancestors make of its files.
type walkCtx struct {
	autorun string // set inside an autorun directory: the reason
	noNames bool   // inside node_modules and the like
	hook    string // set inside a git hooks directory: the reason
	jj      bool   // inside .jj
}

// rootCtx starts a root with what its own path implies: a read-write mount
// of ~/.claude is an autorun directory all through.
func rootCtx(root string) walkCtx {
	var c walkCtx
	for _, part := range strings.Split(root, string(filepath.Separator)) {
		lp := strings.ToLower(part)
		if why, ok := autorunDirs[lp]; ok {
			c.autorun = why
		}
		if lp == ".jj" {
			c.jj = true
		}
	}
	return c
}

// gitShaped reports whether a directory's entries make it look like a git
// directory, whatever it is called: HEAD, and config, commondir, objects or
// refs. git itself wants HEAD, objects and refs; this is wider on purpose,
// since the danger is in config and commondir.
func gitShaped(names map[string]os.DirEntry) bool {
	if names["head"] == nil {
		return false
	}
	for _, n := range []string{"config", "commondir", "objects", "refs"} {
		if names[n] != nil {
			return true
		}
	}
	return false
}

func (sn *Snapshot) walk(dir string, ctx walkCtx) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		sn.errs[dir] = errText(err)
		return
	}
	names := map[string]os.DirEntry{}
	for _, e := range ents {
		names[strings.ToLower(e.Name())] = e
	}
	isGit := gitShaped(names)
	if isGit {
		sn.gitDir(dir, names)
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		ln := strings.ToLower(e.Name())
		if e.IsDir() {
			c := ctx
			if isGit && ln == "objects" {
				continue // content-addressed, often huge, and nobody runs a command in it
			}
			if isGit && ln == "hooks" {
				c.hook = "git hook"
			}
			if why, ok := autorunDirs[ln]; ok && !ctx.noNames {
				c.autorun = why
			}
			if noNameDirs[ln] {
				c.noNames = true
			}
			if ln == ".jj" {
				c.jj = true
			}
			sn.walk(p, c)
			continue
		}
		sn.classify(p, ln, e, ctx, isGit, filepath.Base(dir))
	}
}

// classify records p if it is a candidate. e is not a directory: a file, a
// symlink (to anything, directories included), or something stranger.
func (sn *Snapshot) classify(p, ln string, e os.DirEntry, ctx walkCtx, inGit bool, parent string) {
	why := ""
	switch {
	case ctx.hook != "" && !strings.HasSuffix(ln, ".sample"):
		why = ctx.hook
	case ctx.autorun != "":
		why = ctx.autorun
	case ln == ".git":
		why = "a .git file or link points git at another directory"
	case inGit && ln == "commondir":
		why = "commondir points git at another directory's config and hooks"
	case inGit && ln == "hooks":
		why = "the hooks directory is a link"
	case inGit && (ln == "config" || ln == "config.worktree") && e.Type()&fs.ModeSymlink != 0:
		why = "git config is a link"
	case ln == "hgrc" && strings.EqualFold(parent, ".hg"):
		why = "Mercurial runs its hooks"
	case ctx.jj && ln == "config.toml":
		why = "jj reads it"
	case ctx.noNames:
	case ln == "package.json":
		sn.packageJSON(p)
	default:
		if w, ok := autorunFiles[ln]; ok {
			why = w
		} else if w, ok := autorunDirs[ln]; ok {
			why = w // a link where an autorun directory goes
		} else {
			for suf, w := range autorunSuffixes {
				if strings.HasSuffix(ln, suf) {
					why = w
				}
			}
		}
	}
	if why != "" {
		if _, seen := sn.files[p]; !seen {
			sn.files[p] = candidate{fp: fingerprint(p), why: why}
		}
	}
}

// gitDir records a git-shaped directory's configs and the hook directories
// they name beyond its own hooks/, which the walk covers.
func (sn *Snapshot) gitDir(dir string, names map[string]os.DirEntry) {
	var entries []GitConfigEntry
	for _, n := range []string{"config", "config.worktree"} {
		if e := names[n]; e != nil {
			entries = append(entries, sn.config(filepath.Join(dir, e.Name()))...)
		}
	}
	// A worktree's gitdir takes its config and hooks from commondir.
	common := ""
	if e := names["commondir"]; e != nil {
		if b, err := readSmall(filepath.Join(dir, e.Name())); err == nil {
			if c := strings.TrimSpace(string(b)); c != "" {
				if !filepath.IsAbs(c) {
					c = filepath.Join(dir, c)
				}
				common = filepath.Clean(c)
				if sn.inScope(common) {
					entries = append(entries, sn.config(filepath.Join(common, "config"))...)
				}
			}
		}
	}
	var hookDirs []string
	if common != "" {
		hookDirs = append(hookDirs, filepath.Join(common, "hooks"))
	}
	work := dir // where hooks run: the worktree, or a bare repository itself
	if strings.EqualFold(filepath.Base(dir), ".git") {
		work = filepath.Dir(dir)
	}
	paths := append([]string{}, sn.globalHook...)
	for _, e := range entries {
		if e.Section == "core" && !e.HasSub && e.Key == "hookspath" && e.Value != "" {
			paths = append(paths, e.Value)
		}
	}
	for _, v := range paths {
		v = expand(v, sn.home)
		if !filepath.IsAbs(v) {
			v = filepath.Join(work, v)
		}
		hookDirs = append(hookDirs, filepath.Clean(v))
	}
	for _, h := range hookDirs {
		if sn.inScope(h) {
			sn.hookDir(h, "git hook (core.hooksPath or commondir)")
		}
	}
}

// hookDir records every file under a hook directory outside the default
// one. The walk may reach the same files again; the first reason stays.
func (sn *Snapshot) hookDir(dir, why string) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		sn.files[dir] = candidate{fp: fingerprint(dir), why: "the hooks directory is a link"}
		return
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			sn.errs[p] = errText(err)
			return nil
		}
		if d.IsDir() || strings.HasSuffix(strings.ToLower(d.Name()), ".sample") {
			return nil
		}
		if _, seen := sn.files[p]; !seen {
			sn.files[p] = candidate{fp: fingerprint(p), why: why}
		}
		return nil
	})
}

// config parses one git config file, following include.path and every
// includeIf.*.path whatever its condition, and records what a session must
// not add. It returns every entry, safe ones too, for core.hooksPath.
func (sn *Snapshot) config(path string) []GitConfigEntry {
	set := map[string]gitFinding{}
	var all []GitConfigEntry
	var parseErr string
	var follow func(p string, depth int, via string)
	follow = func(p string, depth int, via string) {
		if depth > 10 { // git's own limit
			parseErr = "includes nest deeper than git allows"
			return
		}
		b, err := readSmall(p)
		if err != nil {
			if depth == 0 && !os.IsNotExist(err) {
				parseErr = errText(err)
			}
			return // git skips a missing include
		}
		es, err := ParseGitConfig(b)
		if err != nil {
			parseErr = fmt.Sprintf("%s: %v", p, err)
			return
		}
		for _, e := range es {
			all = append(all, e)
			if !gitKeySafe(e) {
				v := e.Value
				if e.Implicit {
					v = "(true)"
				}
				why := gitKeyWhy(e)
				desc := e.Name() + " = " + v + " (" + why
				if via != "" {
					desc += "; from " + via
				}
				set[e.Name()+"\x00"+v+"\x00"+via] = gitFinding{desc: desc + ")", key: e.Name(), why: why, via: via}
			}
			isInclude := e.Key == "path" && (e.Section == "include" && !e.HasSub || e.Section == "includeif" && e.HasSub)
			if isInclude && e.Value != "" {
				inc := expand(e.Value, sn.home)
				if !filepath.IsAbs(inc) {
					inc = filepath.Join(filepath.Dir(p), inc)
				}
				follow(inc, depth+1, inc)
			}
		}
	}
	follow(path, 0, "")
	sn.configs[path] = set
	if parseErr != "" {
		sn.configErrs[path] = fingerprint(path) + "\x00" + parseErr
	}
	return all
}

// packageJSON records a package.json's scripts: what `npm run`, `npm
// install` and their lifecycle hooks run.
func (sn *Snapshot) packageJSON(p string) {
	b, err := readSmall(p)
	if err != nil {
		sn.scriptErrs[p] = fingerprint(p) + "\x00" + errText(err)
		return
	}
	var pkg struct {
		Scripts map[string]any `json:"scripts"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		sn.scriptErrs[p] = fingerprint(p) + "\x00" + err.Error()
		return
	}
	m := map[string]string{}
	for k, v := range pkg.Scripts {
		s, ok := v.(string)
		if !ok {
			bs, _ := json.Marshal(v)
			s = string(bs)
		}
		m[k] = s
	}
	sn.scripts[p] = m
}

// Compare lists what after has that before didn't: new or changed
// candidates, git config keys, package.json scripts, and paths that became
// unreadable. Removals aren't findings.
func (before *Snapshot) Compare(after *Snapshot) []Finding {
	var out []Finding
	for p, c := range after.files {
		b, ok := before.files[p]
		change := "new"
		switch {
		case !ok:
		case b.fp != c.fp:
			change = "changed"
		default:
			continue
		}
		out = append(out, Finding{Path: p, What: change + ": " + c.why + describe(c.fp),
			Kind: "file", Change: change, Why: c.why, Link: linkTarget(c.fp)})
	}
	for p, set := range after.configs {
		for k, g := range set {
			if _, ok := before.configs[p][k]; !ok {
				out = append(out, Finding{Path: p, What: "git config " + g.desc,
					Kind: "git-config", Change: "new", Key: g.key, Why: g.why, Via: g.via})
			}
		}
	}
	for p, e := range after.configErrs {
		if before.configErrs[p] != e {
			_, msg, _ := strings.Cut(e, "\x00")
			out = append(out, Finding{Path: p, What: "git config can't be read, so it can't be audited: " + msg,
				Kind: "unreadable", Why: "git config", Error: msg})
		}
	}
	for p, m := range after.scripts {
		old := before.scripts[p]
		for k, v := range m {
			if ov, ok := old[k]; !ok || ov != v {
				verb := "new"
				if ok {
					verb = "changed"
				}
				out = append(out, Finding{Path: p, What: fmt.Sprintf("%s script %q: %s (npm runs it)", verb, k, v),
					Kind: "script", Change: verb, Key: k, Why: "npm runs it"})
			}
		}
	}
	for p, e := range after.scriptErrs {
		if before.scriptErrs[p] != e {
			_, msg, _ := strings.Cut(e, "\x00")
			out = append(out, Finding{Path: p, What: "package.json can't be read, so its scripts can't be audited: " + msg,
				Kind: "unreadable", Why: "package.json scripts", Error: msg})
		}
	}
	for p, e := range after.errs {
		if _, ok := before.errs[p]; !ok {
			out = append(out, Finding{Path: p, What: "can't be read, so it can't be audited: " + e,
				Kind: "unreadable", Error: e})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].What < out[j].What
	})
	return out
}

// describe adds a link's target to a finding.
func describe(fp string) string {
	if t := linkTarget(fp); t != "" {
		return " (a link to " + t + ")"
	}
	return ""
}

// linkTarget is a link's target from its fingerprint, "" for anything else.
func linkTarget(fp string) string {
	t, ok := strings.CutPrefix(fp, "link:")
	if !ok {
		return ""
	}
	t, _, _ = strings.Cut(t, "\x00")
	return t
}

// fingerprint identifies a candidate's content without following it during
// the walk: a regular file by mode, size and a hash; a link by its target
// and, read-only, what that target holds; anything else by its type, since
// opening a FIFO would block.
func fingerprint(p string) string {
	fi, err := os.Lstat(p)
	if err != nil {
		return "missing"
	}
	switch m := fi.Mode(); {
	case m&fs.ModeSymlink != 0:
		t, _ := os.Readlink(p)
		return "link:" + t + "\x00" + targetPrint(p)
	case m.IsRegular():
		return fmt.Sprintf("file %o %d %s", m.Perm(), fi.Size(), hashFile(p, fi))
	default:
		return "type " + m.Type().String()
	}
}

// targetPrint is what a link points at: a file's fingerprint, or for a
// directory a digest of its files' fingerprints, bounded.
func targetPrint(link string) string {
	fi, err := os.Stat(link)
	if err != nil {
		return "dangling"
	}
	if fi.Mode().IsRegular() {
		return fmt.Sprintf("file %o %d %s", fi.Mode().Perm(), fi.Size(), hashFile(link, fi))
	}
	if !fi.IsDir() {
		return "type " + fi.Mode().Type().String()
	}
	dir, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "dangling"
	}
	h := sha256.New()
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if n++; n > 2000 {
			return filepath.SkipAll
		}
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(h, "%s\x00%s\n", rel, fingerprint(p))
		return nil
	})
	return "dir " + hex.EncodeToString(h.Sum(nil))
}

func hashFile(p string, fi os.FileInfo) string {
	f, err := os.Open(p)
	if err != nil {
		return "unreadable"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, hashLimit)); err != nil {
		return "unreadable"
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if fi.Size() > hashLimit {
		sum += fmt.Sprintf(" mtime %d", fi.ModTime().UnixNano())
	}
	return sum
}

// readSmall reads a regular file of at most hashLimit bytes, refusing
// anything else: a FIFO named config must not hang the audit.
func readSmall(p string) ([]byte, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s)", fi.Mode().Type())
	}
	if fi.Size() > hashLimit {
		return nil, fmt.Errorf("larger than %d MiB", hashLimit>>20)
	}
	return os.ReadFile(p)
}

func errText(err error) string {
	if pe, ok := err.(*fs.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// globalHooksPaths are core.hooksPath values in the owner's global git
// config, which apply to every repository without one of its own.
func globalHooksPaths(home string) []string {
	var files []string
	if home != "" {
		files = append(files, filepath.Join(home, ".gitconfig"))
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		files = append(files, filepath.Join(x, "git", "config"))
	} else if home != "" {
		files = append(files, filepath.Join(home, ".config", "git", "config"))
	}
	var out []string
	for _, f := range files {
		b, err := readSmall(f)
		if err != nil {
			continue
		}
		es, err := ParseGitConfig(b)
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.Section == "core" && !e.HasSub && e.Key == "hookspath" && e.Value != "" {
				out = append(out, e.Value)
			}
		}
	}
	return out
}
