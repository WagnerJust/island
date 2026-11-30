package island

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsAndValidation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)

	write(t, filepath.Join(root, "ok", ConfigFile), `{"command":["pi"],"routes":[],"mounts":[]}`)
	s, err := Load("ok")
	if err != nil {
		t.Fatal(err)
	}
	if s.Image != "island-ok" || s.Cwd != "rw" || s.Shell[0] != "bash" || s.Network() != "island-ok" || s.Isolation != "vm" {
		t.Errorf("defaults not applied: %+v", s)
	}
	t.Setenv("ISLAND_ISOLATION", "vm")
	if s, err := Load("ok"); err != nil || s.Isolation != "vm" {
		t.Errorf("ISLAND_ISOLATION=vm: got %v, %v", s, err)
	}
	t.Setenv("ISLAND_ISOLATION", "")

	bad := map[string]string{
		"typo":    `{"command":["pi"],"mount":[]}`,
		"nocmd":   `{"command":[]}`,
		"badcwd":  `{"command":["pi"],"cwd":"yes"}`,
		"badport": `{"command":["pi"],"routes":[{"host":"x","port":0}]}`,
		"badiso":  `{"command":["pi"],"isolation":"jail"}`,
	}
	for name, body := range bad {
		write(t, filepath.Join(root, name, ConfigFile), body)
		if _, err := Load(name); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := Load("Bad Name"); err == nil {
		t.Error("invalid name: want error")
	}
}

func TestResolveMounts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	write(t, filepath.Join(home, "cfg", "a"), "")
	write(t, filepath.Join(dir, "over.json"), "")

	s := &Island{Dir: dir, Config: Config{Mounts: []Mount{
		{Src: "~/cfg"},
		{Src: "over.json", Dst: "~/cfg/a", RO: true},
	}}}
	ms, err := s.ResolveMounts()
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].Src != filepath.Join(home, "cfg") || ms[0].Dst != ms[0].Src {
		t.Errorf("same-path mount: %+v", ms[0])
	}
	if ms[1].Src != filepath.Join(dir, "over.json") || ms[1].Dst != filepath.Join(home, "cfg", "a") || !ms[1].RO {
		t.Errorf("overlay mount: %+v", ms[1])
	}

	for _, m := range []Mount{{Src: "~/missing"}, {Src: "over.json"}, {Src: "over.json", Dst: "rel"}} {
		s.Mounts = []Mount{m}
		if _, err := s.ResolveMounts(); err == nil {
			t.Errorf("%+v: want error", m)
		}
	}
}

func TestUnmountedLinks(t *testing.T) {
	d := t.TempDir()
	cfg, ext := filepath.Join(d, "cfg"), filepath.Join(d, "ext")
	write(t, filepath.Join(ext, "x", "index.ts"), "")
	write(t, filepath.Join(d, "elsewhere", "models.json"), "")
	os.MkdirAll(filepath.Join(cfg, "extensions"), 0o755)
	os.Symlink(filepath.Join(ext, "x"), filepath.Join(cfg, "extensions", "x"))
	os.Symlink(filepath.Join(d, "elsewhere", "models.json"), filepath.Join(cfg, "models.json"))

	only := []ResolvedMount{{Src: cfg, Dst: cfg}}
	got := UnmountedLinks(only, "")
	if len(got) != 2 {
		t.Fatalf("want both links reported, got %v", got)
	}

	both := append(only, ResolvedMount{Src: ext, Dst: ext})
	got = UnmountedLinks(both, "")
	if len(got) != 1 || !strings.Contains(got[0], "models.json") {
		t.Fatalf("want only models.json reported, got %v", got)
	}
	if got := UnmountedLinks(both, filepath.Join(d, "elsewhere")); len(got) != 0 {
		t.Fatalf("cwd covers the target, got %v", got)
	}
}

func TestSafeCwd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, p := range []string{"/", home, filepath.Dir(home)} {
		if SafeCwd(p) == nil {
			t.Errorf("%s: want refusal", p)
		}
	}
	if err := SafeCwd(filepath.Join(home, "Side", "x")); err != nil {
		t.Error(err)
	}
}

