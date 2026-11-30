package island

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

// builtins is a stand-in for the embedded templates.
var builtins = fstest.MapFS{
	"templates/base/island.json": {Data: []byte(`{"description":"the built-in base","command":["x"]}`)},
	"templates/base/Dockerfile":  {Data: []byte("FROM debian\n")},
	"templates/pi/island.json":   {Data: []byte(`{"description":"the built-in pi","command":["x"]}`)},
}

// userDirs points ISLAND_HOME and ISLAND_TEMPLATES at fresh directories and
// returns the templates one.
func userDirs(t *testing.T) (home, tdir string) {
	t.Helper()
	home, tdir = t.TempDir(), t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_TEMPLATES", tdir)
	return home, tdir
}

// files writes name→content under dir.
func files(t *testing.T, dir string, m map[string]string) {
	t.Helper()
	for name, content := range m {
		write(t, filepath.Join(dir, name), content)
	}
}

func TestTemplatesDir(t *testing.T) {
	d := t.TempDir()
	t.Setenv("ISLAND_TEMPLATES", d)
	if got, err := TemplatesDir(); err != nil || got != d {
		t.Errorf("$ISLAND_TEMPLATES: %q %v", got, err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ISLAND_TEMPLATES", "")
	if got, err := TemplatesDir(); err != nil || got != filepath.Join(home, ".config", "island-templates") {
		t.Errorf("default: %q %v", got, err)
	}
}

func TestResolveTemplatePathOrName(t *testing.T) {
	_, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "mine"), map[string]string{"island.json": `{"description":"mine"}`})
	work := t.TempDir()
	files(t, filepath.Join(work, "here"), map[string]string{"island.json": `{"description":"here"}`})
	t.Chdir(work)

	for _, ref := range []string{"./here", filepath.Join(work, "here"), "here/"} {
		tp, err := ResolveTemplate(builtins, ref)
		if err != nil || tp.Dir != filepath.Join(work, "here") || tp.Name != "here" || tp.Builtin() {
			t.Errorf("%s: path: %+v %v", ref, tp, err)
		}
	}
	t.Chdir(filepath.Join(work, "here"))
	if tp, err := ResolveTemplate(builtins, "."); err != nil || tp.Dir != filepath.Join(work, "here") {
		t.Errorf(".: %+v %v", tp, err)
	}
	t.Chdir(work)
	// "here" without a slash is a name, and there is no such name.
	var unknown *UnknownTemplateError
	if _, err := ResolveTemplate(builtins, "here"); !errors.As(err, &unknown) {
		t.Errorf("bare name taken as a path: %v", err)
	}
	if tp, err := ResolveTemplate(builtins, "mine"); err != nil || tp.Dir != filepath.Join(tdir, "mine") || tp.Description() != "mine" {
		t.Errorf("user name: %+v %v", tp, err)
	}
	if tp, err := ResolveTemplate(builtins, "pi"); err != nil || !tp.Builtin() || tp.Description() != "the built-in pi" || tp.Label() != "pi" {
		t.Errorf("built-in name: %+v %v", tp, err)
	}
	if _, err := ResolveTemplate(builtins, "Mine"); err == nil || !strings.Contains(err.Error(), "./Mine") {
		t.Errorf("invalid name: %v", err)
	}
}

func TestResolveTemplateUserFirstAndShadowing(t *testing.T) {
	_, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "pi"), map[string]string{"island.json": `{"description":"my pi"}`})
	tp, err := ResolveTemplate(builtins, "pi")
	if err != nil || tp.Builtin() || !tp.Shadows || tp.Description() != "my pi" || tp.Label() != filepath.Join(tdir, "pi") {
		t.Fatalf("%+v %v", tp, err)
	}
	if tp, _ := ResolveTemplate(builtins, "base"); tp == nil || !tp.Builtin() || tp.Shadows {
		t.Errorf("unshadowed built-in: %+v", tp)
	}
	// A path is never a shadow, even with a built-in's base name.
	if tp, err := ResolveTemplate(builtins, filepath.Join(tdir, "pi")); err != nil || tp.Shadows {
		t.Errorf("path: %+v %v", tp, err)
	}
}

