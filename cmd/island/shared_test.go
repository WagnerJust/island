package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListLine(t *testing.T) {
	if got := listLine("pi-iot", ""); got != "pi-iot" {
		t.Errorf("no note: %q", got)
	}
	if got := listLine("research", "image island-pi-iot from pi-iot"); strings.Fields(got)[0] != "research" {
		t.Errorf("the name must be the first field: %q", got)
	}
}

func TestAddAndToolsOnABorrower(t *testing.T) {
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
	if err := run([]string{"add", "research", "./x"}); err == nil || !strings.Contains(err.Error(), "island add pi-iot SOURCE") {
		t.Errorf("add: %v", err)
	}
	if err := run([]string{"tools", "research"}); err == nil || !strings.Contains(err.Error(), "island tools pi-iot") {
		t.Errorf("tools: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "research", "tools.json")); err == nil {
		t.Error("the refusal must write nothing")
	}
}
