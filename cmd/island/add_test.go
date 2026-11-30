package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestAddArgs(t *testing.T) {
	ref, src, o, err := addArgs([]string{"box", "--name", "rg", "BurntSushi/ripgrep", "--bin=rg", "--package"})
	if err != nil || ref != "box" || src != "BurntSushi/ripgrep" || o.Name != "rg" ||
		!reflect.DeepEqual(o.Bins, []string{"rg"}) || !o.Package {
		t.Errorf("got %q %q %+v %v", ref, src, o, err)
	}
	for _, bad := range [][]string{{"box"}, {"box", "a", "b"}, {"box", "src", "--nme", "x"}, {"box", "src", "--bin"}} {
		if _, _, _, err := addArgs(bad); err == nil {
			t.Errorf("addArgs(%v) should fail", bad)
		}
	}
}

func TestAddRejectsUnknownFlagsAndAs(t *testing.T) {
	if err := run([]string{"add", "box", "src", "--as", "x"}); err == nil || !strings.Contains(err.Error(), "--as") {
		t.Errorf("add --as: %v", err)
	}
	if err := run([]string{"add", "box", "src", "--nme", "x"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("add --nme: %v", err)
	}
}
