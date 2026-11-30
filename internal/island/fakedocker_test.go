package island

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"text/template"
	"time"
)

// A fake docker for the forwarder lifetime tests (ADR 0013). The test
// binary is the fake: a symlink named docker on PATH points at it, and
// TestMain runs fakeDocker when it is started under that name. Containers
// are JSON files in $FAKEDOCKER/c, every invocation is logged to
// $FAKEDOCKER/log, and --format is evaluated with text/template over
// fields shaped like docker's, so the product's own format strings run
// unchanged. The same binary also runs the detached refresher
// (RefreshCommand) and the test helpers, so the product's own process
// structure, fds and flocks are what is tested.

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "docker" {
		os.Exit(fakeDocker(os.Args[1:]))
	}
	if d, err := time.ParseDuration(os.Getenv("ISLAND_TEST_POLL")); err == nil {
		refreshPoll = d
	}
	if len(os.Args) > 1 && os.Args[1] == RefreshCommand {
		if err := RefreshMain(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if mode := os.Getenv("ISLAND_TEST_HELPER"); mode != "" {
		os.Exit(testHelper(mode))
	}
	// Built-in names must mean the built-ins here, whatever templates the
	// machine running the tests keeps in ~/.config/island-templates.
	os.Setenv("ISLAND_TEMPLATES", filepath.Join(os.TempDir(), fmt.Sprintf("island-test-no-templates-%d", os.Getpid())))
	os.Exit(m.Run())
}

type fakeContainer struct {
	Name, Role, State, Restart string
	Labels                     map[string]string
	Created                    time.Time
}

func fakeDir() string { return os.Getenv("FAKEDOCKER") }

func fakeLog(format string, a ...any) {
	f, err := os.OpenFile(filepath.Join(fakeDir(), "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%d %d %s\n", time.Now().UnixNano(), os.Getpid(), fmt.Sprintf(format, a...))
	f.Close()
}

func fakePath(name string) string { return filepath.Join(fakeDir(), "c", name+".json") }

func fakeGet(name string) (*fakeContainer, bool) {
	b, err := os.ReadFile(fakePath(name))
	if err != nil {
		return nil, false
	}
	var c fakeContainer
	if json.Unmarshal(b, &c) != nil {
		return nil, false
	}
	return &c, true
}

func fakePut(c *fakeContainer) {
	os.MkdirAll(filepath.Join(fakeDir(), "c"), 0o700)
	b, _ := json.Marshal(c)
	tmp := fakePath(c.Name) + fmt.Sprintf(".%d.tmp", os.Getpid())
	os.WriteFile(tmp, b, 0o600)
	os.Rename(tmp, fakePath(c.Name))
}

func fakeAll() []*fakeContainer {
	ps, _ := filepath.Glob(filepath.Join(fakeDir(), "c", "*.json"))
	sort.Strings(ps)
	var out []*fakeContainer
	for _, p := range ps {
		if c, ok := fakeGet(strings.TrimSuffix(filepath.Base(p), ".json")); ok {
			out = append(out, c)
		}
	}
	return out
}

func fakeForwarders() []string {
	var n []string
	for _, c := range fakeAll() {
		if c.Labels["island.role"] == "forwarder" {
			n = append(n, c.Name)
		}
	}
	return n
}

// psRow and inspectRow are what --format sees.
type psRow struct {
	Names, State, Status, CreatedAt string
	labels                          map[string]string
}

func (r psRow) Label(k string) string { return r.labels[k] }

type inspectRow struct {
	Id, Name, Created string
	Config            struct{ Labels map[string]string }
	State             struct {
		Running           bool
		Status, StartedAt string
	}
	HostConfig struct {
		RestartPolicy struct{ Name string }
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
}

func render(format string, data any) (string, error) {
	t, err := template.New("f").Parse(format)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

func fail(msg string) int {
	fmt.Fprintln(os.Stderr, msg)
	return 1
}

// takeFails consumes one injected failure for name, if any are left.
func takeFails(name string) bool {
	p := filepath.Join(fakeDir(), "fail-inspect", name)
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if n <= 0 {
		return false
	}
	os.WriteFile(p, []byte(strconv.Itoa(n-1)), 0o600)
	return true
}

func fakeDocker(args []string) int {
	fakeLog("docker %s", strings.Join(args, " "))
	if len(args) == 0 {
		return 1
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "image":
		ref := rest[len(rest)-1]
		if strings.HasPrefix(ref, "island-sidecar") {
			return fail("Error: No such image: " + ref)
		}
		return 0
	case "build":
		return fail("fake: no builds")
	case "network", "pull", "tag", "exec":
		return 0
	case "logs":
		if _, ok := fakeGet(rest[len(rest)-1]); !ok {
			return fail("Error: No such container: " + rest[len(rest)-1])
		}
		return 0
	case "update":
		c, ok := fakeGet(rest[len(rest)-1])
		if !ok {
			return fail("Error: No such container")
		}
		for i := 0; i+1 < len(rest); i++ {
			if rest[i] == "--restart" {
				c.Restart = rest[i+1]
			}
		}
		fakePut(c)
		fakeLog("UPDATED %s restart=%s", c.Name, c.Restart)
		return 0
	case "rm":
		for _, n := range rest {
			if !strings.HasPrefix(n, "-") {
				os.Remove(fakePath(n))
				fakeLog("REMOVED %s", n)
			}
		}
		return 0
	case "stop":
		n := rest[len(rest)-1]
		if c, ok := fakeGet(n); ok {
			c.State = "stopping"
			fakePut(c)
		}
		return 0
	case "wait":
		n := rest[len(rest)-1]
		for {
			c, ok := fakeGet(n)
			if !ok || c.State == "exited" {
				fmt.Println("0")
				return 0
			}
			time.Sleep(50 * time.Millisecond)
		}
	case "ps":
		return fakePs(rest)
	case "inspect":
		return fakeInspect(rest)
	case "run", "create":
		return fakeRun(cmd, rest)
	}
	return 0
}

func fakePs(args []string) int {
	all, format := false, "{{.Names}}"
	var filters [][2]string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-a":
			all = true
		case "--filter":
			i++
			k, v, _ := strings.Cut(strings.TrimPrefix(args[i], "label="), "=")
			filters = append(filters, [2]string{k, v})
		case "--format":
			i++
			format = args[i]
		}
	}
	for _, c := range fakeAll() {
		if !all && c.State != "running" {
			continue
		}
		match := true
		for _, f := range filters {
			v, ok := c.Labels[f[0]]
			match = match && ok && (f[1] == "" || v == f[1])
		}
		if !match {
			continue
		}
		out, err := render(format, psRow{Names: c.Name, State: c.State, Status: c.State,
			CreatedAt: c.Created.Format("2006-01-02 15:04:05 -0700 MST"), labels: c.Labels})
		if err != nil {
			return fail(err.Error())
		}
		fmt.Println(out)
	}
	return 0
}

func fakeInspect(args []string) int {
	format := ""
	var names []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--format" {
			i++
			format = args[i]
			continue
		}
		names = append(names, args[i])
	}
	name := names[len(names)-1]
	if takeFails(name) {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
	}
	c, ok := fakeGet(name)
	if !ok {
		return fail("Error: No such object: " + name)
	}
	var r inspectRow
	r.Id, r.Name, r.Created = "id-"+c.Name, "/"+c.Name, c.Created.UTC().Format(time.RFC3339Nano)
	r.Config.Labels = c.Labels
	r.State.Running, r.State.Status = c.State == "running", c.State
	r.State.StartedAt = c.Created.UTC().Format(time.RFC3339Nano)
	r.HostConfig.RestartPolicy.Name = c.Restart
	r.NetworkSettings.Networks = map[string]struct{ IPAddress string }{"n": {"172.30.0.9"}}
	if format == "" {
		b, _ := json.Marshal([]inspectRow{r})
		fmt.Println(string(b))
		return 0
	}
	out, err := render(format, r)
	if err != nil {
		return fail(err.Error())
	}
	fmt.Println(out)
	return 0
}

