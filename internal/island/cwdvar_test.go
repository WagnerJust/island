package island

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCwdRel(t *testing.T) {
	for v, want := range map[string]string{
		"${cwd}":                    ".",
		"${cwd}/":                   ".",
		"${cwd}/.pi-agent":          ".pi-agent",
		"${cwd}/a/../b":             "b",
		"${cwd}/runs//one/":         "runs/one",
		"/home/you/.config/x":       "",
		"value with no placeholder": "",
	} {
		rel, uses, err := cwdRel(v)
		if err != nil || uses != (want != "") || rel != want {
			t.Errorf("%q: got %q %v %v, want %q", v, rel, uses, err, want)
		}
	}
	for _, v := range []string{
		"${cwd}/../x",       // leaves the working directory
		"${cwd}/a/../../x",  // so does this, once cleaned
		"${cwd}x",           // no slash after it
		"prefix:${cwd}/bin", // not at the start
		"${cwd}/a:${cwd}/b", // twice
		"${CWD}/x",          // a spelling that would pass through as it is
	} {
		if _, uses, err := cwdRel(v); err == nil || !uses {
			t.Errorf("%q: want an error, got uses=%v err=%v", v, uses, err)
		}
	}
}

func TestLoadCwdVar(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	write(t, filepath.Join(root, "ok", ConfigFile), `{"description":"keeps state in ${cwd}/.pi-agent","command":["pi"],
		"env":{"PI_CODING_AGENT_DIR":"${cwd}/.pi-agent"},
		"mounts":[{"src":"skills","dst":"${cwd}/.pi-agent/skills"}]}`)
	if _, err := Load("ok"); err != nil {
		t.Fatalf("env and mount dst under ${cwd}: %v", err)
	}
	write(t, filepath.Join(root, "ro", ConfigFile), `{"command":["pi"],"cwd":"ro","env":{"PI_CODING_AGENT_DIR":"${cwd}/.pi-agent"}}`)
	if _, err := Load("ro"); err != nil {
		t.Errorf("cwd ro with an env under ${cwd} is allowed: %v", err)
	}
	for name, body := range map[string]string{
		"escape":   `{"command":["pi"],"env":{"D":"${cwd}/../elsewhere"}}`,
		"none":     `{"command":["pi"],"cwd":"none","env":{"D":"${cwd}/.pi-agent"}}`,
		"nonemnt":  `{"command":["pi"],"cwd":"none","mounts":[{"src":"/","dst":"${cwd}/x"}]}`,
		"src":      `{"command":["pi"],"mounts":[{"src":"${cwd}/x","dst":"/x"}]}`,
		"command":  `{"command":["pi","--dir","${cwd}"]}`,
		"route":    `{"command":["pi"],"routes":[{"host":"${cwd}","port":80}]}`,
		"passenv":  `{"command":["pi"],"passEnv":["${cwd}"]}`,
		"envkey":   `{"command":["pi"],"env":{"${cwd}":"x"}}`,
		"whole":    `{"command":["pi"],"mounts":[{"src":"/","dst":"${cwd}"}]}`,
		"mntesc":   `{"command":["pi"],"mounts":[{"src":"/","dst":"${cwd}/../x"}]}`,
		"template": `{"command":["pi"],"env":{"D":"${CWD}/x"}}`,
	} {
		write(t, filepath.Join(root, name, ConfigFile), body)
		if _, err := Load(name); err == nil {
			t.Errorf("%s: want a load error", name)
		} else if !strings.Contains(err.Error(), "${cwd}") && !strings.Contains(err.Error(), "working directory") {
			t.Errorf("%s: the error should name ${cwd}: %v", name, err)
		}
	}
}

// cwdIsland is a docker island whose agent dir and a skills mount live in
// the working directory, and a project directory to run it in.
func cwdIsland(t *testing.T, cwdMode string) (*Island, string, string) {
	t.Helper()
	dir := t.TempDir()
	skills := filepath.Join(dir, "skills")
	os.MkdirAll(skills, 0o755)
	work, _ := filepath.EvalSymlinks(t.TempDir())
	proj := filepath.Join(work, "run-1")
	os.MkdirAll(filepath.Join(proj, ".pi-agent", "skills"), 0o755)
	s := &Island{Name: "research", Dir: dir, Config: Config{Image: "island-pi-iot", Isolation: "container", Cwd: cwdMode,
		Command: []string{"pi"},
		Env:     map[string]string{"PI_CODING_AGENT_DIR": "${cwd}/.pi-agent", "PI_OFFLINE": "1"},
		Mounts:  []Mount{{Src: "skills", Dst: "${cwd}/.pi-agent/skills"}},
	}}
	return s, proj, skills
}

func TestRunArgsExpandsCwd(t *testing.T) {
	s, proj, skills := cwdIsland(t, "rw")
	a, err := s.RunArgs([]string{"pi"}, false, proj)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(envFlags(a), " "); got != "PI_CODING_AGENT_DIR="+proj+"/.pi-agent PI_OFFLINE=1" {
		t.Errorf("env: %s", got)
	}
	j := strings.Join(a, " ")
	cwdMount := "--mount type=bind,src=" + proj + ",dst=" + proj + " -w " + proj
	nested := "--mount type=bind,src=" + skills + ",dst=" + proj + "/.pi-agent/skills,readonly"
	ci, ni := strings.Index(j, cwdMount), strings.Index(j, nested)
	if ci < 0 || ni < 0 || ni < ci {
		t.Errorf("the nested mount must follow the working directory's (cwd at %d, nested at %d):\n%s", ci, ni, j)
	}
	if strings.Contains(j, CwdVar) || strings.Contains(j, CwdLabel) {
		t.Errorf("placeholder left in the run line: %s", j)
	}

	// Through the backend, as `island args` prints it.
	b, err := (dockerBackend{}).Args(s, []string{"pi"}, proj)
	if err != nil || !strings.Contains(strings.Join(b, " "), "PI_CODING_AGENT_DIR="+proj+"/.pi-agent") {
		t.Errorf("args: %v %v", b, err)
	}
}