func TestNewRendersAndRefusesOverwrite(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	fsys := fstest.MapFS{
		"templates/t/island.json":        {Data: []byte(`{"description":"d","command":["x"]}`)},
		"templates/t/Dockerfile":         {Data: []byte("USER {{.UID}}\nENV HOME={{.Home}}\n")},
		"templates/t/agent/conf":         {Data: []byte("{{.Dir}}/agent")},
		"templates/t/agent/link.symlink": {Data: []byte("{{.Home}}/target\n")},
	}
	dir, err := New(fsys, "box", "t")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if strings.Contains(string(b), "{{") {
		t.Errorf("template not rendered: %s", b)
	}
	if c, _ := os.ReadFile(filepath.Join(dir, "agent", "conf")); string(c) != dir+"/agent" {
		t.Errorf(".Dir: got %q, want %q", c, dir+"/agent")
	}
	home, _ := os.UserHomeDir()
	if got, err := os.Readlink(filepath.Join(dir, "agent", "link")); err != nil || got != home+"/target" {
		t.Errorf("symlink: got %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "agent", "link.symlink")); err == nil {
		t.Error("the .symlink file itself should not be written")
	}
	if _, err := New(fsys, "box", "t"); err == nil {
		t.Error("want refusal to overwrite")
	}
	if _, err := New(fsys, "other", "nope"); err == nil {
		t.Error("want unknown-template error")
	}
	if TemplateDescription(fsys, "t") != "d" {
		t.Error("description")
	}
}

// TestLoadRefusesHostsBlock: a definition written when island.json could
// carry per-machine overrides is refused with a message saying what to do,
// not the decoder's bare "unknown field".
func TestLoadRefusesHostsBlock(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	t.Setenv("ISLAND_ISOLATION", "")
	write(t, filepath.Join(root, "box", ConfigFile), `{"command":["x"],"hosts":{"here":{"isolation":"vm"}}}`)
	_, err := LoadWith("box", LoadOptions{})
	if err == nil || !strings.Contains(err.Error(), "a definition is per machine") {
		t.Errorf("hosts block: %v", err)
	}
}

func TestIsolationResolutionOrder(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	t.Setenv("ISLAND_ISOLATION", "")
	def := `"isolations":["seatbelt","container","vm"]`

	cases := []struct {
		name, body, env, flag, want, from string
	}{
		{"built-in default", `{"command":["x"],` + def + `}`, "", "", "vm", "the built-in default"},
		{"default is the strongest supported", `{"command":["x"],"isolations":["seatbelt","container"]}`, "", "", "container", "the built-in default"},
		{"default, seatbelt only", `{"command":["x"],"isolations":["seatbelt"]}`, "", "", "seatbelt", "the built-in default"},
		{"definition", `{"command":["x"],` + def + `,"isolation":"vm"}`, "", "", "vm", ConfigFile + " isolation"},
		{"flag beats definition", `{"command":["x"],` + def + `,"isolation":"vm"}`, "", "seatbelt", "seatbelt", "--isolation"},
		{"env beats flag", `{"command":["x"],` + def + `}`, "seatbelt", "container", "seatbelt", "$ISLAND_ISOLATION"},
	}
	for _, c := range cases {
		write(t, filepath.Join(root, "box", ConfigFile), c.body)
		t.Setenv("ISLAND_ISOLATION", c.env)
		s, err := LoadWith("box", LoadOptions{Isolation: c.flag})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if s.Isolation != c.want || s.IsolationFrom != c.from {
			t.Errorf("%s: got %s from %s, want %s from %s", c.name, s.Isolation, s.IsolationFrom, c.want, c.from)
		}
		if s.Engine != DefaultEngine(c.want) {
			t.Errorf("%s: engine %s, want %s", c.name, s.Engine, DefaultEngine(c.want))
		}
	}
	t.Setenv("ISLAND_ISOLATION", "")

	write(t, filepath.Join(root, "box", ConfigFile), `{"command":["x"]}`)
	if s, err := LoadWith("box", LoadOptions{}); err != nil || s.Isolation != "vm" || s.Engine != DefaultEngine("vm") {
		t.Errorf("built-in default: %v %v", s, err)
	}

	// Default isolations exclude seatbelt.
	_, err := LoadWith("box", LoadOptions{Isolation: "seatbelt"})
	if err == nil || !strings.Contains(err.Error(), "supports container, vm") {
		t.Errorf("seatbelt on a default definition: %v", err)
	}
	if _, err := LoadWith("box", LoadOptions{Isolation: "jail"}); err == nil {
		t.Error("unknown isolation: want error")
	}
	write(t, filepath.Join(root, "box", ConfigFile), `{"command":["x"],"isolations":["jail"]}`)
	if _, err := LoadWith("box", LoadOptions{}); err == nil {
		t.Error("unknown entry in isolations: want error")
	}
}