// fakeRun is run and create. A detached run (forwarders, sidecars) is
// running at once. A foreground run with a name is a session: the client
// spends $FAKE_CREATE_DELAY before the daemon has the container, which
// then runs $FAKE_SESSION_SECS or until stopped, and is removed (--rm).
// It logs whether a forwarder existed when the session started and ended.
func fakeRun(cmd string, args []string) int {
	c := &fakeContainer{Labels: map[string]string{}, Restart: "no", Created: time.Now()}
	detach := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "-d":
			detach = true
		case "--name":
			i++
			c.Name = args[i]
		case "--label":
			i++
			k, v, _ := strings.Cut(args[i], "=")
			c.Labels[k] = v
		case "--restart":
			i++
			c.Restart = args[i]
		}
	}
	c.Role = c.Labels["island.role"]
	if cmd == "create" {
		c.State = "created"
		fakePut(c)
		return 0
	}
	if detach {
		c.State = "running"
		fakePut(c)
		if c.Role == "forwarder" {
			// Who holds a use while up makes a forwarder.
			held := []string{}
			if dir := os.Getenv("FAKE_USES_DIR"); dir != "" {
				es, _ := os.ReadDir(dir)
				for _, e := range es {
					if ok, _ := probeUse(filepath.Join(dir, e.Name()), false); ok {
						held = append(held, e.Name())
					}
				}
			}
			fakeLog("FWD-CREATED %s uses=%s", c.Name, strings.Join(held, ","))
		}
		fmt.Println("id-" + c.Name)
		return 0
	}
	if c.Name == "" {
		return 0 // a probe
	}
	fakeLog("RUN-START %s", c.Name)
	if d, err := time.ParseDuration(os.Getenv("FAKE_CREATE_DELAY")); err == nil {
		time.Sleep(d)
	}
	c.State = "running"
	fakePut(c)
	fakeLog("SESSION-RUNNING %s fwd-present=%d", c.Name, len(fakeForwarders()))
	d, err := time.ParseDuration(os.Getenv("FAKE_SESSION_SECS"))
	if err != nil {
		d = 2 * time.Second
	}
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cur, ok := fakeGet(c.Name); !ok || cur.State == "stopping" {
			break
		}
	}
	fakeLog("SESSION-END %s fwd-present=%d", c.Name, len(fakeForwarders()))
	os.Remove(fakePath(c.Name))
	return 0
}

