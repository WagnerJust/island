package island

// `island add`: turn a link or a local path into a pinned tools.json entry
// or a skill under skills/, checking what it brings before writing anything.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// AddOptions are add's flags.
type AddOptions struct {
	// Name overrides the tool's or skill's name.
	Name string
	// Bins limits the executables taken from an archive.
	Bins []string
	// Package keeps the whole tree instead of only the executables.
	Package bool
}

// source is a parsed SOURCE argument.
type source struct {
	kind        string // release, repo, url, local
	repo        string // owner/name, for release and repo
	tag, asset  string // release: tag ("" is latest), a hand-picked asset
	ref, subdir string // repo: branch, tag or commit; a folder in it
	url, path   string
}

var shorthand = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(@[^/\s]+)?$`)

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}

func parseSource(s string) (source, error) {
	if p := expandHome(s); !strings.Contains(s, "://") {
		if _, err := os.Stat(p); err == nil {
			abs, err := filepath.Abs(p)
			return source{kind: "local", path: abs}, err
		}
	}
	rest := s
	for _, pre := range []string{"https://", "http://"} {
		rest = strings.TrimPrefix(rest, pre)
	}
	if strings.HasPrefix(rest, "www.github.com/") {
		rest = strings.TrimPrefix(rest, "www.")
	}
	if strings.HasPrefix(rest, "github.com/") {
		parts := strings.Split(strings.Trim(strings.TrimPrefix(rest, "github.com/"), "/"), "/")
		if len(parts) < 2 {
			return source{}, fmt.Errorf("%s: a GitHub link needs an owner and a repo", s)
		}
		repo := parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
		p := parts[2:]
		switch {
		case len(p) == 0:
			return source{kind: "repo", repo: repo, ref: "HEAD"}, nil
		case p[0] == "releases" && len(p) >= 4 && p[1] == "latest" && p[2] == "download":
			return source{kind: "release", repo: repo, asset: p[len(p)-1]}, nil
		case p[0] == "releases" && (len(p) == 1 || p[1] == "latest"):
			return source{kind: "release", repo: repo}, nil
		case p[0] == "releases" && p[1] == "tag" && len(p) >= 3:
			return source{kind: "release", repo: repo, tag: strings.Join(p[2:], "/")}, nil
		case p[0] == "releases" && p[1] == "download" && len(p) >= 4:
			return source{kind: "release", repo: repo, tag: strings.Join(p[2:len(p)-1], "/"), asset: p[len(p)-1]}, nil
		case p[0] == "tree" && len(p) >= 2:
			return source{kind: "repo", repo: repo, ref: p[1], subdir: strings.Join(p[2:], "/")}, nil
		}
		return source{}, fmt.Errorf("%s: link to a release (…/releases/tag/v1.2), a repo, or a folder (…/tree/main/dir)", s)
	}
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		return source{kind: "url", url: s}, nil
	}
	if shorthand.MatchString(s) {
		repo, tag, _ := strings.Cut(s, "@")
		return source{kind: "release", repo: repo, tag: tag}, nil
	}
	return source{}, fmt.Errorf("%s: no such file, and not a link or owner/repo", s)
}

var (
	nameNoise = regexp.MustCompile(`[-_.](linux|musl|gnu|gnueabihf|static|unknown|pc|x86_64|x86-64|amd64|x64|aarch64|arm64|v?\d+(\.\d+)*)$`)
	nameBad   = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// cleanName makes a tool name from a file name: jq-linux-arm64 is jq,
// just-1.59.0-x86_64-unknown-linux-musl.tar.gz is just.
func cleanName(file string) string {
	n := strings.ToLower(file)
	for _, ext := range []string{".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tbz", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".tar", ".zip", ".gz", ".exe"} {
		n = strings.TrimSuffix(n, ext)
	}
	for {
		m := nameNoise.ReplaceAllString(n, "")
		if m == n || m == "" {
			break
		}
		n = m
	}
	return strings.Trim(nameBad.ReplaceAllString(n, "-"), "-_")
}

// Add adds source to the island directory dir.
func Add(dir, src string, o AddOptions) error {
	if o.Name != "" && !validName(o.Name) {
		return fmt.Errorf("--name %q: lowercase letters, digits, - and _", o.Name)
	}
	s, err := parseSource(src)
	if err != nil {
		return err
	}
	switch s.kind {
	case "release":
		return addRelease(dir, s, o)
	case "repo":
		return addRepo(dir, s, o)
	case "url":
		return addURL(dir, s, o)
	}
	return addLocal(dir, s, o)
}

func repoName(repo string) string { return cleanName(repo[strings.Index(repo, "/")+1:]) }

func pick(o AddOptions, fallback string) string {
	if o.Name != "" {
		return o.Name
	}
	return fallback
}

// check opens a downloaded or local file the way build will, for arch, and
// says what it brings, so a wrong pick fails now and not at build time.
func check(path, file, arch string, tool Tool) (string, error) {
	k := kind(file)
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		k = "dir"
	}
	if tool.Package {
		tmp, err := os.MkdirTemp("", "island-check-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		if err := unpackTree(path, k, filepath.Join(tmp, "p"), tool.Subdir); err != nil {
			return "", err
		}
		desc := "/opt/src/" + tool.Name
		if fi, err := os.Stat(filepath.Join(tmp, "p", "bin")); err == nil && fi.IsDir() {
			desc += ", its bin/ on PATH"
		}
		return desc, nil
	}
	bins, scratch, err := pickBins(path, file, k, arch, tool.Name, tool.Bins)
	os.RemoveAll(scratch)
	if err != nil {
		return "", err
	}
	var names []string
	for _, b := range bins {
		names = append(names, b.name)
	}
	return strings.Join(names, ", "), nil
}

func addRelease(dir string, s source, o AddOptions) error {
	rel, err := githubRelease(s.repo, s.tag)
	if err != nil {
		return err
	}
	tool := Tool{Name: pick(o, repoName(s.repo)), From: "github.com/" + s.repo + "@" + rel.Tag,
		Package: o.Package, Bins: o.Bins, Files: map[string]ToolFile{}}
	chosen := map[string]ghAsset{}
	if s.asset != "" {
		var hint ghAsset
		for _, a := range rel.Assets {
			if a.Name == s.asset {
				hint = a
			}
		}
		if hint.Name == "" {
			return fmt.Errorf("release %s of %s has no asset %s", rel.Tag, s.repo, s.asset)
		}
		for _, arch := range Arches {
			for _, t := range archTokens[arch] {
				if token(strings.ToLower(hint.Name), t) {
					chosen[arch] = hint
				}
			}
		}
		if len(chosen) == 0 {
			// No architecture in its name (an install script, a fat
			// archive): pin that one file, and let its contents say what it
			// runs on.
			return addURL(dir, source{kind: "url", url: hint.URL}, o)
		}
		for _, arch := range Arches {
			if _, ok := chosen[arch]; !ok {
				if a, ok := counterpart(rel.Assets, hint.Name, arch); ok {
					chosen[arch] = a
				}
			}
		}
	} else {
		for _, arch := range Arches {
			if a, _ := pickAsset(rel.Assets, arch); a.Name != "" {
				chosen[arch] = a
			}
		}
	}
	if len(chosen) == 0 {
		var names []string
		for _, a := range rel.Assets {
			names = append(names, a.Name)
		}
		return fmt.Errorf("release %s of %s has no Linux amd64 or arm64 build (assets: %s). Pass one asset's link to pick it, or the repo's link (https://github.com/%s) to add its source", rel.Tag, s.repo, orNone(names), s.repo)
	}
	fmt.Printf("%s %s\n", s.repo, rel.Tag)
	for _, arch := range Arches {
		a, ok := chosen[arch]
		if !ok {
			fmt.Printf("  %-6s none in this release: a build on an %s host will fail\n", arch, arch)
			continue
		}
		path, sum, err := Fetch(a.URL, "")
		if err != nil {
			return err
		}
		if d := strings.TrimPrefix(a.Digest, "sha256:"); d != "" && d != a.Digest && d != sum {
			return fmt.Errorf("%s: downloaded sha256 %s, but GitHub lists %s", a.Name, sum, d)
		}
		got, err := check(path, a.Name, arch, tool)
		if err != nil {
			return fmt.Errorf("%s (%s): %w", a.Name, arch, err)
		}
		fmt.Printf("  %-6s %s -> %s\n", arch, a.Name, got)
		tool.Files[arch] = ToolFile{URL: a.URL, SHA256: sum, Name: a.Name}
	}
	return saveTool(dir, tool)
}

func addRepo(dir string, s source, o AddOptions) error {
	sha, err := githubCommit(s.repo, s.ref)
	if err != nil {
		return err
	}
	file := repoName(s.repo) + "-" + sha[:12] + ".tar.gz"
	url := githubCodeload + "/" + s.repo + "/tar.gz/" + sha
	path, sum, err := Fetch(url, "")
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "island-repo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tree := filepath.Join(tmp, "t")
	if err := unpackTree(path, "tgz", tree, s.subdir); err != nil {
		return err
	}
	at := s.repo + "@" + sha[:12]
	if s.subdir != "" {
		at += ":" + s.subdir
	}
	if _, err := os.Stat(filepath.Join(tree, "SKILL.md")); err == nil {
		base := repoName(s.repo)
		if s.subdir != "" {
			base = cleanName(filepath.Base(s.subdir))
		}
		return addSkill(dir, tree, pick(o, base), "github.com/"+at)
	}
	name := repoName(s.repo)
	if s.subdir != "" {
		name = cleanName(filepath.Base(s.subdir))
	}
	tool := Tool{Name: pick(o, name), From: "github.com/" + at, Package: true, Subdir: s.subdir,
		Files: map[string]ToolFile{"any": {URL: url, SHA256: sum, Name: file}}}
	got, err := check(path, file, "any", tool)
	if err != nil {
		return err
	}
	fmt.Printf("%s: source at commit %s -> %s\n", s.repo, sha[:12], got)
	if len(o.Bins) > 0 {
		fmt.Println("  (--bin is for archives of binaries; a repo is added whole)")
	}
	return saveTool(dir, tool)
}

// archesOf says which architectures a file or tree serves: the one its ELF
// binaries are built for, or "any".
func archesOf(path, file string, tool Tool) (string, string, error) {
	if tool.Package {
		k := kind(file)
		tree := path
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			tmp, err := os.MkdirTemp("", "island-arch-")
			if err != nil {
				return "", "", err
			}
			defer os.RemoveAll(tmp)
			tree = filepath.Join(tmp, "p")
			if err := unpackTree(path, k, tree, tool.Subdir); err != nil {
				return "", "", err
			}
		}
		arch := treeArch(tree)
		got, err := check(path, file, arch, tool)
		return arch, got, err
	}
	var works []string
	var lastErr error
	got := ""
	for _, arch := range Arches {
		g, err := check(path, file, arch, tool)
		if err != nil {
			lastErr = err
			continue
		}
		works = append(works, arch)
		got = g
	}
	switch len(works) {
	case 0:
		return "", "", lastErr
	case 1:
		return works[0], got, nil
	}
	return "any", got, nil
}

func addURL(dir string, s source, o AddOptions) error {
	file := ToolFile{URL: s.url}.fileName()
	path, sum, err := Fetch(s.url, "")
	if err != nil {
		return err
	}
	tool := Tool{Name: pick(o, cleanName(file)), From: s.url, Package: o.Package, Bins: o.Bins}
	arch, got, err := archesOf(path, file, tool)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	fmt.Printf("%s (%s) -> %s\n", file, arch, got)
	tool.Files = map[string]ToolFile{arch: {URL: s.url, SHA256: sum, Name: file}}
	return saveTool(dir, tool)
}

func addLocal(dir string, s source, o AddOptions) error {
	fi, err := os.Stat(s.path)
	if err != nil {
		return err
	}
	if within(s.path, filepath.Join(dir, toolsDir)) || within(s.path, filepath.Join(dir, skillsDir)) {
		return fmt.Errorf("%s is already inside the island's %s or %s", s.path, toolsDir, skillsDir)
	}
	base := filepath.Base(s.path)
	if fi.IsDir() {
		if _, err := os.Stat(filepath.Join(s.path, "SKILL.md")); err == nil {
			return addSkill(dir, s.path, pick(o, cleanName(base)), s.path)
		}
		o.Package = true
	}
	tool := Tool{Name: pick(o, cleanName(base)), From: s.path, Package: o.Package, Bins: o.Bins}
	if !validName(tool.Name) {
		return fmt.Errorf("can't make a tool name from %s; pass --name", base)
	}
	arch, got, err := archesOf(s.path, base, tool)
	if err != nil {
		return fmt.Errorf("%s: %w", base, err)
	}
	rel := filepath.ToSlash(filepath.Join(toolsDir, arch, tool.Name, base))
	dst := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.RemoveAll(filepath.Dir(dst)); err != nil {
		return err
	}
	if fi.IsDir() {
		err = copyTree(s.path, dst)
	} else {
		var r *os.File
		if r, err = os.Open(s.path); err == nil {
			err = writeFile(dst, r, fi.Mode().Perm())
			r.Close()
		}
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s (%s) -> %s, copied to %s\n", base, arch, got, rel)
	tool.Files = map[string]ToolFile{arch: {Path: rel}}
	return saveTool(dir, tool)
}

// addSkill copies a skill directory into dir/skills/name, replacing one of
// that name.
func addSkill(dir, from, name, origin string) error {
	if !validName(name) {
		return fmt.Errorf("can't make a skill name from %s; pass --name", origin)
	}
	dst := filepath.Join(dir, skillsDir, name)
	_, existed := os.Stat(dst)
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := copyTree(from, dst); err != nil {
		return err
	}
	verb := "added"
	if existed == nil {
		verb = "replaced"
	}
	fmt.Printf("skill %s %s, from %s, in %s\n", name, verb, origin, filepath.Join(skillsDir, name))
	return nil
}

// saveTool merges tool into dir's tools.json: a tool of the same name keeps
// its files for other architectures, so adding the arm64 build and then the
// amd64 one gives a tool with both.
func saveTool(dir string, tool Tool) error {
	if !validName(tool.Name) {
		return fmt.Errorf("can't make a tool name from %s; pass --name", tool.From)
	}
	t, err := LoadTools(dir)
	if err != nil {
		return err
	}
	if i := t.find(tool.Name); i >= 0 {
		old := t.Tools[i]
		if old.Package != tool.Package {
			return fmt.Errorf("%s is already a %s; remove it first (island tools %s rm %s)",
				tool.Name, map[bool]string{true: "package", false: "binary tool"}[old.Package], filepath.Base(dir), tool.Name)
		}
		// Keep the old builds for other architectures (an "any" one too:
		// For prefers the exact one), unless the new one is for any, or
		// they were added with a different selection, which was never
		// checked against them.
		same := old.Subdir == tool.Subdir && strings.Join(old.Bins, ",") == strings.Join(tool.Bins, ",")
		if _, all := tool.Files["any"]; !all {
			for a, f := range old.Files {
				if _, set := tool.Files[a]; set {
					continue
				}
				if !same {
					fmt.Printf("  dropped %s's %s build: it was added with a different --bin; add it again\n", tool.Name, a)
					continue
				}
				tool.Files[a] = f
			}
		}
		t.Tools[i] = tool
	} else {
		t.Tools = append(t.Tools, tool)
	}
	if err := t.Save(dir); err != nil {
		return err
	}
	var as []string
	for a := range tool.Files {
		as = append(as, a)
	}
	sort.Strings(as)
	fmt.Printf("%s in %s for %s. Rebuild to use it: island build %s\n", tool.Name, ToolsFile, strings.Join(as, ", "), filepath.Base(dir))
	return nil
}

// Remove takes a tool out of tools.json (and its files out of tools/), or a
// skill out of skills/.
func Remove(dir, name string) error {
	t, err := LoadTools(dir)
	if err != nil {
		return err
	}
	if i := t.find(name); i >= 0 {
		// Only what add made, tools/<arch>/<name>/<file>: a hand-written
		// path is the owner's file, and its directory may be the island.
		for a, f := range t.Tools[i].Files {
			parts := strings.Split(f.Path, "/")
			if len(parts) == 4 && parts[0] == toolsDir && parts[1] == a && parts[2] == name {
				os.RemoveAll(filepath.Join(dir, toolsDir, a, name))
			} else if f.Path != "" {
				fmt.Printf("  left %s in place: add didn't put it there\n", f.Path)
			}
		}
		t.Tools = append(t.Tools[:i], t.Tools[i+1:]...)
		if err := t.Save(dir); err != nil {
			return err
		}
		fmt.Printf("removed tool %s\n", name)
		return nil
	}
	if validName(name) {
		p := filepath.Join(dir, skillsDir, name)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			if err := os.RemoveAll(p); err != nil {
				return err
			}
			fmt.Printf("removed skill %s\n", name)
			return nil
		}
	}
	return fmt.Errorf("%s has no tool or skill named %s", filepath.Base(dir), name)
}

// Describe lists dir's tools and skills.
func Describe(dir string) (string, error) {
	t, err := LoadTools(dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, tool := range t.Tools {
		what := "binaries"
		if tool.Package {
			what = "package"
		}
		if len(tool.Bins) > 0 {
			what += " " + strings.Join(tool.Bins, ", ")
		}
		fmt.Fprintf(&b, "  %-16s %-8s %-12s %s\n", tool.Name, what, tool.archList(), tool.From)
	}
	for _, s := range Skills(dir) {
		fmt.Fprintf(&b, "  %-16s %-8s %-12s %s\n", s, "skill", "any", filepath.Join(skillsDir, s))
	}
	return b.String(), nil
}
