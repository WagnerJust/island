package island

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/template"
)

// TemplateVars are substituted into every template file. They exist so the
// image can carry a user whose uid and home match the host's: files the agent
// writes in a mounted repo are then owned by you, and absolute paths under
// your home mean the same thing on both sides.
//
// Dir is the island's own directory, for files that must sit at the same path
// inside and out, like an agent's config dir.
type TemplateVars struct {
	Name, User, Home, UID, GID, Dir string
}

// SymlinkSuffix marks a template file that becomes a symlink: its rendered
// content, trimmed, is the target, and the link is named without the suffix.
// Embedded file systems can't hold real symlinks.
const SymlinkSuffix = ".symlink"

// SetupFile is a template's note on what only the user can fill in before the
// first run, such as a model endpoint. `new` prints it; it stays in the
// island directory.
const SetupFile = "SETUP.md"

// Setup is the island directory's SETUP.md, trimmed, or "" without one.
func Setup(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, SetupFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Template is one template, wherever it lives: a built-in embedded in the
// binary, or a directory of the user's. Both render through NewFrom, so a
// user template behaves exactly like a built-in.
type Template struct {
	// Name is what the template is looked up by; for one named by path, the
	// directory's base name.
	Name string
	// Dir is the template's directory on disk, or "" for a built-in.
	Dir string
	// Shadows is set on a user template whose name is also a built-in's.
	Shadows bool
	// FS holds the template's files at its root.
	FS fs.FS
}

// Builtin reports whether t is embedded in the binary.
func (t *Template) Builtin() bool { return t.Dir == "" }

// Source is where t comes from: "built-in", or its directory.
func (t *Template) Source() string {
	if t.Builtin() {
		return "built-in"
	}
	return t.Dir
}

// Label names t in output: a built-in by name, a user template by its
// directory, since that is what was rendered.
func (t *Template) Label() string {
	if t.Builtin() {
		return t.Name
	}
	return t.Dir
}

// Description is the "description" in t's island.json, rendered as `new`
// would render it for this machine, with Name the template's name; raw if
// it doesn't render.
func (t *Template) Description() string {
	b, err := fs.ReadFile(t.FS, ConfigFile)
	if err != nil {
		return ""
	}
	var c struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(b, &c)
	if !strings.Contains(c.Description, "{{") {
		return c.Description
	}
	var dir string
	if root, err := Root(); err == nil {
		dir = filepath.Join(root, t.Name)
	}
	vars, err := machineVars(t.Name, dir)
	if err != nil {
		return c.Description
	}
	tp, err := template.New(ConfigFile).Option("missingkey=error").Parse(c.Description)
	if err != nil {
		return c.Description
	}
	var out strings.Builder
	if err := tp.Execute(&out, vars); err != nil {
		return c.Description
	}
	return out.String()
}

// TemplatesDir is where the user's own templates live: $ISLAND_TEMPLATES,
// else ~/.config/island-templates. It is a sibling of Root, never the same
// directory, inside it or around it: each would read the other's
// directories as its own, islands as templates and templates as islands.
func TemplatesDir() (string, error) {
	d := os.Getenv("ISLAND_TEMPLATES")
	if d == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		d = filepath.Join(home, ".config", "island-templates")
	}
	d, err := filepath.Abs(d)
	if err != nil {
		return "", err
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	if root, err = filepath.Abs(root); err != nil {
		return "", err
	}
	rd, rr := realPath(d), realPath(root)
	var how string
	switch {
	case rd == rr:
		how = "is"
	case within(rd, rr):
		how = "is inside"
	case within(rr, rd):
		how = "contains"
	default:
		return d, nil
	}
	return "", fmt.Errorf("templates directory %s %s the island root %s: keep them apart ($ISLAND_TEMPLATES, $ISLAND_HOME), "+
		"or islands would list as templates and templates as islands", d, how, root)
}

// Templates lists the built-in template names in fsys, which holds
// templates/<name>/.
func Templates(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, "templates")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// TemplateDescription reads a built-in template's description.
func TemplateDescription(fsys fs.FS, name string) string {
	t, err := BuiltinTemplate(fsys, name)
	if err != nil {
		return ""
	}
	return t.Description()
}

// BuiltinTemplate is the built-in template name in fsys.
func BuiltinTemplate(fsys fs.FS, name string) (*Template, error) {
	sub, err := fs.Sub(fsys, "templates/"+name)
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(sub, "."); err != nil {
		return nil, err
	}
	return &Template{Name: name, FS: sub}, nil
}

// UserTemplates lists the templates in TemplatesDir: each subdirectory with
// an island.json and a valid island name. A missing directory is no
// templates, not an error.
func UserTemplates(builtin fs.FS) ([]*Template, error) {
	dir, err := TemplatesDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ts []*Template
	for _, e := range entries {
		if !validName(e.Name()) {
			continue
		}
		if t, err := userTemplate(builtin, dir, e.Name()); err == nil {
			ts = append(ts, t)
		}
	}
	return ts, nil
}

// userTemplate is dir/name as a template. The directory itself may be a
// symlink (a template kept in a repo and linked in); links inside it are
// refused when it is rendered.
func userTemplate(builtin fs.FS, dir, name string) (*Template, error) {
	p := filepath.Join(dir, name)
	fi, err := os.Stat(filepath.Join(p, ConfigFile))
	if err != nil || fi.IsDir() {
		return nil, fmt.Errorf("%s has no %s, so it is not a template", p, ConfigFile)
	}
	_, shadows := BuiltinTemplate(builtin, name)
	return &Template{Name: name, Dir: p, Shadows: shadows == nil, FS: os.DirFS(p)}, nil
}

// UnknownTemplateError is a template name found neither among the user's
// templates nor the built-ins.
type UnknownTemplateError struct {
	Name, Dir      string
	Yours, Builtin []string
}

func (e *UnknownTemplateError) Error() string {
	return fmt.Sprintf("no template %q (%s)", e.Name, e.Have())
}

// Have lists both sets of templates, for a message.
func (e *UnknownTemplateError) Have() string {
	list := func(xs []string) string {
		if len(xs) == 0 {
			return "none"
		}
		return strings.Join(xs, ", ")
	}
	return fmt.Sprintf("yours, in %s: %s; built-in: %s", e.Dir, list(e.Yours), list(e.Builtin))
}

// ResolveTemplate finds the template ref names. A ref that is "." or holds
// a slash is a path, as for Resolve, and the directory itself is the
// template. Anything else is a name, looked up in TemplatesDir first and
// then among the built-ins in builtin, so a user template shadows a
// built-in of the same name.
func ResolveTemplate(builtin fs.FS, ref string) (*Template, error) {
	if ref == "." || strings.ContainsRune(ref, '/') {
		p, err := filepath.Abs(ref)
		if err != nil {
			return nil, err
		}
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no template directory %s", p)
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("template %s is not a directory", p)
		}
		if fi, err := os.Stat(filepath.Join(p, ConfigFile)); err != nil || fi.IsDir() {
			return nil, fmt.Errorf("%s has no %s, so it is not a template", p, ConfigFile)
		}
		return &Template{Name: filepath.Base(p), Dir: p, FS: os.DirFS(p)}, nil
	}
	if !validName(ref) {
		return nil, fmt.Errorf("invalid template name %q (use letters, digits, - and _; a path needs a slash, like ./%s)", ref, ref)
	}
	dir, err := TemplatesDir()
	if err != nil {
		return nil, err
	}
	// A directory of that name is meant as a template even without an
	// island.json; falling through to a built-in would hide the mistake.
	if _, err := os.Stat(filepath.Join(dir, ref)); err == nil {
		return userTemplate(builtin, dir, ref)
	}
	if t, err := BuiltinTemplate(builtin, ref); err == nil {
		return t, nil
	}
	e := &UnknownTemplateError{Name: ref, Dir: dir}
	e.Builtin, _ = Templates(builtin)
	yours, err := UserTemplates(builtin)
	if err != nil {
		return nil, err
	}
	for _, t := range yours {
		e.Yours = append(e.Yours, t.Name)
	}
	return nil, e
}