// testHelper is a starter in another process, for what needs a real
// process boundary: Exec (which exits), kill -9, flocks held elsewhere.
func testHelper(mode string) int {
	s, err := LoadWith(os.Getenv("ISLAND_TEST_DIR"), LoadOptions{Isolation: "container"})
	if err != nil {
		fmt.Println("load:", err)
		return 1
	}
	switch mode {
	case "exec":
		err := s.Exec([]string{"true"})
		fmt.Println("exec returned:", err)
		return 1
	case "claim":
		c, err := s.ClaimForwarders(os.Getenv("ISLAND_TEST_ID"))
		if err != nil {
			fmt.Println("claim:", err)
			return 1
		}
		_ = c
		fmt.Println("claimed")
		time.Sleep(time.Hour)
	case "up":
		if err := s.Up(); err != nil {
			fmt.Println("up:", err)
			return 1
		}
		return 0
	case "check":
		id := checkName(s)
		err := s.holdingForwarders(id, func() error {
			dir, _ := s.useDir()
			uses, _ := liveUses(dir)
			fmt.Printf("probing uses=%s fwds=%d\n", strings.Join(uses, ","), len(fakeForwarders()))
			return nil
		})
		fmt.Println("check returned:", err)
		return 0
	}
	return 2
}

// fakeWorld is one test's docker, state dir and island definition.
type fakeWorld struct {
	t                *testing.T
	dir, state, home string
	proj             string
	sb               *Island
	env              []string
}

