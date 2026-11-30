package main

import (
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// Idle forwarders.
//
// A forwarder is the one way out of an island's internal network, so it
// should run only while one of that island's sessions, or a check, does.
// One can still be left behind: a cleanup that was killed, an `up` with no
// session after it, or a forwarder made by an older island: on docker it
// carries restart policy unless-stopped and comes back at every boot until
// something removes it; Apple container's run from the first `up` until
// `down`. doctor lists them for docker and, on a Mac, Apple container, and
// says what removes them; ps notes the running ones.

// The engines whose forwarders doctor reads.
const (
	engineDocker = "docker"
	engineApple  = "apple-container"
)

// labelled is one container that carries an island label.
type labelled struct {
	// Engine is engineDocker ("" reads as docker) or engineApple.
	Engine             string
	Name, Island, Role string
	// State is the engine's: docker's running, exited, created, ...;
	// Apple container's running, stopped, ...
	State string
	// Restart is docker's restart policy, read for forwarders only; ""
	// when it couldn't be read. Apple container has none.
	Restart string
	// Made is a forwarder's island.state label when it names another
	// state dir than this one's for its island, else "".
	Made string
	// Uses is, under Apple container, whether a session or check container
	// uses its island's forwarders, by that backend's reap rule.
	Uses bool
}

func (c labelled) engine() string {
	if c.Engine == "" {
		return engineDocker
	}
	return c.Engine
}

// key is the engine and island, which own a set of forwarders together:
// a docker island and an Apple container one of the same name are apart.
func (c labelled) key() string { return c.engine() + "/" + c.Island }

// inUse are the docker roles whose running container means its island's
// forwarders are being used: a session, the sidecar a session or check's
// probes join, and check's own containers (it runs without a sidecar when
// one won't start).
var inUse = map[string]bool{"session": true, "sidecar": true, "check": true}

// busy reports whether c keeps its island's forwarders in use.
func (c labelled) busy() bool {
	if c.engine() == engineApple {
		return c.Uses
	}
	return inUse[c.Role] && c.State == "running"
}

// idleForwarders are the forwarders, in any state, whose island has no
// container that uses them on the same engine, by engine, island, name.
func idleForwarders(cs []labelled) []labelled {
	busy := map[string]bool{}
	for _, c := range cs {
		if c.busy() {
			busy[c.key()] = true
		}
	}
	var out []labelled
	for _, c := range cs {
		if c.Role == "forwarder" && !busy[c.key()] {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].key() != out[j].key() {
			return out[i].key() < out[j].key()
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// restartNote is what the forwarder's restart policy means at the next
// boot or daemon restart, "" when docker's answer depends on more than
// inspect shows (on-failure) or the policy is unread. An unless-stopped
// forwarder seen stopped while the daemon runs was stopped by hand, or it
// would be running again.
func restartNote(c labelled) string {
	running := c.State == "running" || c.State == "restarting"
	switch {
	case c.Restart == "always", c.Restart == "unless-stopped" && running:
		return "starts again at every boot"
	case c.Restart == "no" && running:
		return "doesn't come back after a reboot"
	case c.Restart == "no", c.Restart == "unless-stopped":
		return "stays stopped"
	}
	return ""
}

// restartText is a forwarder line's part about coming back.
func restartText(c labelled) string {
	if c.engine() == engineApple {
		return "no restart policy (Apple container has none)"
	}
	restart := "restart policy unread"
	if c.Restart != "" {
		restart = "restart " + c.Restart
	}
	if note := restartNote(c); note != "" {
		restart += ": " + note
	}
	return restart
}

// listLabelled is docker's containers with an island label, any state.
func listLabelled() ([]labelled, error) {
	out, err := quick("docker", "ps", "-a", "--filter", "label=island", "--format",
		"{{.Names}}\t{{.Label \"island\"}}\t{{.Label \"island.role\"}}\t{{.State}}\t{{.Label \"island.state\"}}")
	if err != nil || out == "" {
		return nil, err
	}
	var cs []labelled
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 4 {
			continue
		}
		c := labelled{Engine: engineDocker, Name: f[0], Island: f[1], Role: f[2], State: f[3]}
		if len(f) > 4 {
			c.Made = f[4]
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// probeContainers is listLabelled with each forwarder's restart policy.
// A forwarder removed between the two calls fails the inspect; then the
// policies stay unread rather than the list being lost.
func probeContainers() ([]labelled, error) {
	cs, err := listLabelled()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range cs {
		if c.Role == "forwarder" {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return cs, nil
	}
	out, err := quick("docker", append([]string{"inspect", "--format", "{{.Name}}\t{{.HostConfig.RestartPolicy.Name}}"}, names...)...)
	if err != nil {
		return cs, nil
	}
	policy := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if n, p, ok := strings.Cut(l, "\t"); ok {
			if p == "" {
				p = "no" // docker's default, as older containers report it
			}
			policy[strings.TrimPrefix(n, "/")] = p
		}
	}
	for i := range cs {
		cs[i].Restart = policy[cs[i].Name]
	}
	return cs, nil
}

// foreignOnly keeps a forwarder's Made only when it names another state
// dir than this one's for that island and engine.
func foreignOnly(cs []labelled) []labelled {
	for i, c := range cs {
		if c.Made == "" {
			continue
		}
		own := (&island.Island{Name: c.Island, Engine: c.engine()}).StateLabel()
		if c.Made == own {
			cs[i].Made = ""
		}
	}
	return cs
}

// downCommands is, for each engine and island with an idle forwarder (by
// key), the `island down` that would reach its forwarders: the definition
// has to resolve to that engine, by itself or with --isolation (container
// for docker on a Mac, vm for Apple container). An island with no
// definition by that name, or none that loads under that engine, is left
// out.
func downCommands(idle []labelled) map[string]string {
	out := map[string]string{}
	for _, c := range idle {
		if _, done := out[c.key()]; done || c.Island == "" {
			continue
		}
		iso := "container"
		if c.engine() == engineApple {
			iso = "vm"
		}
		if s, err := island.LoadWith(c.Island, island.LoadOptions{}); err == nil && s.Engine == c.engine() {
			out[c.key()] = "island down " + c.Island
		} else if s, err := island.LoadWith(c.Island, island.LoadOptions{Isolation: iso}); err == nil && s.Engine == c.engine() {
			out[c.key()] = "island down " + c.Island + " --isolation " + iso
		}
	}
	return out
}

// engines are the engines doctor read forwarders from, and why one
// couldn't be read.
func (m machine) forwarderEngines() (read []string, errs map[string]string) {
	errs = map[string]string{}
	if m.DockerUp {
		read = append(read, engineDocker)
		if m.ContainersErr != "" {
			errs[engineDocker] = m.ContainersErr
		}
	}
	if m.AppleContainer {
		read = append(read, engineApple)
		if m.AppleErr != "" {
			errs[engineApple] = m.AppleErr
		}
	}
	return read, errs
}

// printForwarders is doctor's forwarders line. Idle forwarders are a
// warning, not a failure: they are state left behind, not something this
// machine can't do, and doctor's exit status is for an install script to
// stop on the latter.
func (m machine) printForwarders(w io.Writer) {
	read, errs := m.forwarderEngines()
	if len(read) == 0 {
		return
	}
	for _, e := range read {
		if msg, ok := errs[e]; ok {
			fmt.Fprintf(w, "forwarders ?   couldn't list %s's containers: %s\n", e, msg)
		}
	}
	if len(errs) == len(read) {
		return
	}
	idle := idleForwarders(m.Containers)
	if len(idle) == 0 {
		var ok []string
		for _, e := range read {
			if _, bad := errs[e]; !bad {
				ok = append(ok, e)
			}
		}
		fmt.Fprintf(w, "forwarders ok  none without a session or check of their island (%s)\n", strings.Join(ok, ", "))
		return
	}
	n := "1 forwarder"
	if len(idle) > 1 {
		n = fmt.Sprintf("%d forwarders", len(idle))
	}
	fmt.Fprintf(w, "forwarders warn %s with no session or check of their island running: a way out of its network that nothing is using\n", n)
	for i := 0; i < len(idle); {
		k, sb, e := idle[i].key(), idle[i].Island, idle[i].engine()
		var names []string
		for ; i < len(idle) && idle[i].key() == k; i++ {
			c := idle[i]
			names = append(names, c.Name)
			made := ""
			if c.Made != "" {
				made = ", made under another state dir (" + c.Made + ")"
			}
			fmt.Fprintf(w, "  %-16s %s  %s, %s, %s%s\n", sb, c.Name, e, c.State, restartText(c), made)
		}
		if down, ok := m.Down[k]; ok {
			fmt.Fprintf(w, "  %-16s remove: %s\n", "", down)
			continue
		}
		if e == engineApple {
			fmt.Fprintf(w, "  %-16s remove: container rm -f %s; container network rm island-%s (no island named %q loads here under Apple container; if it ran from a path, `island down PATH --isolation vm` does the same)\n",
				"", strings.Join(names, " "), sb, sb)
			continue
		}
		byPath := "island down PATH"
		if island.EngineFor(m.OS, "vm") != "docker" {
			byPath += " --isolation container"
		}
		fmt.Fprintf(w, "  %-16s remove: docker rm -f %s (no island named %q loads here under docker; if it ran from a path, `%s` does the same)\n",
			"", strings.Join(names, " "), sb, byPath)
	}
}

// idleForwardersNotes are ps's notes on running forwarders with no
// session, one per engine that has some; none when an engine can't say.
func idleForwardersNotes() []string {
	var cs []labelled
	if _, err := exec.LookPath("docker"); err == nil {
		d, _ := listLabelled()
		cs = append(cs, d...)
	}
	if _, err := exec.LookPath("container"); err == nil {
		a, _ := probeApple()
		cs = append(cs, a...)
	}
	return runningIdleNotes(idleForwarders(cs))
}

func runningIdleNotes(idle []labelled) []string {
	var notes []string
	for _, e := range []string{engineDocker, engineApple} {
		n := 0
		var sbs []string
		for _, c := range idle {
			if c.engine() != e || c.State != "running" {
				continue
			}
			n++
			if len(sbs) == 0 || sbs[len(sbs)-1] != c.Island {
				sbs = append(sbs, c.Island)
			}
		}
		switch n {
		case 0:
		case 1:
			notes = append(notes, fmt.Sprintf("%s: 1 forwarder running with no session (%s); island doctor says what removes it", e, strings.Join(sbs, ", ")))
		default:
			notes = append(notes, fmt.Sprintf("%s: %d forwarders running with no session (%s); island doctor says what removes them", e, n, strings.Join(sbs, ", ")))
		}
	}
	return notes
}