// New writes template tmpl, looked up as ResolveTemplate does with fsys as
// the built-ins, into the directory for ref, rendered for this machine.
func New(fsys fs.FS, ref, tmpl string) (string, error) { return NewFor(fsys, ref, tmpl, nil) }

// NewFor is New rendered for target, as NewFrom.
func NewFor(fsys fs.FS, ref, tmpl string, target *Target) (string, error) {
	t, err := ResolveTemplate(fsys, tmpl)
	if err != nil {
		return "", err
	}
	return NewFrom(t, ref, target)
}

// NewFrom renders t into the directory for ref. It refuses to touch an
// existing directory: an island is hand-edited after creation, and
// regenerating one over itself would silently discard those edits. On any
// error it removes what it made, the island directory and any parents it
// had to create, and nothing else.
//
// A non-nil target renders for that machine: its user, home, uid and gid,
// and Dir as the island's directory there, with the target stored as
// target.json. The directory itself is still made here, under ref.
//
// The island directory is the image's build context and is read by check
// and sessions, so a user template is held to what it holds:
//   - A symlink in it is refused rather than copied or followed: one
//     pointing at ~/.ssh would carry secrets in. Links are made with the
//     .symlink convention, and only after everything else is written, so
//     nothing is ever written through one. Every write goes through an
//     os.Root on the island directory, and every read through one on the
//     template, so no path can leave either.
//   - A file with more than one hard link is refused: it may be a file from
//     anywhere, shared in.
//   - A file keeps its permission bits, without group or other write, so a
//     0600 file stays private.
//   - A .git, at any depth, is skipped.
//
// A built-in renders as it always has: files at 0666 and directories at
// 0755, before the umask.
func NewFrom(t *Template, ref string, target *Target) (string, error) {
	dir, err := Resolve(ref)
	if err != nil {
		return "", err
	}
	if !validName(filepath.Base(dir)) {
		return "", fmt.Errorf("island directory name %q must be lowercase letters, digits, - and _", filepath.Base(dir))
	}
	// Lstat, so a dangling link where the island would go counts as there.
	if _, err := os.Lstat(dir); err == nil {
		return "", fmt.Errorf("%s already exists", dir)
	}
	if !t.Builtin() && inside(dir, t.Dir) {
		return "", fmt.Errorf("island directory %s is inside template %s", dir, t.Dir)
	}
	var vars TemplateVars
	if target != nil {
		if err := target.Validate(); err != nil {
			return "", err
		}
		vars = TemplateVars{Name: filepath.Base(dir), User: target.User, Home: target.Home,
			UID: strconv.Itoa(target.UID), GID: strconv.Itoa(target.GID), Dir: target.Dir(filepath.Base(dir))}
	} else if vars, err = machineVars(filepath.Base(dir), dir); err != nil {
		return "", err
	}

	src := t.FS
	if !t.Builtin() {
		r, err := os.OpenRoot(t.Dir)
		if err != nil {
			return "", err
		}
		defer r.Close()
		src = r.FS()
	}
	if afterExistsCheck != nil {
		afterExistsCheck(dir)
	}
	parents, err := mkParents(filepath.Dir(dir))
	if err == nil {
		err = os.Mkdir(dir, 0o755)
		if errors.Is(err, fs.ErrExist) {
			err = fmt.Errorf("%s already exists", dir)
		}
	}
	if err != nil {
		removeMade("", parents)
		return "", err
	}
	if err := renderInto(t, src, dir, vars, target); err != nil {
		removeMade(dir, parents)
		return "", err
	}
	return dir, nil
}