func newFakeWorld(t *testing.T) *fakeWorld {
	t.Helper()
	root := t.TempDir()
	w := &fakeWorld{t: t, dir: filepath.Join(root, "docker"), state: filepath.Join(root, "state"), home: filepath.Join(root, "home")}
	bin := filepath.Join(root, "bin")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{bin, w.dir, filepath.Join(w.home, "t"), filepath.Join(root, "proj"), filepath.Join(root, "dockercfg")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(exe, filepath.Join(bin, "docker")); err != nil {
		t.Fatal(err)
	}
	def := `{"command": ["bash"], "routes": [{"host": "model", "port": 80, "upstream": "203.0.113.7:80"}]}`
	if err := os.WriteFile(filepath.Join(w.home, "t", ConfigFile), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	w.env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAKEDOCKER=" + w.dir, "XDG_STATE_HOME=" + w.state,
		"ISLAND_HOME=" + w.home, "DOCKER_CONFIG=" + filepath.Join(root, "dockercfg"), "DOCKER_HOST=",
		"ISLAND_TEST_DIR=" + filepath.Join(w.home, "t")}
	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	w.sb, err = LoadWith(filepath.Join(w.home, "t"), LoadOptions{Isolation: "container"})
	if err != nil {
		t.Fatal(err)
	}
	uses, _ := w.sb.useDir()
	t.Setenv("FAKE_USES_DIR", uses)
	w.env = append(w.env, "FAKE_USES_DIR="+uses)
	w.proj = filepath.Join(root, "proj")
	return w
}

func (w *fakeWorld) uses() string { d, _ := w.sb.useDir(); return d }

// helper starts this binary as a helper in mode, with extra env.
func (w *fakeWorld) helper(mode string, env ...string) (*exec.Cmd, *lineWaiter) {
	w.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Dir = w.proj
	cmd.Env = append(append(append(os.Environ(), w.env...), "ISLAND_TEST_HELPER="+mode), env...)
	out, _ := cmd.StdoutPipe()
	// Not the test's own stderr: the helper's detached refresher inherits
	// it and can outlive the test, and go test would wait for it.
	errf, err := os.Create(filepath.Join(w.dir, "helper-"+mode+".stderr"))
	if err != nil {
		w.t.Fatal(err)
	}
	cmd.Stderr = errf
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	errf.Close()
	w.t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if w.t.Failed() {
			b, _ := os.ReadFile(errf.Name())
			w.t.Logf("helper %s stderr:\n%s", mode, b)
		}
	})
	return cmd, &lineWaiter{t: w.t, sc: bufio.NewScanner(out)}
}

type lineWaiter struct {
	t     *testing.T
	sc    *bufio.Scanner
	lines []string
}

// next waits for a line starting with prefix and returns it.
func (l *lineWaiter) next(prefix string) string {
	l.t.Helper()
	for l.sc.Scan() {
		line := strings.TrimSpace(l.sc.Text())
		l.lines = append(l.lines, line)
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	l.t.Fatalf("helper never said %q; said %q", prefix, l.lines)
	return ""
}

// logLines are the fake's log lines that contain sub.
func (w *fakeWorld) logLines(sub string) []string {
	b, _ := os.ReadFile(filepath.Join(w.dir, "log"))
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return out
}

// waitLog waits up to d for a log line containing sub.
func (w *fakeWorld) waitLog(sub string, d time.Duration) string {
	w.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if l := w.logLines(sub); len(l) > 0 {
			return l[0]
		}
	}
	w.t.Fatalf("the fake never logged %q", sub)
	return ""
}

// waitFwds waits up to d for the number of forwarders to be n.
func (w *fakeWorld) waitFwds(n int, d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if len(fakeForwarders()) == n {
			return true
		}
	}
	return len(fakeForwarders()) == n
}

// put makes a container in the fake directly.
func (w *fakeWorld) put(name, role, state string, created time.Time, labels map[string]string) {
	l := map[string]string{"island": "t", "island.role": role}
	for k, v := range labels {
		l[k] = v
	}
	fakePut(&fakeContainer{Name: name, Role: role, State: state, Restart: "no", Labels: l, Created: created})
}

// deadPid is the pid of a process that has exited.
func deadPid(t *testing.T) int {
	c := exec.Command("true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// refresher starts the real refresher for session, watching pid.
func (w *fakeWorld) refresher(pid int, session string, poll string) *exec.Cmd {
	w.t.Helper()
	cmd := exec.Command(os.Args[0], RefreshCommand, w.sb.Dir, "container", strconv.Itoa(pid), session)
	cmd.Env = append(append(os.Environ(), w.env...), "ISLAND_TEST_POLL="+poll)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

func killed(cmd *exec.Cmd) {
	cmd.Process.Signal(syscall.SIGKILL)
	cmd.Wait()
}
