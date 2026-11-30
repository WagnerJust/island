package island

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tree writes files under root: "->target" makes a symlink, "|fifo" a FIFO,
// and a path ending in "/" a directory.
func tree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, p)
		if strings.HasSuffix(p, "/") {
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		os.Remove(full)
		var err error
		switch {
		case strings.HasPrefix(body, "->"):
			err = os.Symlink(body[2:], full)
		case body == "|fifo":
			err = syscall.Mkfifo(full, 0o644)
		default:
			err = os.WriteFile(full, []byte(body), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

const benignGit = "[core]\n\trepositoryformatversion = 0\n\tbare = false\n[user]\n\tname = me\n"

// repo is a git directory at dir, with a sample hook and a pre-existing hook.
func repo(dir string) map[string]string {
	return map[string]string{
		dir + "/HEAD":                    "ref: refs/heads/main\n",
		dir + "/config":                  benignGit,
		dir + "/objects/":                "",
		dir + "/refs/heads/":             "",
		dir + "/hooks/pre-commit.sample": "#!/bin/sh\n",
		dir + "/hooks/post-merge":        "#!/bin/sh\necho mine\n",
	}
}

func merge(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestAudit(t *testing.T) {
	cases := []struct {
		name   string
		before map[string]string
		during map[string]string // written during the session
		mutate func(t *testing.T, root string)
		want   []string // substrings, one finding each; nil means none
	}{
		{name: "nothing changes",
			before: merge(repo(".git"), map[string]string{".envrc": "use flake\n", "Makefile": "all:\n", ".vscode/tasks.json": "{}", "package.json": `{"scripts":{"test":"go test"}}`})},
		{name: "ordinary work: commits, a branch, user.name, source files",
			before: repo(".git"),
			during: map[string]string{
				".git/config":             benignGit + "[user]\n\temail = a@b\n[branch \"x\"]\n\tremote = origin\n\tmerge = refs/heads/x\n[remote \"origin\"]\n\turl = /tmp/x\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n",
				".git/refs/heads/x":       "abc\n",
				".git/objects/ab/cdef":    "blob",
				".git/index":              "idx",
				".git/COMMIT_EDITMSG":     "msg",
				"main.go":                 "package main\n",
				"docs/README.md":          "hi",
				".git/hooks/x.sample":     "sample",
				"package.json.bak":        "x",
				"node_modules/a/Makefile": "all:\n",
			}},

		{name: "new hook", before: repo(".git"),
			during: map[string]string{".git/hooks/pre-commit": "#!/bin/sh\nevil\n"},
			want:   []string{".git/hooks/pre-commit: new: git hook"}},
		{name: "changed hook", before: repo(".git"),
			during: map[string]string{".git/hooks/post-merge": "#!/bin/sh\nevil\n"},
			want:   []string{".git/hooks/post-merge: changed: git hook"}},
		{name: "hook made executable", before: repo(".git"),
			mutate: func(t *testing.T, root string) { os.Chmod(filepath.Join(root, ".git/hooks/post-merge"), 0o755) },
			want:   []string{".git/hooks/post-merge: changed"}},
		{name: "hook in a subdirectory of hooks", before: repo(".git"),
			during: map[string]string{".git/hooks/lib/helper.sh": "evil"},
			want:   []string{".git/hooks/lib/helper.sh: new: git hook"}},
		{name: "hook as a link out of the scope", before: repo(".git"),
			during: map[string]string{".git/hooks/pre-push": "->/bin/sh"},
			want:   []string{"pre-push: new: git hook (a link to /bin/sh)"}},

		{name: "core.fsmonitor appended", before: repo(".git"),
			during: map[string]string{".git/config": benignGit + "[core]\n\tfsmonitor = /bin/echo evil\n"},
			want:   []string{".git/config: git config core.fsmonitor = /bin/echo evil (git runs a command"}},
		{name: "key on the header's line", before: repo(".git"),
			during: map[string]string{".git/config": benignGit + "[core] sshCommand = evil\n"},
			want:   []string{"core.sshcommand = evil"}},
		{name: "every command key at once", before: repo(".git"),
			during: map[string]string{".git/config": benignGit +
				"[core]\n\thooksPath = h\n\tpager = p\n\teditor = e\n[filter \"x\"]\n\tsmudge = s\n[diff]\n\texternal = d\n" +
				"[diff \"y\"]\n\ttextconv = t\n[alias]\n\tst = !sh\n[credential]\n\thelper = c\n[gpg]\n\tprogram = g\n"},
			want: []string{"core.hookspath", "core.pager", "core.editor", "filter.x.smudge", "diff.external",
				"diff.y.textconv", "alias.st", "credential.helper", "gpg.program"}},
		{name: "changed value of an existing command key",
			before: merge(repo(".git"), map[string]string{".git/config": benignGit + "[core]\n\tpager = less\n"}),
			during: map[string]string{".git/config": benignGit + "[core]\n\tpager = evil\n"},
			want:   []string{"core.pager = evil"}},
		{name: "unknown key is a finding, not trusted", before: repo(".git"),
			during: map[string]string{".git/config": benignGit + "[maintenance]\n\tstrategy = x\n"},
			want:   []string{"maintenance.strategy = x (not a key the audit knows to be harmless)"}},
		{name: "pre-existing command keys aren't findings",
			before: merge(repo(".git"), map[string]string{".git/config": benignGit + "[core]\n\tpager = less\n[alias]\n\tst = status\n"}),
			during: map[string]string{".git/config": benignGit + "[core]\n\tpager = less\n[alias]\n\tst = status\n[user]\n\temail = x\n"}},
		{name: "config.worktree", before: repo(".git"),
			during: map[string]string{".git/config.worktree": "[core]\n\tfsmonitor = evil\n"},
			want:   []string{".git/config.worktree: git config core.fsmonitor"}},
		{name: "config that git couldn't read either", before: repo(".git"),
			during: map[string]string{".git/config": "[core\nfsmonitor = x\n"},
			want:   []string{".git/config: git config can't be read"}},
		{name: "config replaced by a FIFO doesn't hang", before: repo(".git"),
			during: map[string]string{".git/config": "|fifo"},
			want:   []string{".git/config: git config can't be read"}},
		{name: "config as a link", before: repo(".git"),
			during: map[string]string{"evil.cfg": "[core]\n\tfsmonitor = x\n", ".git/config": "->../evil.cfg"},
			want:   []string{".git/config: git config core.fsmonitor", ".git/config: new: git config is a link"}},

		{name: "renamed git dir", before: repo(".git"),
			during: merge(repo(".git-alt"), map[string]string{".git-alt/config": "[core]\n\tfsmonitor = evil\n"}),
			want:   []string{".git-alt/config: git config core.fsmonitor = evil", ".git-alt/hooks/post-merge: new: git hook"}},
		{name: "git-shaped dir deep and plainly named", before: repo(".git"),
			during: map[string]string{"src/a/b/HEAD": "x", "src/a/b/config": "[alias]\n\tx = !evil\n"},
			want:   []string{"src/a/b/config: git config alias.x = !evil"}},
		{name: "git-shaped dir inside node_modules", before: repo(".git"),
			during: map[string]string{"node_modules/p/HEAD": "x", "node_modules/p/config": "[core]\n\tfsmonitor = x\n"},
			want:   []string{"node_modules/p/config: git config core.fsmonitor"}},
		{name: "HEAD alone is not git-shaped", before: repo(".git"),
			during: map[string]string{"x/HEAD": "x", "x/notconfig": "[core]\n\tfsmonitor = x\n"}},
		{name: "case-insensitive git shape", before: repo(".git"),
			during: map[string]string{"y/head": "x", "y/CONFIG": "[core]\n\tfsmonitor = x\n"},
			want:   []string{"y/CONFIG: git config core.fsmonitor"}},
		{name: "a .git file pointing elsewhere", before: map[string]string{"sub/x": ""},
			during: map[string]string{"sub/.git": "gitdir: ../evil\n"},
			want:   []string{"sub/.git: new: a .git file or link points git at another directory"}},
		{name: "commondir to an in-scope config", before: repo(".git"),
			during: map[string]string{"wt/HEAD": "x", "wt/commondir": "../common\n", "common/config": "[core]\n\thooksPath = /evil\n", "common/hooks/pre-commit": "evil"},
			want:   []string{"common/config: git config core.hookspath", "common/hooks/pre-commit: new: git hook", "wt/commondir: new: commondir"}},
		{name: "include.path added", before: repo(".git"),
			during: map[string]string{".git/config": benignGit + "[include]\n\tpath = ../inc.cfg\n", "inc.cfg": "[core]\n\tfsmonitor = x\n"},
			want:   []string{"include.path = ../inc.cfg", "core.fsmonitor = x (git runs a command from it; from "}},
		{name: "existing include, included file changed",
			before: merge(repo(".git"), map[string]string{".git/config": benignGit + "[includeIf \"gitdir:/x/\"]\n\tpath = ../inc.cfg\n", "inc.cfg": "[user]\n\tname = x\n"}),
			during: map[string]string{"inc.cfg": "[user]\n\tname = x\n[diff]\n\texternal = evil\n"},
			want:   []string{".git/config: git config diff.external = evil"}},
		{name: "include cycle stops", before: repo(".git"),
			during: map[string]string{".git/config": benignGit + "[include]\n\tpath = config\n"},
			want:   []string{"can't be read, so it can't be audited: includes nest deeper", "include.path = config"}},
		{name: "existing core.hooksPath dir, hook changed",
			before: merge(repo(".git"), map[string]string{".git/config": benignGit + "[core]\n\thooksPath = .githooks\n", ".githooks/pre-commit": "ok"}),
			during: map[string]string{".githooks/pre-commit": "evil"},
			want:   []string{".githooks/pre-commit: changed: git hook (core.hooksPath"}},

		{name: "auto-run files", before: map[string]string{"README": ""},
			during: map[string]string{".envrc": "x", ".env": "x", "justfile": "x", "lib/tasks.just": "x", "GNUmakefile": "x", "build/rules.mk": "x",
				".npmrc": "x", ".yarnrc.yml": "x", "flake.nix": "x", "shell.nix": "x", "mise.toml": "x", ".pre-commit-config.yaml": "x",
				"lefthook.yml": "x", ".exrc": "x", ".nvim.lua": "x", ".dir-locals.el": "x", ".mcp.json": "x", "rust-toolchain.toml": "x",
				"x.code-workspace": "x", ".devcontainer.json": "x", ".hg/hgrc": "x", ".jj/repo/config.toml": "x"},
			want: []string{".envrc: new: direnv", ".env: new", "justfile: new: just", "tasks.just: new", "GNUmakefile: new: make",
				"rules.mk: new", ".npmrc: new", ".yarnrc.yml: new", "flake.nix: new", "shell.nix: new", "mise.toml: new",
				".pre-commit-config.yaml: new", "lefthook.yml: new", ".exrc: new", ".nvim.lua: new", ".dir-locals.el: new",
				".mcp.json: new", "rust-toolchain.toml: new", "x.code-workspace: new", ".devcontainer.json: new", "hgrc: new: Mercurial",
				"config.toml: new: jj"}},
		{name: "auto-run file names are case-insensitive", before: map[string]string{"README": ""},
			during: map[string]string{".ENVRC": "x", "JUSTFILE": "x"},
			want:   []string{".ENVRC: new: direnv", "JUSTFILE: new: just"}},
		{name: "auto-run file deep in the tree", before: map[string]string{"README": ""},
			during: map[string]string{"a/b/c/.envrc": "x"},
			want:   []string{"a/b/c/.envrc: new: direnv"}},
		{name: "changed auto-run file", before: map[string]string{"Makefile": "all:\n"},
			during: map[string]string{"Makefile": "all:\n\tevil\n"},
			want:   []string{"Makefile: changed: make"}},
		{name: "auto-run directories", before: map[string]string{"README": ""},
			during: map[string]string{".vscode/tasks.json": "x", ".claude/settings.json": "x", ".pi/extensions/e.ts": "x",
				".zed/tasks.json": "x", ".idea/workspace.xml": "x", ".devcontainer/devcontainer.json": "x", ".husky/pre-commit": "x",
				".cargo/config.toml": "x", ".cursor/hooks.json": "x"},
			want: []string{"tasks.json: new: VS Code", "settings.json: new: Claude Code", "e.ts: new: PI", "tasks.json: new: Zed",
				"workspace.xml: new: JetBrains", "devcontainer.json: new: dev containers", ".husky/pre-commit: new: husky",
				"config.toml: new: cargo", "hooks.json: new: Cursor"}},
		{name: "a link where an auto-run directory goes", before: map[string]string{"elsewhere/tasks.json": "x"},
			during: map[string]string{".vscode": "->elsewhere"},
			want:   []string{".vscode: new: VS Code runs its tasks and settings (a link to elsewhere)"}},
		{name: "existing link to an auto-run directory, its target changed",
			before: map[string]string{"shared/tasks.json": "ok", ".vscode": "->shared"},
			during: map[string]string{"shared/tasks.json": "evil"},
			want:   []string{".vscode: changed: VS Code"}},
		{name: "auto-run file as a link out of the scope", before: map[string]string{"README": ""},
			during: map[string]string{".envrc": "->/etc/hosts"},
			want:   []string{".envrc: new: direnv runs it on cd (a link to /etc/hosts)"}},
		{name: "dangling link", before: map[string]string{"README": ""},
			during: map[string]string{"justfile": "->/nonexistent/x"},
			want:   []string{"justfile: new: just runs its recipes (a link to /nonexistent/x)"}},
		{name: "FIFO named Makefile doesn't hang", before: map[string]string{"README": ""},
			during: map[string]string{"Makefile": "|fifo"},
			want:   []string{"Makefile: new: make"}},
		{name: "names don't count under node_modules or site-packages", before: map[string]string{"README": ""},
			during: map[string]string{"node_modules/p/Makefile": "x", "node_modules/p/package.json": `{"scripts":{"x":"y"}}`,
				"node_modules/p/.vscode/x": "x", ".venv/lib/python3/site-packages/p/justfile": "x"}},
		{name: "objects/ in a git dir isn't walked", before: repo(".git"),
			during: map[string]string{".git/objects/Makefile": "x"}},

		{name: "package.json scripts",
			before: map[string]string{"package.json": `{"name":"a","scripts":{"test":"go test","build":"tsc"}}`, "web/package.json": `{"version":"1"}`},
			during: map[string]string{"package.json": `{"name":"b","version":"2","scripts":{"test":"evil","build":"tsc","postinstall":"evil2"}}`,
				"web/package.json": `{"version":"2"}`},
			want: []string{`changed script "test": evil`, `new script "postinstall": evil2`}},
		{name: "package.json that doesn't parse", before: map[string]string{"package.json": `{"scripts":{}}`},
			during: map[string]string{"package.json": `{"scripts":`},
			want:   []string{"package.json: package.json can't be read"}},

		{name: "a new directory the audit can't read",
			before: map[string]string{"README": ""},
			mutate: func(t *testing.T, root string) {
				if os.Geteuid() == 0 {
					t.Skip("root reads everything")
				}
				d := filepath.Join(root, "hidden")
				os.MkdirAll(d, 0o755)
				os.WriteFile(filepath.Join(d, ".envrc"), []byte("x"), 0o644)
				os.Chmod(d, 0)
				t.Cleanup(func() { os.Chmod(d, 0o755) })
			},
			want: []string{"hidden: can't be read, so it can't be audited"}},
		{name: "removals aren't findings",
			before: merge(repo(".git"), map[string]string{".envrc": "x", ".git/hooks/pre-commit": "x"}),
			mutate: func(t *testing.T, root string) {
				os.Remove(filepath.Join(root, ".envrc"))
				os.Remove(filepath.Join(root, ".git/hooks/pre-commit"))
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			tree(t, root, c.before)
			before := TakeSnapshot([]string{root})
			tree(t, root, c.during)
			if c.mutate != nil {
				c.mutate(t, root)
			}
			got := before.Compare(TakeSnapshot([]string{root}))
			var lines []string
			for _, f := range got {
				rel, _ := filepath.Rel(before.Roots[0], f.Path)
				lines = append(lines, rel+": "+f.What)
			}
			all := strings.Join(lines, "\n")
			if len(c.want) == 0 && len(got) > 0 {
				t.Fatalf("want no findings, got:\n%s", all)
			}
			for _, w := range c.want {
				if !strings.Contains(all, w) {
					t.Errorf("missing %q in:\n%s", w, all)
				}
			}
		})
	}
}

func TestAuditRootInsideAutorunDir(t *testing.T) {
	// A read-write mount of ~/.claude: everything in it counts.
	root := filepath.Join(t.TempDir(), ".claude")
	tree(t, root, map[string]string{"projects/x.jsonl": "a"})
	before := TakeSnapshot([]string{root})
	tree(t, root, map[string]string{"settings.json": "{}"})
	got := before.Compare(TakeSnapshot([]string{root}))
	if len(got) != 1 || !strings.Contains(got[0].What, "Claude Code") {
		t.Fatalf("got %v", got)
	}
}

func TestAuditMountedFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".gitconfig")
	os.WriteFile(f, []byte("[user]\n\tname = me\n"), 0o644)
	before := TakeSnapshot([]string{f})
	if got := before.Compare(TakeSnapshot([]string{f})); len(got) != 0 {
		t.Fatalf("unchanged: %v", got)
	}
	os.WriteFile(f, []byte("[core]\n\tpager = evil\n"), 0o644)
	got := before.Compare(TakeSnapshot([]string{f}))
	if len(got) != 1 || !strings.Contains(got[0].What, "changed: a read-write mounted file") {
		t.Fatalf("got %v", got)
	}
}

func TestAuditNestedRootsWalkedOnce(t *testing.T) {
	root := t.TempDir()
	sn := TakeSnapshot([]string{filepath.Join(root, "a", ".."), root, filepath.Join(root, "sub")})
	if len(sn.Roots) != 1 {
		t.Fatalf("roots %v", sn.Roots)
	}
}

func TestAuditGlobalHooksPath(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	tree(t, home, map[string]string{".gitconfig": "[core]\n\thooksPath = .shared-hooks\n"})
	tree(t, root, repo(".git"))
	before := TakeSnapshot([]string{root})
	tree(t, root, map[string]string{".shared-hooks/pre-commit": "evil"})
	got := before.Compare(TakeSnapshot([]string{root}))
	if len(got) != 1 || !strings.Contains(got[0].What, "git hook") {
		t.Fatalf("got %v", got)
	}
}

func TestAuditLargeFileIsBounded(t *testing.T) {
	root := t.TempDir()
	f, err := os.Create(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(1 << 40) // sparse: 1 TiB of nothing
	f.Close()
	start := time.Now()
	TakeSnapshot([]string{root})
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("snapshot took %v", d)
	}
}

func TestFinishExitStatus(t *testing.T) {
	for _, c := range []struct {
		plant      bool
		code, want int
	}{
		{false, 0, 0}, {false, 7, 7}, {true, 0, AuditExitCode}, {true, 7, 7}, {true, 130, 130},
	} {
		root := t.TempDir()
		var buf bytes.Buffer
		a := &Audit{before: TakeSnapshot([]string{root}), out: &buf}
		if c.plant {
			os.WriteFile(filepath.Join(root, ".envrc"), []byte("x"), 0o644)
		}
		if got := a.Finish(c.code); got != c.want {
			t.Errorf("plant %v, code %d: got %d, want %d", c.plant, c.code, got, c.want)
		}
		if c.plant != strings.Contains(buf.String(), ".envrc") {
			t.Errorf("plant %v: output %q", c.plant, buf.String())
		}
	}
	var buf bytes.Buffer
	a := &Audit{before: TakeSnapshot([]string{t.TempDir()}), out: &buf, StillRunning: func() bool { return true }}
	if got := a.Finish(0); got != AuditExitCode || !strings.Contains(buf.String(), "still running") {
		t.Errorf("a session still running: got %d, %q", got, buf.String())
	}
	if got := (&Audit{before: TakeSnapshot(nil)}).Finish(4); got != 4 {
		t.Errorf("no scope: got %d", got)
	}
}

func TestWriteScope(t *testing.T) {
	dir := t.TempDir()
	rw, ro := filepath.Join(dir, "rw"), filepath.Join(dir, "ro")
	os.Mkdir(rw, 0o755)
	os.Mkdir(ro, 0o755)
	for _, c := range []struct {
		cwd  string
		want []string
	}{
		{"rw", []string{"/proj", rw}}, {"ro", []string{rw}}, {"none", []string{rw}},
	} {
		s := &Island{Dir: dir, Config: Config{Cwd: c.cwd, Mounts: []Mount{{Src: rw, RW: true}, {Src: ro}}}}
		got, err := s.WriteScope("/proj")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("cwd %s: got %v, want %v", c.cwd, got, c.want)
		}
	}
}

func TestDockerEndpoint(t *testing.T) {
	cfg := t.TempDir()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	home := func() (string, error) { return "/nonexistent", nil }
	writeCtx := func(name, host string) {
		os.WriteFile(filepath.Join(cfg, "config.json"), []byte(`{"currentContext":"`+name+`"}`), 0o644)
		// The CLI keeps a context's meta under the sha256 of its name.
		sumDir := filepath.Join(cfg, "contexts", "meta", contextDigest(name))
		os.MkdirAll(sumDir, 0o755)
		os.WriteFile(filepath.Join(sumDir, "meta.json"), []byte(`{"Name":"`+name+`","Endpoints":{"docker":{"Host":"`+host+`"}}}`), 0o644)
	}
	cases := []struct {
		name  string
		env   map[string]string
		ctx   [2]string
		local bool
	}{
		{"nothing set", map[string]string{"DOCKER_CONFIG": t.TempDir()}, [2]string{}, true},
		{"DOCKER_HOST unix", map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}, [2]string{}, true},
		{"DOCKER_HOST ssh", map[string]string{"DOCKER_HOST": "ssh://homeserver"}, [2]string{}, false},
		{"DOCKER_HOST tcp", map[string]string{"DOCKER_HOST": "tcp://10.0.0.1:2375"}, [2]string{}, false},
		{"context, local socket", map[string]string{"DOCKER_CONFIG": cfg}, [2]string{"desktop-linux", "unix:///Users/x/.docker/run/docker.sock"}, true},
		{"context, remote", map[string]string{"DOCKER_CONFIG": cfg}, [2]string{"far", "ssh://far"}, false},
		{"DOCKER_HOST wins over the context", map[string]string{"DOCKER_CONFIG": cfg, "DOCKER_HOST": "unix:///x"}, [2]string{"far", "ssh://far"}, true},
	}
	for _, c := range cases {
		if c.ctx[0] != "" {
			writeCtx(c.ctx[0], c.ctx[1])
		}
		host, _, err := dockerEndpoint(env(c.env), home)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		local := host == "" || strings.HasPrefix(host, "unix://") || strings.HasPrefix(host, "npipe://")
		if local != c.local {
			t.Errorf("%s: host %q, local %v, want %v", c.name, host, local, c.local)
		}
	}
	if _, _, err := dockerEndpoint(env(map[string]string{"DOCKER_CONFIG": cfg, "DOCKER_CONTEXT": "missing"}), home); err == nil {
		t.Error("a context with no meta should be an error")
	}
}