func TestResolveTemplateErrors(t *testing.T) {
	_, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "zed"), map[string]string{"island.json": `{}`})
	files(t, filepath.Join(tdir, "Bad Name"), map[string]string{"island.json": `{}`})
	files(t, filepath.Join(tdir, "empty"), map[string]string{"Dockerfile": "FROM x\n"})

	_, err := ResolveTemplate(builtins, "nope")
	var unknown *UnknownTemplateError
	if !errors.As(err, &unknown) {
		t.Fatalf("unknown: %v", err)
	}
	want := `no template "nope" (yours, in ` + tdir + `: zed; built-in: base, pi)`
	if err.Error() != want {
		t.Errorf("unknown:\n got %s\nwant %s", err, want)
	}
	// A directory named like a template but without island.json is refused,
	// not passed over for a built-in.
	if _, err := ResolveTemplate(builtins, "empty"); err == nil || !strings.Contains(err.Error(), "has no island.json") {
		t.Errorf("user dir without island.json: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "gone")
	if _, err := ResolveTemplate(builtins, missing); err == nil || err.Error() != "no template directory "+missing {
		t.Errorf("missing path: %v", err)
	}
	if _, err := ResolveTemplate(builtins, filepath.Join(tdir, "empty")); err == nil || !strings.Contains(err.Error(), "has no island.json") {
		t.Errorf("path without island.json: %v", err)
	}
	t.Setenv("ISLAND_TEMPLATES", filepath.Join(t.TempDir(), "absent"))
	if _, err := ResolveTemplate(builtins, "nope"); err == nil || !strings.Contains(err.Error(), ": none; built-in: base, pi") {
		t.Errorf("absent user dir: %v", err)
	}
}

func TestUserTemplates(t *testing.T) {
	_, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "pi"), map[string]string{"island.json": `{"description":"my pi"}`})
	files(t, filepath.Join(tdir, "agent"), map[string]string{"island.json": `{}`})
	files(t, filepath.Join(tdir, "Bad"), map[string]string{"island.json": `{}`})
	files(t, filepath.Join(tdir, "notes"), map[string]string{"README": "x"})
	write(t, filepath.Join(tdir, "loose.json"), "{}")
	// A template kept elsewhere and linked in counts.
	kept := t.TempDir()
	files(t, kept, map[string]string{"island.json": `{"description":"linked"}`})
	if err := os.Symlink(kept, filepath.Join(tdir, "linked")); err != nil {
		t.Fatal(err)
	}

	ts, err := UserTemplates(builtins)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tp := range ts {
		got = append(got, tp.Name)
		if tp.Shadows != (tp.Name == "pi") {
			t.Errorf("%s: Shadows %v", tp.Name, tp.Shadows)
		}
	}
	if strings.Join(got, " ") != "agent linked pi" {
		t.Errorf("got %v", got)
	}
	t.Setenv("ISLAND_TEMPLATES", filepath.Join(tdir, "absent"))
	if ts, err := UserTemplates(builtins); err != nil || len(ts) != 0 {
		t.Errorf("absent dir: %v %v", ts, err)
	}
}

func TestNewFromUserTemplate(t *testing.T) {
	home, tdir := userDirs(t)
	src := filepath.Join(tdir, "agent")
	files(t, src, map[string]string{
		"island.json":            `{"description":"d","command":["agent"]}`,
		"Dockerfile":             "USER {{.UID}}:{{.GID}}\nENV HOME={{.Home}}\n# {{.User}} {{.Name}}\n" + `RUN echo '{{"{{"}}literal}}'` + "\n",
		"SETUP.md":               "set the key for {{.Name}}\n",
		"conf/agent.json":        `{"dir":"{{.Dir}}/conf"}`,
		"conf/home.symlink":      "{{.Home}}/.agent\n",
		"bin/start":              "#!/bin/sh\n",
		".git/config":            "[core]\n",
		"vendor/sub/.git":        "gitdir: ../../.git/modules/sub\n",
		"vendor/sub/keep.txt":    "kept",
		".dockerignore":          "conf\n",
		"conf/nested/.gitignore": "*\n",
	})
	if err := os.Chmod(filepath.Join(src, "bin", "start"), 0o755); err != nil {
		t.Fatal(err)
	}
	tp, err := ResolveTemplate(builtins, "agent")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := NewFrom(tp, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(home, "box") {
		t.Errorf("dir %s", dir)
	}
	df, _ := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if strings.Contains(string(df), "{{.") || !strings.Contains(string(df), "# ") || !strings.Contains(string(df), " box\n") ||
		!strings.Contains(string(df), "'{{literal}}'") {
		t.Errorf("Dockerfile not rendered: %s", df)
	}
	if c, _ := os.ReadFile(filepath.Join(dir, "conf", "agent.json")); string(c) != `{"dir":"`+dir+`/conf"}` {
		t.Errorf(".Dir: %s", c)
	}
	uhome, _ := os.UserHomeDir()
	if got, err := os.Readlink(filepath.Join(dir, "conf", "home")); err != nil || got != uhome+"/.agent" {
		t.Errorf(".symlink: %q %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "conf", "home.symlink")); err == nil {
		t.Error("the .symlink file itself was written")
	}
	if Setup(dir) != "set the key for box" {
		t.Errorf("SETUP.md: %q", Setup(dir))
	}
	if fi, err := os.Stat(filepath.Join(dir, "bin", "start")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("execute bit lost: %v %v", fi.Mode(), err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "Dockerfile")); fi.Mode().Perm()&0o111 != 0 {
		t.Errorf("Dockerfile made executable: %v", fi.Mode())
	}
	for _, p := range []string{".git", "vendor/sub/.git"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
			t.Errorf("%s copied", p)
		}
	}
	for _, p := range []string{"vendor/sub/keep.txt", ".dockerignore", "conf/nested/.gitignore"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("%s skipped: %v", p, err)
		}
	}
}

