package applecontainer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A fake `container` CLI, for driving the real claim, reap, session and
// refresher paths across processes (lifetime_test.go). The test binary is
// the fake: a `container` script on PATH runs it with APLT_MODE=container.
// State lives in files under $APLT_STATE, one op at a time under a flock.
//
// It models what 1.7.1 was seen to do: a foreground `run` lists its
// container as stopped until its VM is up, then running; the container
// outlives its client (a killed client leaves it running, or, killed before
// the start, stopped); --rm removes it when it ends. Every forwarder gets an
// address no other has had, so a recreated forwarder never has the old one.
//
// A session's client checks, every 50 ms while its container runs, that
// each address its /etc/hosts pins (ISLAND_HOSTS) is held by a running
// forwarder, and writes "BROKEN" to $APLT_STATE/events when one isn't.
//
// Environment of a `run` client: APLT_PRELIST, how long before its
// container is listed at all (the client still reaching the apiserver);
// APLT_PRESTART, how long it is listed stopped; APLT_RUNFOR, how long it
// runs. APLT_BLOCK_INSPECT=n makes the n-th `inspect` that finds a
// forwarder, from one parent process, wait until $APLT_STATE/unblock
// exists. A claim's first is its read of the addresses: up inspects only
// before it makes the forwarder.

type fakeC struct {
	ID      string            `json:"id"`
	Labels  map[string]string `json:"labels"`
	Created string            `json:"created"`
	State   string            `json:"state"`
	Nets    []string          `json:"nets"`
	Addr    string            `json:"addr"`
	Hosts   string            `json:"hosts"`
	Gen     int               `json:"gen"`
}

func (c fakeC) info() map[string]any {
	var nets []map[string]string
	if c.State == "running" {
		for _, n := range c.Nets {
			nets = append(nets, map[string]string{"network": n, "ipv4Address": c.Addr + "/24", "ipv4Gateway": "10.9.0.1"})
		}
	}
	return map[string]any{
		"configuration": map[string]any{"id": c.ID, "labels": c.Labels, "creationDate": c.Created},
		"status":        map[string]any{"state": c.State, "networks": nets},
	}
}

type fakeEngine struct{ dir string }

func (f fakeEngine) path(parts ...string) string {
	return filepath.Join(append([]string{f.dir}, parts...)...)
}

func (f fakeEngine) lock() func() {
	l, err := os.OpenFile(f.path("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		panic(err)
	}
	syscall.Flock(int(l.Fd()), syscall.LOCK_EX)
	return func() { l.Close() }
}

func (f fakeEngine) get(id string) (fakeC, bool) {
	var c fakeC
	b, err := os.ReadFile(f.path("c", id+".json"))
	if err != nil {
		return c, false
	}
	return c, json.Unmarshal(b, &c) == nil
}

func (f fakeEngine) put(c fakeC) {
	os.MkdirAll(f.path("c"), 0o700)
	b, _ := json.Marshal(c)
	tmp := f.path("c", c.ID+".tmp")
	os.WriteFile(tmp, b, 0o600)
	os.Rename(tmp, f.path("c", c.ID+".json"))
}

func (f fakeEngine) all() []fakeC {
	es, _ := os.ReadDir(f.path("c"))
	var out []fakeC
	for _, e := range es {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if c, ok := f.get(id); ok {
				out = append(out, c)
			}
		}
	}
	return out
}

func (f fakeEngine) note(file, line string) {
	l, err := os.OpenFile(f.path(file), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		fmt.Fprintln(l, line)
		l.Close()
	}
}

func (f fakeEngine) count(name string) int {
	b, _ := os.ReadFile(f.path(name))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	os.WriteFile(f.path(name), []byte(strconv.Itoa(n)), 0o600)
	return n
}

// broken lists the pinned addresses of running sessions and checks that no
// running forwarder holds.
func (f fakeEngine) broken() []string {
	held := map[string]bool{}
	cs := f.all()
	for _, c := range cs {
		if c.Labels["island.role"] == "forwarder" && c.State == "running" {
			held[c.Addr] = true
		}
	}
	var out []string
	for _, c := range cs {
		if c.State != "running" || c.Hosts == "" {
			continue
		}
		for _, e := range strings.Split(c.Hosts, ",") {
			if ip, _, _ := strings.Cut(e, " "); !held[ip] {
				out = append(out, c.ID+" pins "+ip)
			}
		}
	}
	return out
}

func envDur(k string) time.Duration {
	d, _ := time.ParseDuration(os.Getenv(k))
	return d
}

// valueFlags are the `container run` flags that take a value.
var valueFlags = map[string]bool{"--name": true, "--label": true, "--network": true, "--memory": true, "--cpus": true,
	"--cap-drop": true, "--cap-add": true, "--entrypoint": true, "--user": true, "-v": true, "-e": true, "-w": true}

