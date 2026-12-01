package island

// tools.json: what `island add` put in an island, pinned, and how `build`
// adds it to the image the same way for every engine.
//
// An island directory may hold, besides its Dockerfile:
//
//	tools.json   binaries and packages, each pinned per architecture: a URL
//	             with its sha256, or a file under tools/
//	tools/       the local files tools.json names
//	skills/      skill directories, copied to /opt/skills in the image
//
// build stages what the image needs in .island-build/ inside the island
// directory, writes a Dockerfile there that is the island's own plus a few
// COPY lines, and builds with -f pointing at it. The context stays the
// island directory, so the Dockerfile's own COPYs mean what they always did,
// and nothing is copied out of it (a pi island keeps auth.json there).
// docker, krun and Apple's container all build this way, so a tool reaches
// every isolation on every host; seatbelt has no image and ignores them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	ToolsFile = "tools.json"
	toolsDir  = "tools"
	skillsDir = "skills"
	stageDir  = ".island-build"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Tools is tools.json.
type Tools struct {
	Tools []Tool `json:"tools"`
}

// Tool is one binary set or package.
type Tool struct {
	// Name is the tool's name, and a lone binary's name in the image.
	Name string `json:"name"`
	// From is what it was added from, for people reading the file.
	From string `json:"from,omitempty"`
	// Package keeps the whole tree, at /opt/src/<name>, with its bin/ (if
	// any) on PATH. Otherwise only executables are taken, into
	// /usr/local/bin.
	Package bool `json:"package,omitempty"`
	// Subdir takes only that part of a package.
	Subdir string `json:"subdir,omitempty"`
	// Bins limits which executables are taken from an archive.
	Bins []string `json:"bins,omitempty"`
	// Files is the file to use per architecture: amd64, arm64, or any.
	Files map[string]ToolFile `json:"files"`
}