func TestNewForUserTemplate(t *testing.T) {
	_, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "agent"), map[string]string{
		"island.json": `{"command":["agent"]}`,
		"Dockerfile":  "USER {{.UID}}:{{.GID}}\nENV HOME={{.Home}} DIR={{.Dir}} U={{.User}}\n",
	})
	tg := Target{OS: "linux", Arch: "amd64", User: "agent", UID: 1500, GID: 1600, Home: "/home/agent", Root: "/home/agent/.config/island"}
	dir, err := NewFor(builtins, "far", "agent", &tg)
	if err != nil {
		t.Fatal(err)
	}
	df, _ := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if want := "USER 1500:1600\nENV HOME=/home/agent DIR=/home/agent/.config/island/far U=agent\n"; string(df) != want {
		t.Errorf("got %q, want %q", df, want)
	}
	if _, err := os.Stat(filepath.Join(dir, TargetFile)); err != nil {
		t.Errorf("target.json: %v", err)
	}
}

// TestNewFromRefusesSymlinks: a link in a user template, to a file or a
// directory, would copy what it points at into the island directory (the
// build context). It is refused, named, and nothing is left behind.
func TestNewFromRefusesSymlinks(t *testing.T) {
	secrets := t.TempDir()
	write(t, filepath.Join(secrets, "id_ed25519"), "PRIVATE")
	for _, tc := range []struct{ name, link, target string }{
		{"file", "conf/key", filepath.Join(secrets, "id_ed25519")},
		{"dir", "conf/ssh", secrets},
		{"dangling", "conf/gone", filepath.Join(secrets, "nope")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, tdir := userDirs(t)
			src := filepath.Join(tdir, "leaky")
			files(t, src, map[string]string{"island.json": `{"command":["x"]}`, "Dockerfile": "FROM x\n", "conf/ok": "ok"})
			if err := os.Symlink(tc.target, filepath.Join(src, tc.link)); err != nil {
				t.Fatal(err)
			}
			_, err := New(builtins, "box", "leaky")
			if err == nil || !strings.Contains(err.Error(), tc.link+" is a symlink") || !strings.Contains(err.Error(), tc.link+SymlinkSuffix) {
				t.Errorf("want refusal naming %s: %v", tc.link, err)
			}
			if _, err := os.Lstat(filepath.Join(home, "box")); err == nil {
				t.Error("island directory left behind")
			}
		})
	}
}

// TestNewFromLeavesNothingOnError: a render error part-way through, from a
// built-in or a user template, leaves no island directory.
func TestNewFromLeavesNothingOnError(t *testing.T) {
	home, tdir := userDirs(t)
	files(t, filepath.Join(tdir, "broken"), map[string]string{
		"island.json":   `{"command":["x"]}`,
		"a/first":       "fine {{.Name}}",
		"z/last":        "{{.Nope}}",
		"m/parse.error": "{{.Name",
	})
	bad := fstest.MapFS{
		"templates/bad/island.json": {Data: []byte(`{}`)},
		"templates/bad/z":           {Data: []byte("{{.Missing}}")},
	}
	for _, tc := range []struct {
		fsys fs.FS
		tmpl string
	}{{builtins, "broken"}, {bad, "bad"}} {
		if _, err := New(tc.fsys, "box", tc.tmpl); err == nil || !strings.Contains(err.Error(), "template ") {
			t.Errorf("%s: want a render error, got %v", tc.tmpl, err)
		}
		if _, err := os.Lstat(filepath.Join(home, "box")); err == nil {
			t.Errorf("%s: island directory left behind", tc.tmpl)
		}
	}
}