func fakeContainer(args []string) int {
	f := fakeEngine{os.Getenv("APLT_STATE")}
	fail := func(msg string) int { fmt.Fprintln(os.Stderr, "Error: "+msg); return 1 }
	out := func(v any) int { b, _ := json.Marshal(v); fmt.Println(string(b)); return 0 }
	if len(args) == 0 {
		return fail("no command")
	}
	unlock := f.lock()
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	switch args[0] {
	case "list":
		all := len(args) > 1 && args[1] == "--all"
		list := []map[string]any{}
		for _, c := range f.all() {
			if all || c.State == "running" {
				list = append(list, c.info())
			}
		}
		return out(list)
	case "inspect":
		c, ok := f.get(args[1])
		if !ok {
			return fail("container " + args[1] + " not found")
		}
		if n, _ := strconv.Atoi(os.Getenv("APLT_BLOCK_INSPECT")); n > 0 && c.Labels["island.role"] == "forwarder" &&
			f.count(fmt.Sprintf("inspects-%d", os.Getppid())) == n {
			unlock()
			locked = false
			f.note("events", "blocked inspect")
			for {
				if _, err := os.Stat(f.path("unblock")); err == nil {
					break
				}
				if _, err := os.Stat(f.dir); err != nil {
					return fail("the test is gone")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		return out([]map[string]any{c.info()})
	case "image":
		if args[1] != "inspect" {
			return 0
		}
		return out([]map[string]any{{
			"configuration": map[string]any{"name": args[2], "descriptor": map[string]string{"digest": "sha256:00"}},
			"variants": []map[string]any{{
				"platform": map[string]string{"os": "linux", "architecture": runtime.GOARCH},
				"config":   map[string]any{"config": map[string]any{"Labels": map[string]string{labelInit: os.Getenv("APLT_INIT")}}, "rootfs": map[string]any{"diff_ids": []string{}}},
			}},
		}})
	case "network":
		nw := args[len(args)-1]
		switch args[1] {
		case "inspect":
			if _, err := os.Stat(f.path("n-" + nw)); err != nil {
				return fail("network " + nw + " not found")
			}
			return out([]map[string]any{{"configuration": map[string]any{"mode": "hostOnly"},
				"status": map[string]string{"ipv4Gateway": "10.9.0.1", "ipv4Subnet": "10.9.0.0/24"}}})
		case "create":
			os.WriteFile(f.path("n-"+nw), nil, 0o600)
		case "rm":
			os.Remove(f.path("n-" + nw))
		}
		return 0
	case "rm", "stop":
		id := args[len(args)-1]
		f.note("calls", args[0]+" "+id)
		os.Remove(f.path("c", id+".json"))
		return 0
	case "logs":
		if _, ok := f.get(args[1]); !ok {
			return fail("container " + args[1] + " not found")
		}
		fmt.Println("2026/11/23 00:00:00 socat[1] N accepting connections")
		return 0
	case "exec":
		return 0
	case "run":
		c := fakeC{Labels: map[string]string{}, Created: time.Now().UTC().Format(time.RFC3339), State: "stopped"}
		detach := false
		for i := 1; i < len(args); i++ {
			a := args[i]
			if !valueFlags[a] {
				if a == "-d" {
					detach = true
				}
				if strings.HasPrefix(a, "-") {
					continue
				}
				break // the image
			}
			i++
			v := args[i]
			switch a {
			case "--name":
				c.ID = v
			case "--label":
				k, val, _ := strings.Cut(v, "=")
				c.Labels[k] = val
			case "--network":
				c.Nets = append(c.Nets, v)
			case "-e":
				if h, ok := strings.CutPrefix(v, "ISLAND_HOSTS="); ok {
					c.Hosts = h
				}
			}
		}
		if _, ok := f.get(c.ID); ok {
			return fail("container " + c.ID + " already exists")
		}
		c.Gen = f.count("gen")
		c.Addr = fmt.Sprintf("10.9.%d.%d", c.Gen/250, c.Gen%250+2)
		if detach {
			c.State = "running"
			f.put(c)
			f.note("calls", "run -d "+c.ID)
			fmt.Println(c.ID)
			return 0
		}
		unlock()
		locked = false
		return f.client(c)
	}
	return fail("unknown command " + args[0])
}

// client is a foreground `run`: the session's client.
func (f fakeEngine) client(c fakeC) int {
	f.note("events", fmt.Sprintf("client %s %d", c.ID, os.Getpid()))
	time.Sleep(envDur("APLT_PRELIST"))
	func() { defer f.lock()(); f.put(c) }()
	time.Sleep(envDur("APLT_PRESTART"))
	func() {
		defer f.lock()()
		if cur, ok := f.get(c.ID); ok {
			cur.State = "running"
			f.put(cur)
		}
	}()
	f.note("events", "running "+c.ID)
	end := time.Now().Add(envDur("APLT_RUNFOR"))
	for time.Now().Before(end) {
		gone := false
		func() {
			defer f.lock()()
			_, ok := f.get(c.ID)
			gone = !ok
			for _, b := range f.broken() {
				f.note("events", "BROKEN "+b)
			}
		}()
		if gone {
			f.note("events", "stopped "+c.ID)
			return 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	func() { defer f.lock()(); os.Remove(f.path("c", c.ID+".json")) }() // --rm
	f.note("events", "ended "+c.ID)
	return 0
}