func TestRunArgsMountPointRules(t *testing.T) {
	s, proj, _ := cwdIsland(t, "rw")
	os.RemoveAll(filepath.Join(proj, ".pi-agent", "skills"))
	if _, err := s.RunArgs([]string{"pi"}, false, proj); err == nil || !strings.Contains(err.Error(), "mkdir -p "+proj+"/.pi-agent/skills") {
		t.Errorf("a missing mount point must be refused with the mkdir to run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proj, ".pi-agent", "skills")); err == nil {
		t.Error("the refusal must not create the mount point")
	}

	// A link where the mount point goes, which a session could have made.
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(proj, ".pi-agent", "skills"))
	if _, err := s.RunArgs([]string{"pi"}, false, proj); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("a symlinked mount point must be refused: %v", err)
	}
	os.Remove(filepath.Join(proj, ".pi-agent", "skills"))
	os.RemoveAll(filepath.Join(proj, ".pi-agent"))
	os.Symlink(elsewhere, filepath.Join(proj, ".pi-agent"))
	os.MkdirAll(filepath.Join(elsewhere, "skills"), 0o755)
	if _, err := s.RunArgs([]string{"pi"}, false, proj); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("a symlinked parent of the mount point must be refused: %v", err)
	}
	os.Remove(filepath.Join(proj, ".pi-agent"))

	// A file where a directory mounts.
	write(t, filepath.Join(proj, ".pi-agent", "skills"), "")
	if _, err := s.RunArgs([]string{"pi"}, false, proj); err == nil || !strings.Contains(err.Error(), "must be a directory") {
		t.Errorf("a file mount point for a directory: %v", err)
	}

	// The source is still checked first: never let docker create it.
	s.Mounts = []Mount{{Src: "missing", Dst: "${cwd}/x"}}
	if _, err := s.RunArgs([]string{"pi"}, false, proj); err == nil || !strings.Contains(err.Error(), "mount source") {
		t.Errorf("a missing source under ${cwd}: %v", err)
	}
}

func TestMakeMountPoints(t *testing.T) {
	s, _, _ := cwdIsland(t, "rw")
	write(t, filepath.Join(s.Dir, "prompt.md"), "be brief")
	s.Mounts = append(s.Mounts, Mount{Src: "prompt.md", Dst: "${cwd}/.pi-agent/SYSTEM.md"})
	scratch, _ := filepath.EvalSymlinks(t.TempDir())
	if err := s.MakeMountPoints(scratch); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(scratch, ".pi-agent", "skills")); err != nil || !fi.IsDir() {
		t.Errorf("directory mount point: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(scratch, ".pi-agent", "SYSTEM.md")); err != nil || fi.IsDir() {
		t.Errorf("file mount point: %v", err)
	}
	if _, err := s.RunArgs([]string{"pi"}, false, scratch); err != nil {
		t.Errorf("a session in the prepared scratch project: %v", err)
	}
}

func TestCwdUsesInCheck(t *testing.T) {
	s, _, skills := cwdIsland(t, "rw")
	var b bytes.Buffer
	s.PrintDisclosures(&b)
	out := b.String()
	for _, want := range []string{
		"cwd   env PI_CODING_AGENT_DIR = <working directory>/.pi-agent (inside the working directory, read-write",
		"cwd   mount " + skills + " = <working directory>/.pi-agent/skills (read-only mount inside the working directory",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "PI_OFFLINE") {
		t.Errorf("an env without ${cwd} isn't a use:\n%s", out)
	}

	s.Cwd = "ro"
	b.Reset()
	s.PrintDisclosures(&b)
	if !strings.Contains(b.String(), "which is read-only: the session can read it but not write it") {
		t.Errorf("cwd ro: check must say the path is read-only:\n%s", b.String())
	}

	// The write scope shows a writable nested mount at its placeholder.
	s.Cwd = "rw"
	s.Mounts[0].RW = true
	b.Reset()
	if err := PrintWriteScope(&b, s); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "write  "+skills+" -> <working directory>/.pi-agent/skills") {
		t.Errorf("write scope:\n%s", b.String())
	}
	// And the audit's roots are the source, never the placeholder.
	roots, err := s.WriteScope("/work/run-1")
	if err != nil || strings.Join(roots, " ") != "/work/run-1 "+skills {
		t.Errorf("write scope roots: %q %v", roots, err)
	}
}

func TestSessionEnvWithoutCwd(t *testing.T) {
	s := &Island{Config: Config{Env: map[string]string{"D": "${cwd}/x", "E": "plain"}}}
	if got := s.SessionEnv("/work"); got["D"] != "/work/x" || got["E"] != "plain" {
		t.Errorf("expanded: %v", got)
	}
	if got := s.SessionEnv(""); got["D"] != "${cwd}/x" {
		t.Errorf("no working directory leaves it: %v", got)
	}
	if s.Env["D"] != "${cwd}/x" {
		t.Error("SessionEnv must not change the definition")
	}
}

func TestCwdUseInAutorunDir(t *testing.T) {
	s := &Island{Config: Config{Cwd: "rw", Env: map[string]string{"PI_CODING_AGENT_DIR": "${cwd}/.pi/agent", "OK": "${cwd}/.pi-agent"}}}
	us := s.CwdUses()
	if len(us) != 2 || !strings.Contains(us[1].Note, ".pi is a directory host tools load") || strings.Contains(us[0].Note, "host tools load") {
		t.Errorf("uses: %+v", us)
	}
}
