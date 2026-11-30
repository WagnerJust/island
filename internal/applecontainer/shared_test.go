package applecontainer

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

// A session's ${cwd} env is expanded, and a mount under it is shared after
// the working directory, which it sits inside.
func TestRunArgsCwdVar(t *testing.T) {
	s := testIsland(t)
	os.MkdirAll(filepath.Join(s.Dir, "skills"), 0o755)
	s.Env = map[string]string{"PI_CODING_AGENT_DIR": "${cwd}/.pi-agent"}
	s.Mounts = []island.Mount{{Src: "skills", Dst: "${cwd}/.pi-agent/skills"}}
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(cwd, ".pi-agent", "skills"), 0o755)
	a, err := runArgs(s, "island-vm/t", nil, []string{"pi"}, sessionOpts{name: "n", role: "session", cwd: cwd, mounts: true})
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(a, " ")
	if !strings.Contains(j, "-e PI_CODING_AGENT_DIR="+cwd+"/.pi-agent ") {
		t.Errorf("env not expanded:\n%s", j)
	}
	share := "-v " + cwd + ":" + cwd + " "
	nested := "-v " + filepath.Join(s.Dir, "skills") + ":" + cwd + "/.pi-agent/skills:ro"
	if si, ni := strings.Index(j, share), strings.Index(j, nested); si < 0 || ni < si {
		t.Errorf("the nested share must follow the working directory's:\n%s", j)
	}

	os.RemoveAll(filepath.Join(cwd, ".pi-agent"))
	if _, err := runArgs(s, "island-vm/t", nil, []string{"pi"}, sessionOpts{name: "n", role: "session", cwd: cwd, mounts: true}); err == nil {
		t.Error("a missing mount point must be refused")
	}
}

// A borrower builds no base: build starts from the image its owner built,
// and refuses when that isn't in the store, naming the owner.
func TestBorrowBase(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ISLAND_HOME", root)
	for name, body := range map[string]string{
		"pi-iot/island.json":   `{"command":["pi"]}`,
		"pi-iot/Dockerfile":    "FROM scratch\n",
		"research/island.json": `{"image":"island-pi-iot","command":["pi","-p"]}`,
	} {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	r, err := island.Load("research")
	if err != nil {
		t.Fatal(err)
	}
	asked := []string{}
	have := func(ref string) bool { asked = append(asked, ref); return false }
	err = borrowBase(r, nil, have)
	if err == nil || !strings.Contains(err.Error(), "run: island build pi-iot --isolation vm") {
		t.Errorf("owner's image missing: %v", err)
	}
	if !reflect.DeepEqual(asked, []string{"island-pi-iot"}) {
		t.Errorf("looked for %q, want only the owner's image", asked)
	}
	if err := borrowBase(r, nil, func(string) bool { return true }); err != nil {
		t.Errorf("owner's image present: %v", err)
	}
	if err := borrowBase(r, []string{"--no-cache"}, func(string) bool { return true }); err == nil {
		t.Error("build args on a borrower: want an error")
	}

	o, _ := island.Load("pi-iot")
	got := baseBuildArgs(o, "/tmp/add.Dockerfile", []string{"--build-arg", "X=1"})
	want := []string{"build", "-t", "island-pi-iot", "-f", "/tmp/add.Dockerfile", "--build-arg", "X=1", o.Dir}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("owner's base build: %q", got)
	}

	// Each definition tags and prunes only its own bases, so the borrower's
	// derive and the owner's rebuild leave each other's alone.
	if baseTag(r, "sha256:0123456789abcdef0123") != "island-vm-base/research:0123456789abcdef" {
		t.Errorf("borrower's base tag: %s", baseTag(r, "sha256:0123456789abcdef0123"))
	}
	refs := []string{"island-vm-base/pi-iot:1111111111111111", "island-vm-base/pi-iot:2222222222222222",
		"island-vm-base/research:3333333333333333", "island-vm-base/research:4444444444444444", "island-pi-iot:latest"}
	if got, _ := staleBases("research", refs, []string{"island-vm-base/research:4444444444444444"}); !reflect.DeepEqual(got, []string{"island-vm-base/research:3333333333333333"}) {
		t.Errorf("borrower's prune: %q", got)
	}
	if got, _ := staleBases("pi-iot", refs, []string{"island-vm-base/pi-iot:2222222222222222"}); !reflect.DeepEqual(got, []string{"island-vm-base/pi-iot:1111111111111111"}) {
		t.Errorf("owner's prune: %q", got)
	}
}