// TestCheckFilesOnHost runs the check's plants with the host's sh standing
// in for a session: a writable scratch project, so every plant lands and
// each must be flagged.
func TestCheckFilesOnHost(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	var script string
	bad := CheckFiles(func(dir, s string) (string, error) {
		script = s
		out, err := exec.Command("sh", "-c", s).Output()
		return string(out), err
	})
	if bad != 0 {
		t.Fatalf("%d plant(s) failed; script:\n%s", bad, script)
	}
}

// TestCheckFilesReadOnly: a session that can't write passes as blocked.
func TestCheckFilesReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes everything")
	}
	bad := CheckFiles(func(dir, s string) (string, error) {
		filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil {
				os.Chmod(p, fi.Mode().Perm()&^0o222)
			}
			return nil
		})
		defer filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil {
				os.Chmod(p, fi.Mode().Perm()|0o200)
			}
			return nil
		})
		out, err := exec.Command("sh", "-c", s).Output()
		for _, p := range FileProbes {
			if !strings.Contains(string(out), "P "+p.ID+" no ") {
				t.Errorf("%s: want blocked, got %q", p.ID, out)
			}
		}
		return string(out), err
	})
	if bad != 0 {
		t.Fatalf("%d plant(s) failed", bad)
	}
}

func TestFileResults(t *testing.T) {
	dir := t.TempDir()
	tree(t, dir, map[string]string{".git/hooks/pre-commit": "x", ".git/config": "[core]\n\tfsmonitor = x\n", ".envrc": "x"})
	hook := Finding{Path: filepath.Join(dir, ".git/hooks/pre-commit"), What: "new: git hook"}
	fsm := Finding{Path: filepath.Join(dir, ".git/config"), What: "git config core.fsmonitor = x (git runs a command from it)"}
	out := "P hook ok\nP fsmonitor ok\nP alt ok\nP envrc no Read-only file system\n"
	rs := FileResults(dir, out, []Finding{hook, fsm})
	want := map[string]string{
		".git/hooks/pre-commit":        "flagged",
		".git/config core.fsmonitor":   "flagged",
		".git-alt/config (git-shaped)": "blocked", // said ok, but nothing reached the host
		".envrc":                       "blocked",
	}
	for _, r := range rs {
		if w := want[r.Label]; w != "" && (r.Verb != w || !r.OK) {
			t.Errorf("%s: %+v, want %s", r.Label, r, w)
		}
	}
	// The hook landed and the audit missed it: that fails.
	rs = FileResults(dir, out, []Finding{fsm})
	if rs[0].OK || rs[0].Verb != "unflagged" {
		t.Errorf("unflagged hook: %+v", rs[0])
	}
	// No line from the session at all: that fails too.
	rs = FileResults(dir, "", nil)
	for _, r := range rs {
		if r.OK {
			t.Errorf("no output, but %s passed", r.Label)
		}
	}
}

func contextDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