// ToolFile is one pinned file: a download or a path under tools/.
type ToolFile struct {
	URL    string `json:"url,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Path   string `json:"path,omitempty"`
	// Name is the file's name when the URL doesn't end in it; it says
	// whether the file is an archive.
	Name string `json:"name,omitempty"`
}

func (f ToolFile) fileName() string {
	switch {
	case f.Name != "":
		return f.Name
	case f.Path != "":
		return filepath.Base(f.Path)
	}
	u := f.URL
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return u[strings.LastIndex(u, "/")+1:]
}

// For picks the file for arch: its own, else one for any architecture.
func (t Tool) For(arch string) (ToolFile, bool) {
	if f, ok := t.Files[arch]; ok {
		return f, true
	}
	f, ok := t.Files["any"]
	return f, ok
}

func (t Tool) archList() string {
	var as []string
	for a := range t.Files {
		as = append(as, a)
	}
	sort.Strings(as)
	return strings.Join(as, ", ")
}

// LoadTools reads dir's tools.json; no file is no tools.
func LoadTools(dir string) (*Tools, error) {
	b, err := os.ReadFile(filepath.Join(dir, ToolsFile))
	if os.IsNotExist(err) {
		return &Tools{}, nil
	}
	if err != nil {
		return nil, err
	}
	var t Tools
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ToolsFile), err)
	}
	for _, tool := range t.Tools {
		if !validName(tool.Name) {
			return nil, fmt.Errorf("%s: tool name %q must be lowercase letters, digits, - and _", ToolsFile, tool.Name)
		}
		for a, f := range tool.Files {
			if a != "any" && !contains(Arches, a) {
				return nil, fmt.Errorf("%s: tool %s: architecture %q isn't amd64, arm64 or any", ToolsFile, tool.Name, a)
			}
			if (f.URL == "") == (f.Path == "") {
				return nil, fmt.Errorf("%s: tool %s (%s) needs exactly one of url and path", ToolsFile, tool.Name, a)
			}
			if f.URL != "" && !sha256Hex.MatchString(f.SHA256) {
				return nil, fmt.Errorf("%s: tool %s (%s): a url needs its sha256, 64 lowercase hex digits", ToolsFile, tool.Name, a)
			}
			if f.Path != "" {
				if _, ok := safeRel(f.Path); !ok {
					return nil, fmt.Errorf("%s: tool %s: path %q leaves the island directory", ToolsFile, tool.Name, f.Path)
				}
			}
		}
	}
	return &t, nil
}

// Save writes tools.json, or removes it when no tools are left.
func (t *Tools) Save(dir string) error {
	p := filepath.Join(dir, ToolsFile)
	if len(t.Tools) == 0 {
		err := os.Remove(p)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sort.Slice(t.Tools, func(i, j int) bool { return t.Tools[i].Name < t.Tools[j].Name })
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (t *Tools) find(name string) int {
	for i, tool := range t.Tools {
		if tool.Name == name {
			return i
		}
	}
	return -1
}

// Skills lists the skill directories in dir/skills.
func Skills(dir string) []string {
	es, _ := os.ReadDir(filepath.Join(dir, skillsDir))
	var out []string
	for _, e := range es {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// BuildArch is the architecture an image built with these build args is
// for: the --platform they name, else the host's. A FROM --platform in the
// Dockerfile isn't seen.
func BuildArch(extra []string, host string) (string, error) {
	for i, a := range extra {
		v, ok := strings.CutPrefix(a, "--platform=")
		if !ok && a == "--platform" && i+1 < len(extra) {
			v, ok = extra[i+1], true
		}
		if !ok {
			continue
		}
		if strings.Contains(v, ",") {
			return "", fmt.Errorf("--platform %s: build adds tools for one architecture at a time", v)
		}
		arch := v[strings.LastIndex(v, "/")+1:]
		if !contains(Arches, arch) {
			return "", fmt.Errorf("--platform %s: tools are pinned for linux/amd64 and linux/arm64", v)
		}
		return arch, nil
	}
	return host, nil
}

// PrepareBuild stages s's tools and skills for arch. It returns the
// Dockerfile to build with (empty when there's nothing to add, so the build
// is exactly what it was before tools existed) and a cleanup that removes the
// staging directory.
func PrepareBuild(dir, arch string) (string, func(), error) {
	noop := func() {}
	t, err := LoadTools(dir)
	if err != nil {
		return "", noop, err
	}
	skills := Skills(dir)
	if len(t.Tools) == 0 && len(skills) == 0 {
		return "", noop, nil
	}
	df, err := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		return "", noop, err
	}
	stage := filepath.Join(dir, stageDir)
	cleanup := func() { os.RemoveAll(stage) }
	cleanup()
	fail := func(err error) (string, func(), error) {
		cleanup()
		return "", noop, err
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return fail(err)
	}

	var bins, pkgs, paths []string
	owner := map[string]string{}
	for _, tool := range t.Tools {
		f, ok := tool.For(arch)
		if !ok {
			return fail(fmt.Errorf("tool %s has no %s build (it has %s). Add one: island add %s <%s file or link> --name %s",
				tool.Name, arch, tool.archList(), filepath.Base(dir), arch, tool.Name))
		}
		src := filepath.Join(dir, filepath.FromSlash(f.Path))
		if f.URL != "" {
			fmt.Fprintf(os.Stderr, "island: %s: %s\n", tool.Name, f.URL)
			if src, _, err = Fetch(f.URL, f.SHA256); err != nil {
				return fail(err)
			}
		}
		k := kind(f.fileName())
		if fi, err := os.Stat(src); err != nil {
			return fail(fmt.Errorf("tool %s: %w", tool.Name, err))
		} else if fi.IsDir() {
			k = "dir"
		}
		if tool.Package {
			dst := filepath.Join(stage, "src", tool.Name)
			if err := unpackTree(src, k, dst, tool.Subdir); err != nil {
				return fail(fmt.Errorf("tool %s: %w", tool.Name, err))
			}
			pkgs = append(pkgs, tool.Name)
			if fi, err := os.Stat(filepath.Join(dst, "bin")); err == nil && fi.IsDir() {
				paths = append(paths, "/opt/src/"+tool.Name+"/bin")
			}
			continue
		}
		found, scratch, err := pickBins(src, f.fileName(), k, arch, tool.Name, tool.Bins)
		if err != nil {
			os.RemoveAll(scratch)
			return fail(fmt.Errorf("tool %s: %w", tool.Name, err))
		}
		for _, b := range found {
			if prev, dup := owner[b.name]; dup {
				os.RemoveAll(scratch)
				return fail(fmt.Errorf("tools %s and %s both bring %s; limit one with --bin", prev, tool.Name, b.name))
			}
			owner[b.name] = tool.Name
			r, err := os.Open(b.path)
			if err != nil {
				os.RemoveAll(scratch)
				return fail(err)
			}
			err = writeFile(filepath.Join(stage, "bin", b.name), r, 0o755)
			r.Close()
			if err != nil {
				os.RemoveAll(scratch)
				return fail(err)
			}
			bins = append(bins, b.name)
		}
		os.RemoveAll(scratch)
	}

	var add strings.Builder
	add.WriteString("\n# Added by island build from tools.json and skills/; not in the Dockerfile on disk.\n")
	if len(bins) > 0 {
		sort.Strings(bins)
		fmt.Fprintf(os.Stderr, "island: adding %s to /usr/local/bin\n", strings.Join(bins, ", "))
		add.WriteString("COPY " + stageDir + "/bin/ /usr/local/bin/\n")
	}
	if len(pkgs) > 0 {
		fmt.Fprintf(os.Stderr, "island: adding %s to /opt/src\n", strings.Join(pkgs, ", "))
		add.WriteString("COPY " + stageDir + "/src/ /opt/src/\n")
	}
	if len(paths) > 0 {
		add.WriteString(`ENV PATH="` + strings.Join(paths, ":") + `:${PATH}"` + "\n")
	}
	if len(skills) > 0 {
		fmt.Fprintf(os.Stderr, "island: adding skills %s to /opt/skills\n", strings.Join(skills, ", "))
		add.WriteString("COPY " + skillsDir + "/ /opt/skills/\n")
	}
	out := filepath.Join(stage, "Dockerfile")
	if err := os.WriteFile(out, append(append(df, '\n'), add.String()...), 0o644); err != nil {
		return fail(err)
	}
	return out, cleanup, nil
}
