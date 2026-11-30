package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// userTemplate writes a template named name into dir.
func userTemplate(t *testing.T, dir, name, desc string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(p, "island.json"), []byte(`{"description":"`+desc+`","command":["agent"]}`), 0o644)
	os.WriteFile(filepath.Join(p, "Dockerfile"), []byte("FROM debian\nUSER {{.UID}}\n"), 0o644)
	return p
}

// TestMain keeps the machine's own templates out of these tests: a
// ~/.config/island-templates/pi would otherwise stand in for the built-in.
func TestMain(m *testing.M) {
	os.Setenv("ISLAND_TEMPLATES", filepath.Join(os.TempDir(), fmt.Sprintf("island-test-no-templates-%d", os.Getpid())))
	os.Exit(m.Run())
}

// listing runs `island templates` and splits each line into name,
// description and source (the last field).
func listing(t *testing.T) (out string, rows [][3]string) {
	t.Helper()
	out, err := capture(t, func() error { return run([]string{"templates"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			t.Fatalf("short line %q", l)
		}
		rows = append(rows, [3]string{f[0], strings.Join(f[1:len(f)-1], " "), f[len(f)-1]})
	}
	return out, rows
}

func TestTemplatesListing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ISLAND_HOME", filepath.Join(home, ".config", "island"))
	tdir := filepath.Join(home, "tpls")
	t.Setenv("ISLAND_TEMPLATES", tdir)
	out, rows := listing(t)
	if len(rows) != 4 {
		t.Fatalf("absent user dir: want the 4 built-ins, got\n%s", out)
	}
	for _, r := range rows {
		if r[2] != "built-in" || r[1] == "" {
			t.Errorf("built-in line: %q", r)
		}
	}

	userTemplate(t, tdir, "agent", "my agent")
	userTemplate(t, tdir, "pi", "my pi")
	out, rows = listing(t)
	want := [][2]string{{"agent", "~/tpls/agent"}, {"base", "built-in"}, {"iot", "built-in"}, {"pi", "~/tpls/pi"}, {"pi", "built-in"}, {"pi-iot", "built-in"}}
	if len(rows) != len(want) {
		t.Fatalf("got\n%s", out)
	}
	for i, w := range want {
		if rows[i][0] != w[0] || rows[i][2] != w[1] {
			t.Errorf("row %d: got %s ... %s, want %v", i, rows[i][0], rows[i][2], w)
		}
	}
	if rows[0][1] != "my agent" || rows[3][1] != "(shadows the built-in) my pi" || !strings.HasPrefix(rows[4][1], "(shadowed by yours) The PI") {
		t.Errorf("descriptions and shadow marks:\n%s", out)
	}
	if strings.Count(out, "(shadow") != 2 {
		t.Errorf("a mark on an unshadowed template:\n%s", out)
	}
	// Name and description columns start in the same place on every line.
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if l[:2] != "  " || l[10] != ' ' || l[11] == ' ' {
			t.Errorf("columns: %q", l)
		}
	}
	if err := run([]string{"templates", "x"}); err == nil {
		t.Error("want an error for an argument")
	}
}

// TestTemplatesListingRendersDescriptions: a user template's description is
// shown as `new` would render it here, and raw when it doesn't render.
func TestTemplatesListingRendersDescriptions(t *testing.T) {
	tdir := t.TempDir()
	t.Setenv("ISLAND_HOME", t.TempDir())
	t.Setenv("ISLAND_TEMPLATES", tdir)
	userTemplate(t, tdir, "agent", `{{.Name}} for {{.User}}`)
	userTemplate(t, tdir, "broken", `{{.Nope}} stays`)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	_, rows := listing(t)
	got := map[string]string{}
	for _, r := range rows {
		got[r[0]] = r[1]
	}
	if got["agent"] != "agent for "+u.Username || got["broken"] != "{{.Nope}} stays" {
		t.Errorf("got %q and %q", got["agent"], got["broken"])
	}
}

func TestNewNamesTheSource(t *testing.T) {
	home, tdir := t.TempDir(), t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_TEMPLATES", tdir)
	t.Setenv("ISLAND_ISOLATION", "")
	agent := userTemplate(t, tdir, "agent", "a")
	base := userTemplate(t, tdir, "base", "my base")

	for _, tc := range []struct{ name, from, want string }{
		{"a", "agent", "from template " + agent + "\n"},
		{"b", "base", "from template " + base + " (yours; shadows the built-in base)\n"},
		{"c", "pi", "from template pi\n"},
		{"d", agent, "from template " + agent + "\n"},
	} {
		out, err := capture(t, func() error { return run([]string{"new", tc.name, "--from", tc.from}) })
		if err != nil {
			t.Fatalf("%s: %v", tc.from, err)
		}
		if first := strings.SplitN(out, "\n", 2)[0] + "\n"; first != "created "+filepath.Join(home, tc.name)+" "+tc.want {
			t.Errorf("%s: %q", tc.from, first)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, "b", "island.json")); !strings.Contains(string(b), "my base") {
		t.Errorf("new --from base did not use the user's base: %s", b)
	}
	if _, err := capture(t, func() error { return run([]string{"new", "e", "--from", "nope"}) }); err == nil ||
		!strings.Contains(err.Error(), "yours, in "+tdir+": agent, base; built-in: base, iot, pi, pi-iot") {
		t.Errorf("unknown: %v", err)
	}
}

func TestInstallResolvesUserTemplate(t *testing.T) {
	home, tdir := t.TempDir(), t.TempDir()
	t.Setenv("ISLAND_HOME", home)
	t.Setenv("ISLAND_TEMPLATES", tdir)
	t.Setenv("ISLAND_ISOLATION", "container")
	// No docker: install renders, then fails at build, which is as far as
	// this test needs it to go.
	t.Setenv("PATH", t.TempDir())
	agent := userTemplate(t, tdir, "agent", "a")

	out, err := capture(t, func() error { return run([]string{"install", "agent"}) })
	if err == nil {
		t.Fatal("want a build failure without docker")
	}
	if !strings.Contains(out, "rendered template "+agent+" into "+filepath.Join(home, "agent")) {
		t.Errorf("output: %q (%v)", out, err)
	}
	if _, err := os.Stat(filepath.Join(home, "agent", "Dockerfile")); err != nil {
		t.Error(err)
	}
	if _, err := capture(t, func() error { return run([]string{"install", "nope"}) }); err == nil ||
		!strings.Contains(err.Error(), `"nope" is neither an installed island nor a template (yours, in `+tdir+": agent; built-in:") {
		t.Errorf("unknown: %v", err)
	}
}
