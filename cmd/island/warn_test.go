package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

// failingCheck is a backend whose check fails; nothing else is called.
type failingCheck struct{ island.Backend }

func (failingCheck) Check(*island.Island) error { return errors.New("2 probe(s) failed") }

// TestCheckWarnsWhateverTheResult: the warnings print after a failed check
// too, and the check's own error still comes back.
func TestCheckWarnsWhateverTheResult(t *testing.T) {
	s := &island.Island{Name: "t", Config: island.Config{
		PassEnv: []string{"GITHUB_TOKEN"},
		Routes:  []island.Route{{Host: "search.example", Port: 443, Fetches: true}},
	}}
	out, err := capture(t, func() error { return checkAndWarn(failingCheck{}, s) })
	if err == nil || err.Error() != "2 probe(s) failed" {
		t.Errorf("err = %v, want the check's own", err)
	}
	for _, want := range []string{"warn  search.example:443", "warn  passEnv GITHUB_TOKEN"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