func TestNewFromRefusesIslandInsideTemplate(t *testing.T) {
	_, _ = userDirs(t)
	src := t.TempDir()
	files(t, src, map[string]string{"island.json": `{}`})
	tp, err := ResolveTemplate(builtins, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFrom(tp, filepath.Join(src, "sub"), nil); err == nil || !strings.Contains(err.Error(), "inside template") {
		t.Errorf("want refusal: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(src, "sub")); err == nil {
		t.Error("directory made")
	}
}

// TestNewFromWritesOnlyInside: an X.symlink link must never be written
// through. On a case-insensitive file system (macOS's default) A.symlink
// sorts before a/, so a link A made first would carry a/planted outside;
// on any file system a.symlink beside a/ must not either.
func TestNewFromWritesOnlyInside(t *testing.T) {
	for _, link := range []string{"A", "a"} {
		t.Run(link, func(t *testing.T) {
			home, tdir := userDirs(t)
			outside := t.TempDir()
			files(t, filepath.Join(tdir, "case"), map[string]string{
				"island.json":              `{"command":["x"]}`,
				link + SymlinkSuffix:       outside + "\n",
				"a/planted.txt":            "planted",
				"a/deeper/planted.txt":     "planted",
				"zz-fails-last-if-it-must": "ok",
			})
			dir, err := New(builtins, "victim", "case")
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("wrote outside the island directory: %v (new: %v)", entries, err)
			}
			if err == nil {
				// Contained: the planted files are inside, and the link, if
				// made, is the last thing written.
				if _, err := os.Stat(filepath.Join(dir, "a", "planted.txt")); err != nil {
					t.Error(err)
				}
			} else if _, err := os.Lstat(filepath.Join(home, "victim")); err == nil {
				t.Error("island directory left behind")
			}
		})
	}
}

// umask sets the process umask for the test.
func umask(t *testing.T, m int) {
	t.Helper()
	old := syscall.Umask(m)
	t.Cleanup(func() { syscall.Umask(old) })
}

func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// TestNewFromUserModes: a user template's files keep their permission bits,
// without group or other write, so private files stay private.
func TestNewFromUserModes(t *testing.T) {
	umask(t, 0)
	_, tdir := userDirs(t)
	src := filepath.Join(tdir, "modes")
	files(t, src, map[string]string{"island.json": `{}`, "auth.json": "{}", "run.sh": "#!/bin/sh\n",
		"shared": "x", "wide": "x", "private/key": "k"})
	for name, m := range map[string]os.FileMode{"auth.json": 0o600, "run.sh": 0o700, "shared": 0o644, "wide": 0o777, "private": 0o700} {
		if err := os.Chmod(filepath.Join(src, name), m); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := New(builtins, "box", "modes")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"auth.json": 0o600, "run.sh": 0o700, "shared": 0o644, "wide": 0o755, "private": 0o700} {
		if got := perm(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// TestNewBuiltinModes: a built-in renders as it did before user templates:
// files from 0666 and directories from 0755, through the umask.
func TestNewBuiltinModes(t *testing.T) {
	for _, m := range []int{0o002, 0o022, 0o077} {
		umask(t, m)
		userDirs(t)
		fsys := fstest.MapFS{
			"templates/t/island.json": {Data: []byte(`{}`)},
			"templates/t/sub/file":    {Data: []byte("x")},
		}
		dir, err := New(fsys, "box", "t")
		if err != nil {
			t.Fatal(err)
		}
		u := os.FileMode(m)
		for p, want := range map[string]os.FileMode{"island.json": 0o666 &^ u, "sub/file": 0o666 &^ u, "sub": 0o755 &^ u, ".": 0o755 &^ u} {
			if got := perm(t, filepath.Join(dir, p)); got != want {
				t.Errorf("umask %03o: %s is %v, want %v", m, p, got, want)
			}
		}
	}
}

func TestNewFromRefusesHardLinks(t *testing.T) {
	home, tdir := userDirs(t)
	secret := filepath.Join(t.TempDir(), "secret")
	write(t, secret, "PRIVATE")
	src := filepath.Join(tdir, "linked")
	files(t, src, map[string]string{"island.json": `{}`})
	if err := os.Link(secret, filepath.Join(src, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(builtins, "box", "linked"); err == nil || !strings.Contains(err.Error(), "auth.json has 2 hard links") {
		t.Errorf("want refusal: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, "box")); err == nil {
		t.Error("island directory left behind")
	}
}

// TestNewFromNeverAdopts: a directory that appears after the existence
// check, another run's, is neither rendered into nor removed.
func TestNewFromNeverAdopts(t *testing.T) {
	home, _ := userDirs(t)
	t.Cleanup(func() { afterExistsCheck = nil })
	afterExistsCheck = func(dir string) { write(t, filepath.Join(dir, "theirs"), "x") }
	_, err := New(builtins, "box", "base")
	if err == nil || err.Error() != filepath.Join(home, "box")+" already exists" {
		t.Errorf("want already exists: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(home, "box"))
	if len(entries) != 1 || entries[0].Name() != "theirs" {
		t.Errorf("the other run's directory was touched: %v", entries)
	}
}

// TestNewLeavesExistingThingsAlone: a dangling link where the island would
// go is refused and kept, not removed.
func TestNewLeavesExistingThingsAlone(t *testing.T) {
	home, _ := userDirs(t)
	dl := filepath.Join(home, "dl")
	if err := os.Symlink(filepath.Join(home, "nowhere"), dl); err != nil {
		t.Fatal(err)
	}
	if _, err := New(builtins, "dl", "base"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("want refusal: %v", err)
	}
	if _, err := os.Lstat(dl); err != nil {
		t.Errorf("the link was removed: %v", err)
	}
}

// TestNewRemovesOnlyTheParentsItMade: a failed render removes the parents
// it had to create, and keeps one that was there.
func TestNewRemovesOnlyTheParentsItMade(t *testing.T) {
	userDirs(t)
	bad := fstest.MapFS{"templates/bad/island.json": {Data: []byte(`{}`)}, "templates/bad/z": {Data: []byte("{{.Nope}}")}}
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "kept"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := New(bad, filepath.Join(work, "kept", "a", "b", "c"), "bad"); err == nil {
		t.Fatal("want a render error")
	}
	if _, err := os.Lstat(filepath.Join(work, "kept", "a")); err == nil {
		t.Error("made parents left behind")
	}
	if _, err := os.Lstat(filepath.Join(work, "kept")); err != nil {
		t.Error("an existing parent was removed")
	}
}

// TestInsideResolvesLinks: a template named through a link is still the
// directory the island would be made in.
func TestInsideResolvesLinks(t *testing.T) {
	userDirs(t)
	src := t.TempDir()
	files(t, src, map[string]string{"island.json": `{}`, "f": "x"})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	tp, err := ResolveTemplate(builtins, link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFrom(tp, filepath.Join(src, "sub"), nil); err == nil || !strings.Contains(err.Error(), "inside template") {
		t.Errorf("want refusal: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(src, "sub")); err == nil {
		t.Error("directory made")
	}
}

func TestTemplatesDirRelative(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	work := t.TempDir()
	t.Chdir(work)
	t.Setenv("ISLAND_TEMPLATES", "rel")
	files(t, filepath.Join(work, "rel", "agent"), map[string]string{"island.json": `{}`})
	if d, err := TemplatesDir(); err != nil || d != filepath.Join(work, "rel") {
		t.Errorf("TemplatesDir: %q %v", d, err)
	}
	tp, err := ResolveTemplate(builtins, "agent")
	if err != nil || tp.Dir != filepath.Join(work, "rel", "agent") {
		t.Fatalf("%+v %v", tp, err)
	}
	// Still the same template from elsewhere: a relative Dir would not be.
	t.Chdir(t.TempDir())
	if _, err := os.Stat(filepath.Join(tp.Dir, ConfigFile)); err != nil {
		t.Errorf("Dir %s is not absolute: %v", tp.Dir, err)
	}
}

func TestTemplatesDirOverlapsRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "islands")
	t.Setenv("ISLAND_HOME", root)
	for _, tc := range []struct{ tdir, how string }{
		{root, " is the island root"},
		{filepath.Join(root, "tpls"), " is inside the island root"},
		{base, " contains the island root"},
	} {
		t.Setenv("ISLAND_TEMPLATES", tc.tdir)
		if _, err := TemplatesDir(); err == nil || !strings.Contains(err.Error(), tc.how) {
			t.Errorf("%s: %v", tc.tdir, err)
		}
		if _, err := UserTemplates(builtins); err == nil {
			t.Errorf("%s: listing not refused", tc.tdir)
		}
		if _, err := ResolveTemplate(builtins, "base"); err == nil {
			t.Errorf("%s: lookup not refused", tc.tdir)
		}
	}
	t.Setenv("ISLAND_TEMPLATES", filepath.Join(base, "tpls"))
	if _, err := TemplatesDir(); err != nil {
		t.Errorf("sibling: %v", err)
	}
}