// afterExistsCheck, when set by a test, runs between NewFrom's check that
// the island directory is absent and its creating it.
var afterExistsCheck func(dir string)

// mkParents makes the missing directories leading to p, shallowest first,
// and returns the ones it made, deepest first. One that appears meanwhile
// was not made here and is not returned.
func mkParents(p string) ([]string, error) {
	var missing []string
	for q := p; ; q = filepath.Dir(q) {
		if _, err := os.Lstat(q); err == nil || filepath.Dir(q) == q {
			break
		}
		missing = append(missing, q)
	}
	var made []string
	for i := len(missing) - 1; i >= 0; i-- {
		err := os.Mkdir(missing[i], 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return made, err
		}
		made = append([]string{missing[i]}, made...)
	}
	return made, nil
}

// removeMade undoes NewFrom: dir, which it made, and then the parents it
// made, deepest first. A parent something else has since put a file in is
// not empty and stays.
func removeMade(dir string, parents []string) {
	if dir != "" {
		os.RemoveAll(dir)
	}
	for _, p := range parents {
		os.Remove(p)
	}
}

// renderInto writes t, read from src, into dir, which NewFrom has just made.
func renderInto(t *Template, src fs.FS, dir string, vars TemplateVars, target *Target) error {
	out, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer out.Close()
	type link struct{ name, target string }
	var links []link
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// d.Type is the entry's own type, not its target's: both os.DirFS
		// and os.Root read it with lstat semantics. The root is the
		// template itself and may be a link; WalkDir stats it, so it is
		// never reported as one.
		typ := d.Type()
		switch {
		case typ&fs.ModeSymlink != 0:
			return fmt.Errorf("template %s: %s is a symlink; templates can't hold links (name a file %s%s holding the target instead)",
				t.Label(), p, p, SymlinkSuffix)
		case d.IsDir():
			mode := os.FileMode(0o755)
			if !t.Builtin() {
				fi, err := d.Info()
				if err != nil {
					return err
				}
				mode = fi.Mode().Perm()&0o755 | 0o700
			}
			return out.Mkdir(p, mode)
		case !typ.IsRegular():
			return fmt.Errorf("template %s: %s is not a regular file", t.Label(), p)
		}
		mode := os.FileMode(0o666)
		if !t.Builtin() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if n := hardLinks(fi); n > 1 {
				return fmt.Errorf("template %s: %s has %d hard links; a hard link can share in a file from outside the template, so copy it in instead",
					t.Label(), p, n)
			}
			mode = fi.Mode().Perm() & 0o755
		}
		raw, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		tp, err := template.New(p).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("template %s: %w", t.Label(), err)
		}
		if name, ok := strings.CutSuffix(p, SymlinkSuffix); ok {
			var target strings.Builder
			if err := tp.Execute(&target, vars); err != nil {
				return fmt.Errorf("template %s: %w", t.Label(), err)
			}
			links = append(links, link{name, strings.TrimSpace(target.String())})
			return nil
		}
		f, err := out.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := tp.Execute(f, vars); err != nil {
			return fmt.Errorf("template %s: %w", t.Label(), err)
		}
		return f.Close()
	})
	if err == nil && target != nil {
		err = writeTarget(dir, *target)
	}
	if err != nil {
		return err
	}
	// Last, so that no file or directory is ever made through a link.
	for _, l := range links {
		err := out.Symlink(l.target, l.name)
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("template %s: %s%s: %s is already in the template (on a file system that ignores case, a name differing only in case is the same name)",
				t.Label(), l.name, SymlinkSuffix, l.name)
		}
		if err != nil {
			return fmt.Errorf("template %s: %s%s: %w", t.Label(), l.name, SymlinkSuffix, err)
		}
	}
	return nil
}

// hardLinks is how many names fi's file has, or 1 when that can't be told.
func hardLinks(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

// machineVars are the template fields for this machine, for an island
// called name in dir.
func machineVars(name, dir string) (TemplateVars, error) {
	u, err := user.Current()
	if err != nil {
		return TemplateVars{}, err
	}
	return TemplateVars{Name: name, User: u.Username, Home: u.HomeDir, UID: u.Uid, GID: u.Gid, Dir: dir}, nil
}

// inside reports whether dir would be made inside the template directory
// tdir, which would render the template into itself while walking it. Both
// are compared with links resolved as far as they exist.
func inside(dir, tdir string) bool { return within(realPath(dir), realPath(tdir)) }
