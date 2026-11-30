//go:build darwin

package main

import (
	"time"

	"github.com/WagnerJust/island/internal/applecontainer"
)

// probeApple lists Apple container's containers that carry an island label.
func probeApple() ([]labelled, error) {
	out, err := quick("container", "list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	ls, err := applecontainer.ParseLabelled(out, time.Now())
	if err != nil {
		return nil, err
	}
	var cs []labelled
	for _, l := range ls {
		cs = append(cs, labelled{Engine: engineApple, Name: l.Name, Island: l.Island, Role: l.Role,
			State: l.State, Made: l.Made, Uses: l.Uses})
	}
	return cs, nil
}
