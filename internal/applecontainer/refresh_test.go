package applecontainer

import (
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

// Literal upstreams resolve without a lookup, so these run offline.
func TestUpToDate(t *testing.T) {
	routes := []island.Route{
		{Host: "model.ts.net", Port: 80, Upstream: "100.64.0.1"},
		{Host: "model.ts.net", Port: 443, Upstream: "100.64.0.1"},
		{Host: "other.ts.net", Port: 80, Upstream: "100.64.0.9"},
	}
	f := fwdSpec{Host: "model.ts.net", Up: map[int]string{80: "100.64.0.1:80", 443: "100.64.0.1:443"}}
	for label, want := range map[string]bool{
		"80>100.64.0.1:80,443>100.64.0.1:443": true,  // exact
		"443>100.64.0.1:443,80>100.64.0.1:80": true,  // same, other order
		"80>100.64.0.2:80,443>100.64.0.1:443": false, // a port's address moved
		"80>100.64.0.1:80":                    false, // a port missing
		"":                                    false,
	} {
		if got := upToDate(label, f, routes); got != want {
			t.Errorf("upToDate(%q) = %v, want %v", label, got, want)
		}
	}
	if got := hostRoutes(routes, "model.ts.net"); len(got) != 2 {
		t.Errorf("hostRoutes = %v", got)
	}
}
