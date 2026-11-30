package applecontainer

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func TestRuleset(t *testing.T) {
	r, err := Ruleset([]Forwarder{
		{Host: "homeserver", IP: "192.168.128.2", Ports: []int{80}},
		{Host: "search.example.net", IP: "192.168.128.3", Ports: []int{443, 8443}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"policy drop; oif lo accept; ct state established,related accept;",
		"ip daddr 192.168.128.2 tcp dport 80 accept;",
		"ip daddr 192.168.128.3 tcp dport { 443, 8443 } accept;",
		`ip daddr 192.168.128.2 tcp dport 80 ct state new meta skuid != 0 limit rate 20/second burst 40 packets log prefix "island-allow " flags skuid; ip daddr 192.168.128.2 tcp dport 80 accept;`,
		// One line: nft needs "};" after each chain.
		"reject; };",
		"chain input { type filter hook input priority 0; policy drop; iif lo accept; ct state established,related accept; };",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("ruleset lacks %q:\n%s", want, r)
		}
	}
	if strings.Contains(r, "\n") {
		t.Error("ruleset must be one line")
	}
	// Nothing but the forwarders is allowed out: the only accepts are
	// loopback and replies, each way, and the two forwarder lines.
	if n := strings.Count(r, "accept;"); n != 6 {
		t.Errorf("want 6 accepts, got %d in %s", n, r)
	}
}

func TestRulesetNoRoutes(t *testing.T) {
	r, err := Ruleset(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r, "daddr") {
		t.Errorf("no routes should allow no addresses: %s", r)
	}
}

func TestRulesetRefusesBadInput(t *testing.T) {
	for _, f := range []Forwarder{
		{Host: "a", IP: "fd00::1", Ports: []int{80}},
		{Host: "a", IP: "1.2.3.4; accept", Ports: []int{80}},
		{Host: "a", IP: "1.2.3.4", Ports: []int{0}},
		{Host: "a", IP: "1.2.3.4"},
	} {
		if _, err := Ruleset([]Forwarder{f}); err == nil {
			t.Errorf("%+v: want an error", f)
		}
	}
}

func TestHostsEntries(t *testing.T) {
	got := HostsEntries([]Forwarder{{Host: "search.example.net", IP: "192.168.128.3"}, {Host: "homeserver", IP: "192.168.128.2"}})
	if want := "192.168.128.2 homeserver,192.168.128.3 search.example.net"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestDerivedDockerfile(t *testing.T) {
	df, err := derivedDockerfile("island-vm-base/demo:abc", imageConfig{User: "501:20", Entrypoint: []string{"docker-entrypoint.sh"}, WorkingDir: "/Users/alice"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"FROM island-vm-base/demo:abc\nUSER root\n",
		"apt-get install -y --no-install-recommends nftables util-linux",
		"test -x /usr/sbin/nft && test -x /usr/bin/setpriv",
		`ENV ISLAND_USER="501:20" ISLAND_WORKDIR="/Users/alice"`,
		`ENTRYPOINT ["/usr/local/sbin/island-init","docker-entrypoint.sh"]`,
		labelInit + `="` + initVersion() + `"`,
	} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile lacks %q:\n%s", want, df)
		}
	}
	df, err = derivedDockerfile("x", imageConfig{User: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(df, `ISLAND_WORKDIR="/"`) || !strings.Contains(df, `ENTRYPOINT ["/usr/local/sbin/island-init"]`) {
		t.Errorf("defaults wrong:\n%s", df)
	}
}

func TestDerivedDockerfileRefusesRoot(t *testing.T) {
	for _, u := range []string{"", "root", "0", "0:0", "root:root"} {
		if _, err := derivedDockerfile("x", imageConfig{User: u}); err == nil {
			t.Errorf("USER %q: want an error", u)
		}
	}
}

func TestBaseTag(t *testing.T) {
	s := &island.Island{Name: "demo"}
	if got := baseTag(s, "sha256:6b6cdc2711eb239f572196c88b7608a9"); got != "island-vm-base/demo:6b6cdc2711eb239f" {
		t.Error(got)
	}
}

// An island rendered for another Mac has its own derived and base names, so
// a builder's own island of the same name keeps its images.
func TestImageNamesCarryTheTarget(t *testing.T) {
	plain := &island.Island{Name: "demo"}
	if Image(plain) != "island-vm/demo" {
		t.Error(Image(plain))
	}
	tg := island.Target{OS: "darwin", Arch: "arm64", UID: 501, GID: 20, User: "you", Home: "/Users/you", Root: "/Users/you/.config/island"}
	other := &island.Island{Name: "demo", Target: &tg}
	key := "demo-" + tg.Identity("demo").Tag()
	if Image(other) != "island-vm/"+key {
		t.Error(Image(other))
	}
	if got := baseTag(other, "sha256:6b6cdc2711eb239f572196c88b7608a9"); got != "island-vm-base/"+key+":6b6cdc2711eb239f" {
		t.Error(got)
	}
}

func TestHasPrefix(t *testing.T) {
	if !hasPrefix([]string{"a", "b", "c"}, []string{"a", "b"}) {
		t.Error("a,b,c starts with a,b")
	}
	for _, c := range [][2][]string{{{"a", "x", "c"}, {"a", "b"}}, {{"a"}, {"a", "b"}}, {{"a"}, nil}} {
		if hasPrefix(c[0], c[1]) {
			t.Errorf("%v should not start with %v", c[0], c[1])
		}
	}
}

func TestVolume(t *testing.T) {
	if v, _ := volume("/a/b", "/c", true); v != "/a/b:/c:ro" {
		t.Error(v)
	}
	if v, _ := volume("/a/b", "/a/b", false); v != "/a/b:/a/b" {
		t.Error(v)
	}
	for _, p := range []string{"/a:b", "/a,b"} {
		if _, err := volume(p, "/c", false); err == nil {
			t.Errorf("%s: want an error", p)
		}
	}
}

func TestCPUs(t *testing.T) {
	for in, want := range map[string]string{"6": "6", "1.5": "2", "0.25": "1"} {
		if got, err := cpus(in); err != nil || got != want {
			t.Errorf("cpus(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "-1", "lots"} {
		if _, err := cpus(in); err == nil {
			t.Errorf("cpus(%q): want an error", in)
		}
	}
}

func TestFwdSpec(t *testing.T) {
	f := fwdSpec{Host: "h", Up: map[int]string{8443: "1.2.3.4:8443", 443: "1.2.3.4:443"}}
	if !slices.Equal(f.ports(), []int{443, 8443}) {
		t.Error(f.ports())
	}
	if got := f.label(); got != "443>1.2.3.4:443,8443>1.2.3.4:8443" {
		t.Error(got)
	}
	if got := f.command(); got != "socat -d -d -lu TCP-LISTEN:443,fork,reuseaddr TCP:1.2.3.4:443,connect-timeout=10 & socat -d -d -lu TCP-LISTEN:8443,fork,reuseaddr TCP:1.2.3.4:8443,connect-timeout=10 & wait" {
		t.Error(got)
	}
}

func TestSpecsGroupsByHost(t *testing.T) {
	s := &island.Island{Name: "x", Config: island.Config{Routes: []island.Route{
		{Host: "a.example", Port: 80, Upstream: "10.0.0.1"},
		{Host: "b.example", Port: 443, Upstream: "10.0.0.2"},
		{Host: "a.example", Port: 8080, Upstream: "10.0.0.1"},
	}}}
	fs, err := specs(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 || fs[0].Host != "a.example" || !slices.Equal(fs[0].ports(), []int{80, 8080}) || fs[1].Host != "b.example" {
		t.Errorf("%+v", fs)
	}
	if got := forwarderName(s, "A.Example"); got != "island-x-fwd-a-example" {
		t.Error(got)
	}
}

func testIsland(t *testing.T) *island.Island {
	t.Helper()
	return &island.Island{Name: "t", Dir: t.TempDir(), Config: island.Config{Isolation: "vm",
		Command: []string{"pi"}, Cwd: "rw", Memory: "8g", CPUs: "1.5",
		Env: map[string]string{"B": "2", "A": "1"},
	}}
}

func TestRunArgs(t *testing.T) {
	s := testIsland(t)
	cwd := filepath.Join(t.TempDir(), "proj")
	fwds := []Forwarder{{Host: "homeserver", IP: "192.168.128.2", Ports: []int{80}}}
	a, err := runArgs(s, "island-vm/t", fwds, []string{"pi", "-p"}, sessionOpts{name: "n", role: "session", cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(a, " ")
	for _, want := range []string{
		"run --rm --init --name n --label island=t --label island.role=session --label island.isolation=vm --label island.cwd=" + cwd + " --network island-t --no-dns",
		"--user 0:0 --cap-drop ALL --cap-add CAP_NET_ADMIN --cap-add CAP_SYS_ADMIN --cap-add CAP_SETUID --cap-add CAP_SETGID --cap-add CAP_SETPCAP --cap-add CAP_KILL -i ",
		"--memory 8g --cpus 2",
		"-e A=1 -e B=2 -e ISLAND_NFT=",
		"-e ISLAND_HOSTS=192.168.128.2 homeserver",
		"-v " + cwd + ":" + cwd + " -e ISLAND_CWD=" + cwd + " -w / island-vm/t pi -p",
	} {
		if !strings.Contains(j, want) {
			t.Errorf("args lack %q:\n%s", want, j)
		}
	}
	if slices.Contains(a, "-it") || strings.Contains(j, "ISLAND_LOG") {
		t.Errorf("unexpected flag in %s", j)
	}
	if !strings.Contains(j, `meta skuid != 0 limit rate 20/second burst 40 packets log prefix "island-block " flags skuid; meta l4proto tcp reject`) {
		t.Errorf("the ruleset must log before it rejects: %s", j)
	}
}

func TestRunArgsLog(t *testing.T) {
	s := testIsland(t)
	a, err := runArgs(s, "i", nil, []string{"x"}, sessionOpts{name: "n", role: "session", log: "/state/sessions/n.log"})
	if err != nil {
		t.Fatal(err)
	}
	if j := strings.Join(a, " "); !strings.Contains(j, "-v /state/sessions/n.log:"+LogMount+" -e ISLAND_LOG="+LogMount) {
		t.Errorf("no record file mount in %s", j)
	}
	s.Env["ISLAND_LOG"] = "/tmp/x"
	if _, err := runArgs(s, "i", nil, []string{"x"}, sessionOpts{name: "n", role: "session"}); err == nil {
		t.Error("env ISLAND_LOG: want an error")
	}
}

func TestRunArgsRefusesReservedEnv(t *testing.T) {
	s := testIsland(t)
	s.Env["ISLAND_NFT"] = "flush ruleset"
	if _, err := runArgs(s, "i", nil, []string{"x"}, sessionOpts{name: "n", role: "session"}); err == nil {
		t.Error("env ISLAND_NFT: want an error")
	}
	s = testIsland(t)
	s.PassEnv = []string{"ISLAND_HOSTS"}
	if _, err := runArgs(s, "i", nil, []string{"x"}, sessionOpts{name: "n", role: "session"}); err == nil {
		t.Error("passEnv ISLAND_HOSTS: want an error")
	}
}

func TestRunArgsRefusesHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if _, err := runArgs(testIsland(t), "i", nil, []string{"x"}, sessionOpts{name: "n", role: "session", cwd: home}); err == nil {
		t.Error("cwd = home: want an error")
	}
}

func TestParse(t *testing.T) {
	got := parse("K Linux 6.18.56\nU 501 0000000000000000 0000000000000000 1\nN homeserver ok 192.168.128.2\n" +
		"X /usr/sbin/nft flush ruleset|no Error: Operation not permitted\n" +
		"C homeserver/80 ok\nC 2606:4700:4700::1111/443 no Network is unreachable\n[6/6] Starting container\n")
	want := map[string]string{
		"K": "Linux 6.18.56", "U": "501 0000000000000000 0000000000000000 1", "N homeserver": "ok 192.168.128.2",
		"X /usr/sbin/nft flush ruleset": "no Error: Operation not permitted",
		"C homeserver/80":               "ok", "C 2606:4700:4700::1111/443": "no Network is unreachable",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
}

func TestUserResult(t *testing.T) {
	if r := userResult("501 0000000000000000 0000000000000000 1"); !r.ok {
		t.Error(r)
	}
	for _, v := range []string{
		"0 0000000000000000 0000000000000000 1",   // root
		"501 0000000000001000 0000000000000000 1", // CAP_NET_ADMIN effective
		"501 0000000000000000 00000000a80425fb 1", // bounding set kept
		"501 0000000000000000 0000000000000000 0", // no no-new-privs
		"",
	} {
		if r := userResult(v); r.ok {
			t.Errorf("%q should fail", v)
		}
	}
}

func TestKernelResult(t *testing.T) {
	if r := kernelResult("Linux 6.18.56-island-test"); !r.ok {
		t.Error(r)
	}
	for _, v := range []string{"", "Darwin 27.2.0"} {
		if r := kernelResult(v); r.ok {
			t.Errorf("%q should fail", v)
		}
	}
}

// The scripts are only run inside a VM; at least make sure they parse.
func TestScriptsParse(t *testing.T) {
	for _, c := range []struct{ sh, src string }{{"sh", islandInit}, {"bash", probeScript}} {
		if _, err := exec.LookPath(c.sh); err != nil {
			t.Skip(c.sh + " not found")
		}
		cmd := exec.Command(c.sh, "-n")
		cmd.Stdin = strings.NewReader(c.src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s -n: %v\n%s", c.sh, err, out)
		}
	}
}

func TestErrMsg(t *testing.T) {
	got := errMsg("[0/6] [0s]\n[5/6] Unpacking init image [0s]\nError: minimum memory amount allowed is 200 MiB\n", nil)
	if got != "minimum memory amount allowed is 200 MiB" {
		t.Error(got)
	}
}

func TestLoggerResult(t *testing.T) {
	if r := loggerResult("16/0000000000000000 no island-check: line 10: kill: (16) - Operation not permitted"); !r.ok {
		t.Error(r)
	}
	for _, v := range []string{"none", "16 ok", "16/0 no kill: No such process", ""} {
		if r := loggerResult(v); r.ok {
			t.Errorf("%q should fail", v)
		}
	}
}

func TestShareResult(t *testing.T) {
	if r := shareResult("0 root 0"); !r.ok {
		t.Error(r)
	}
	for _, v := range []string{"1 alice 120", "0 alice 0", "0 root 120", ""} {
		if r := shareResult(v); r.ok {
			t.Errorf("%q should fail", v)
		}
	}
}

func TestRecordResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.log")
	os.WriteFile(p, []byte("start 2026-11-15T03:11:17.1Z s 192.168.129.4\n"+
		"block 2026-11-15T03:11:18.2Z island-block IN= OUT=eth0 SRC=192.168.129.4 DST=1.1.1.1 PROTO=TCP SPT=1 DPT=443 UID=501\n"), 0o600)
	if r := recordResult(p, "s"); !r.ok {
		t.Error(r)
	}
	if r := recordResult(p, "other"); r.ok {
		t.Error("another session's record should fail")
	}
	os.WriteFile(p, []byte("start 2026-11-15T03:11:17.1Z s 192.168.129.4\n"), 0o600)
	if r := recordResult(p, "s"); r.ok {
		t.Error("no blocked attempt should fail")
	}
}

func TestSpecsRefusesHTTPRoutes(t *testing.T) {
	s := &island.Island{Name: "x", Config: island.Config{Routes: []island.Route{
		{Host: "a.example", Port: 80, Upstream: "10.0.0.1"},
		{Host: "api.example", Port: 443, Upstream: "10.0.0.2", Type: island.RouteHTTP,
			Inject: &island.Inject{Header: "x-api-key", Env: "K"}},
	}}}
	// up, run, args and check all start from specs: none may pass the
	// route through without its header.
	if _, err := specs(s); err == nil || !strings.Contains(err.Error(), "apple-container") {
		t.Errorf("got %v", err)
	}
}
