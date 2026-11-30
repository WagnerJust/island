package applecontainer

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestStaleBases(t *testing.T) {
	cur := "island-vm-base/demo:1111111111111111"
	refs := []string{
		cur,
		"island-vm-base/demo:2222222222222222", // an old base: pruned
		"docker.io/island-vm-base/demo:3333333333333333", // listed normalized: pruned, as listed
		"island-vm-base/demo-iot:4444444444444444",       // another island's base
		"island-vm-base/chur:5555555555555555",           // a prefix of the name
		"island-vm-base/demo:keep",                       // a tag made by hand
		"island-vm-base/demo",                            // no tag
		"island-vm/demo:latest",                          // the derived image
		"island-demo:latest",                             // the definition's image
		"island-vm-base/demo:2222222222222222",           // listed twice
	}
	got, err := staleBases("demo", refs, []string{cur, ""})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docker.io/island-vm-base/demo:3333333333333333", "island-vm-base/demo:2222222222222222"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	// The derived image's label names the base it was built on: never pruned,
	// even if it isn't the tag this build made.
	label := "island-vm-base/demo:2222222222222222"
	got, _ = staleBases("demo", refs, []string{cur, label})
	if len(got) != 1 || got[0] != "docker.io/island-vm-base/demo:3333333333333333" {
		t.Errorf("with the label kept: %q", got)
	}

	// The store lists the current base normalized: still recognised.
	if got, err := staleBases("demo", []string{"docker.io/" + cur, "island-vm-base/demo:2222222222222222"}, []string{cur}); err != nil || len(got) != 1 {
		t.Errorf("normalized current base: %q %v", got, err)
	}
}

// A list that doesn't show the current base is not understood, and nothing
// is picked from it.
func TestStaleBasesRefusesWithoutTheCurrentBase(t *testing.T) {
	refs := []string{"island-vm-base/demo:2222222222222222"}
	if got, err := staleBases("demo", refs, []string{"island-vm-base/demo:1111111111111111"}); err == nil || got != nil {
		t.Errorf("got %q %v, want an error and nothing", got, err)
	}
	if _, err := staleBases("demo", refs, []string{""}); err == nil {
		t.Error("no current base: want an error")
	}
}

func TestImageRefs(t *testing.T) {
	for _, out := range []string{
		`[{"reference":"a:1","descriptor":{"digest":"sha256:x"}},{"reference":"b:2"}]`,
		`[{"name":"a:1"},{"name":"b:2"}]`,
		`[{"configuration":{"name":"a:1"}},{"configuration":{"reference":"b:2"}}]`,
	} {
		got, err := imageRefs(out)
		if err != nil || !reflect.DeepEqual(got, []string{"a:1", "b:2"}) {
			t.Errorf("%s: %q %v", out, got, err)
		}
	}
	if _, err := imageRefs("NAME TAG\n"); err == nil {
		t.Error("table output: want an error")
	}
}

type fakeCLI struct {
	list   string
	rmFail map[string]bool
	calls  []string
}

func (f *fakeCLI) run(args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	switch {
	case len(args) >= 2 && args[0] == "image" && args[1] == "list":
		if f.list == "" {
			return "", errors.New("container image: XPC connection error")
		}
		return f.list, nil
	case len(args) == 3 && args[0] == "image" && args[1] == "rm":
		if f.rmFail[args[2]] {
			return "", errors.New("container image: in use")
		}
		return "", nil
	}
	return "", errors.New("unexpected call: " + strings.Join(args, " "))
}

func fake(t *testing.T, f *fakeCLI) {
	old := pruneCLI
	pruneCLI = f.run
	t.Cleanup(func() { pruneCLI = old })
}

func TestPruneBases(t *testing.T) {
	s := &island.Island{Name: "demo"}
	cur := "island-vm-base/demo:1111111111111111"
	f := &fakeCLI{
		list: `[{"reference":"` + cur + `"},{"reference":"island-vm-base/demo:2222222222222222"},` +
			`{"reference":"island-vm-base/demo:3333333333333333"},{"reference":"island-vm-base/other:4444444444444444"}]`,
		rmFail: map[string]bool{"island-vm-base/demo:2222222222222222": true},
	}
	fake(t, f)
	pruneBases(s, cur, cur)
	want := []string{
		"image list --format json",
		"image rm island-vm-base/demo:2222222222222222", // fails: warned, and the next is still tried
		"image rm island-vm-base/demo:3333333333333333",
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
}

// When the list fails or can't be read, nothing is removed and the build
// isn't failed (pruneBases has no error to return).
func TestPruneBasesWarnsOnly(t *testing.T) {
	s := &island.Island{Name: "demo"}
	for _, list := range []string{"", "not json", `[{"reference":"island-vm-base/demo:2222222222222222"}]`} {
		f := &fakeCLI{list: list}
		fake(t, f)
		pruneBases(s, "island-vm-base/demo:1111111111111111")
		if len(f.calls) != 1 {
			t.Errorf("list %q: calls %q, want only the list", list, f.calls)
		}
	}
}
