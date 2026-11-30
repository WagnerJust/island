package applecontainer

import (
	"encoding/json"
	"fmt"
	"time"
)

// Labelled is one container with an island label, as `island doctor`
// reads it.
type Labelled struct {
	Name, Island, Role, State string
	// Made is the forwarder's island.state label: the state dir whose
	// sessions made it ("" before the label).
	Made string
	// Uses is whether it is a session or check container that uses its
	// island's forwarders, by the reap's own rule (liveUser): running, or
	// stopped but young enough to be starting.
	Uses bool
}

// ParseLabelled reads `container list --all --format json` and keeps the
// containers with an island label.
func ParseLabelled(out string, now time.Time) ([]Labelled, error) {
	var all []containerInfo
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, fmt.Errorf("container list: %w", err)
	}
	var ls []Labelled
	for _, c := range all {
		l := c.Configuration.Labels
		if l["island"] == "" {
			continue
		}
		ls = append(ls, Labelled{Name: c.Configuration.ID, Island: l["island"], Role: l["island.role"],
			State: c.Status.State, Made: l[labelState], Uses: liveUser(c, now)})
	}
	return ls, nil
}
