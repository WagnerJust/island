package island

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeELF is the smallest ELF header debug/elf accepts, for machine m.
func fakeELF(arch string) []byte {
	m := map[string]uint16{"amd64": 62, "arm64": 183, "riscv": 243}[arch]
	b := make([]byte, 64)
	copy(b, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(b[16:], 2) // ET_EXEC
	binary.LittleEndian.PutUint16(b[18:], m)
	binary.LittleEndian.PutUint32(b[20:], 1)
	binary.LittleEndian.PutUint16(b[52:], 64) // ehsize
	binary.LittleEndian.PutUint16(b[54:], 56) // phentsize
	binary.LittleEndian.PutUint16(b[58:], 64) // shentsize
	return b
}

type entry struct {
	name, body, link string
	mode             int64
	typ              byte
}

func tgz(t *testing.T, es []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func writeT(t *testing.T, p string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, mode); err != nil {
		t.Fatal(err)
	}
}

func isolateCache(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(h, ".cache"))
}

func TestParseSource(t *testing.T) {
	local := t.TempDir()
	for in, want := range map[string]source{
		"https://github.com/casey/just/releases/tag/1.59.0":                      {kind: "release", repo: "casey/just", tag: "1.59.0"},
		"https://github.com/casey/just/releases/latest":                          {kind: "release", repo: "casey/just"},
		"github.com/casey/just/releases":                                         {kind: "release", repo: "casey/just"},
		"https://github.com/jqlang/jq/releases/download/jq-1.8.1/jq-linux-arm64": {kind: "release", repo: "jqlang/jq", tag: "jq-1.8.1", asset: "jq-linux-arm64"},
		"https://github.com/nmatt0/mitmrouter":                                   {kind: "repo", repo: "nmatt0/mitmrouter", ref: "HEAD"},
		"https://github.com/nmatt0/mitmrouter.git":                               {kind: "repo", repo: "nmatt0/mitmrouter", ref: "HEAD"},
		"https://github.com/anthropics/skills/tree/main/skills/pdf":              {kind: "repo", repo: "anthropics/skills", ref: "main", subdir: "skills/pdf"},
		"casey/just":        {kind: "release", repo: "casey/just"},
		"casey/just@1.59.0": {kind: "release", repo: "casey/just", tag: "1.59.0"},
		"https://example.com/dl/tool-linux-amd64.tar.gz": {kind: "url", url: "https://example.com/dl/tool-linux-amd64.tar.gz"},
		local: {kind: "local", path: local},
	} {
		got, err := parseSource(in)
		if err != nil || got != want {
			t.Errorf("parseSource(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"./no/such/file", "github.com/onlyowner", "https://github.com/a/b/blob/main/x.go", "nope"} {
		if _, err := parseSource(bad); err == nil {
			t.Errorf("parseSource(%q) should fail", bad)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"just-1.59.0-x86_64-unknown-linux-musl.tar.gz": "just",
		"jq-linux-arm64": "jq",
		"ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz": "ripgrep",
		"MyTool":                     "mytool",
		"fd_v10.2.0_linux_amd64.zip": "fd",
		"tool.sh":                    "tool-sh",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
}

func assets(names ...string) []ghAsset {
	var as []ghAsset
	for _, n := range names {
		as = append(as, ghAsset{Name: n, URL: "https://x/" + n})
	}
	return as
}

func TestPickAsset(t *testing.T) {
	cases := []struct {
		name         string
		assets       []ghAsset
		amd64, arm64 string
	}{
		{"ripgrep", assets(
			"ripgrep-14.1.1-aarch64-apple-darwin.tar.gz", "ripgrep-14.1.1-aarch64-apple-darwin.tar.gz.sha256",
			"ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz", "ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz.sha256",
			"ripgrep-14.1.1-arm-unknown-linux-gnueabihf.tar.gz", "ripgrep-14.1.1-armv7-unknown-linux-musleabihf.tar.gz",
			"ripgrep-14.1.1-i686-unknown-linux-gnu.tar.gz", "ripgrep-14.1.1-x86_64-apple-darwin.tar.gz",
			"ripgrep-14.1.1-x86_64-pc-windows-msvc.zip", "ripgrep-14.1.1-x86_64-unknown-linux-musl.tar.gz",
			"ripgrep_14.1.1-1_amd64.deb", "ripgrep-14.1.1-s390x-unknown-linux-gnu.tar.gz"),
			"ripgrep-14.1.1-x86_64-unknown-linux-musl.tar.gz", "ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz"},
		{"jq", assets("jq-linux-amd64", "jq-linux-arm64", "jq-linux-armel", "jq-linux-i386", "jq-macos-arm64",
			"jq-windows-amd64.exe", "jq-1.8.1.tar.gz", "sha256sum.txt"),
			"jq-linux-amd64", "jq-linux-arm64"},
		{"gh", assets("gh_2.60.0_linux_386.tar.gz", "gh_2.60.0_linux_amd64.deb", "gh_2.60.0_linux_amd64.rpm",
			"gh_2.60.0_linux_amd64.tar.gz", "gh_2.60.0_linux_arm64.tar.gz", "gh_2.60.0_linux_armv6.tar.gz",
			"gh_2.60.0_macOS_arm64.zip", "gh_2.60.0_checksums.txt"),
			"gh_2.60.0_linux_amd64.tar.gz", "gh_2.60.0_linux_arm64.tar.gz"},
		{"just musl over gnu", assets("just-1-x86_64-unknown-linux-gnu.tar.gz", "just-1-x86_64-unknown-linux-musl.tar.gz"),
			"just-1-x86_64-unknown-linux-musl.tar.gz", ""},
		{"no linux at all", assets("tool-darwin-arm64.zip", "tool-windows-x64.zip"), "", ""},
	}
	for _, c := range cases {
		for arch, want := range map[string]string{"amd64": c.amd64, "arm64": c.arm64} {
			got, _ := pickAsset(c.assets, arch)
			if got.Name != want {
				t.Errorf("%s %s: picked %q, want %q", c.name, arch, got.Name, want)
			}
		}
	}
	if a, ok := counterpart(assets("jq-linux-amd64", "jq-linux-arm64"), "jq-linux-arm64", "amd64"); !ok || a.Name != "jq-linux-amd64" {
		t.Errorf("counterpart = %v %v", a, ok)
	}
}

func TestElfArchAndScripts(t *testing.T) {
	d := t.TempDir()
	for _, a := range []string{"amd64", "arm64", "riscv"} {
		writeT(t, filepath.Join(d, a), fakeELF(a), 0o755)
	}
	writeT(t, filepath.Join(d, "s"), []byte("#!/bin/sh\necho hi\n"), 0o755)
	writeT(t, filepath.Join(d, "txt"), []byte("hello"), 0o644)
	for f, want := range map[string]string{"amd64": "amd64", "arm64": "arm64", "riscv": "other", "s": "any", "txt": ""} {
		if got := fileArch(filepath.Join(d, f)); got != want {
			t.Errorf("fileArch(%s) = %q, want %q", f, got, want)
		}
	}
}

// A hostile archive: escapes by .., by an absolute path, and by symlink.
func hostile(t *testing.T) []byte {
	return tgz(t, []entry{
		{name: "tool-1.0/", typ: tar.TypeDir, mode: 0o755},
		{name: "tool-1.0/bin/tool", body: string(fakeELF("arm64")), mode: 0o755},
		{name: "tool-1.0/bin/tool-x86", body: string(fakeELF("amd64")), mode: 0o755},
		{name: "tool-1.0/bin/helper.sh", body: "#!/bin/sh\n", mode: 0o755},
		{name: "tool-1.0/bin/notes.sh", body: "#!/bin/sh\n", mode: 0o644}, // not executable
		{name: "tool-1.0/lib/libtool.so.1", body: string(fakeELF("arm64")), mode: 0o755},
		{name: "tool-1.0/README", body: "read me", mode: 0o644},
		{name: "tool-1.0/../../escaped", body: "x", mode: 0o644},
		{name: "/abs-escaped", body: "x", mode: 0o644},
		{name: "tool-1.0/passwd", typ: tar.TypeSymlink, link: "/etc/passwd"},
		{name: "tool-1.0/up", typ: tar.TypeSymlink, link: "../../.."},
		{name: "tool-1.0/current", typ: tar.TypeSymlink, link: "bin/tool"},
	})
}

func TestExtractStaysInside(t *testing.T) {
	d := t.TempDir()
	arc := filepath.Join(d, "a.tar.gz")
	writeT(t, arc, hostile(t), 0o644)
	out := filepath.Join(d, "out", "x")
	if err := extract(arc, "tgz", out); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(d, "escaped"), filepath.Join(d, "out", "escaped"), filepath.Join(out, "abs-escaped"),
		filepath.Join(out, "tool-1.0", "passwd"), filepath.Join(out, "tool-1.0", "up")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s exists; the archive escaped", p)
		}
	}
	if l, err := os.Readlink(filepath.Join(out, "tool-1.0", "current")); err != nil || l != "bin/tool" {
		t.Errorf("an inside symlink should survive: %q %v", l, err)
	}
}

func TestPickBins(t *testing.T) {
	d := t.TempDir()
	arc := filepath.Join(d, "tool-1.0-linux.tar.gz")
	writeT(t, arc, hostile(t), 0o644)
	names := func(bs []bin) []string {
		var n []string
		for _, b := range bs {
			n = append(n, b.name)
		}
		return n
	}
	bs, scratch, err := pickBins(arc, "a.tgz", "tgz", "arm64", "tool", nil)
	os.RemoveAll(scratch)
	if err != nil || !reflect.DeepEqual(names(bs), []string{"helper.sh", "tool"}) {
		t.Errorf("arm64 = %v, %v", names(bs), err)
	}
	bs, scratch, err = pickBins(arc, "a.tgz", "tgz", "amd64", "tool", nil)
	os.RemoveAll(scratch)
	if err != nil || !reflect.DeepEqual(names(bs), []string{"helper.sh", "tool-x86"}) {
		t.Errorf("amd64 = %v, %v", names(bs), err)
	}
	if _, scratch, err = pickBins(arc, "a.tgz", "tgz", "arm64", "tool", []string{"nope"}); err == nil || !strings.Contains(err.Error(), "helper.sh, tool") {
		t.Errorf("--bin nope should list what's there: %v", err)
	}
	os.RemoveAll(scratch)
	raw := filepath.Join(d, "jq-linux-amd64")
	writeT(t, raw, fakeELF("amd64"), 0o755)
	if _, scratch, err = pickBins(raw, "jq-linux-amd64", "raw", "arm64", "jq", nil); err == nil || !strings.Contains(err.Error(), "built for amd64") {
		t.Errorf("wrong-arch raw binary: %v", err)
	}
	os.RemoveAll(scratch)
}

func TestPrepareBuild(t *testing.T) {
	d := t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\nUSER 501:20\n"), 0o644)
	if df, cleanup, err := PrepareBuild(d, "arm64"); err != nil || df != "" {
		t.Fatalf("nothing to add should change nothing: %q %v", df, err)
	} else {
		cleanup()
	}
	writeT(t, filepath.Join(d, "tools/any/hello/hello"), []byte("#!/bin/sh\necho hi\n"), 0o755)
	writeT(t, filepath.Join(d, "tools/arm64/mine/mine"), fakeELF("arm64"), 0o755)
	writeT(t, filepath.Join(d, "tools/any/pkg/pkg/bin/run"), []byte("#!/bin/sh\n"), 0o755)
	writeT(t, filepath.Join(d, "tools/any/pkg/pkg/share/data"), []byte("d"), 0o644)
	writeT(t, filepath.Join(d, "skills/fw/SKILL.md"), []byte("---\nname: fw\ndescription: d\n---\n"), 0o644)
	tools := Tools{Tools: []Tool{
		{Name: "hello", Files: map[string]ToolFile{"any": {Path: "tools/any/hello/hello"}}},
		{Name: "mine", Files: map[string]ToolFile{"arm64": {Path: "tools/arm64/mine/mine"}}},
		{Name: "pkg", Package: true, Files: map[string]ToolFile{"any": {Path: "tools/any/pkg/pkg"}}},
	}}
	if err := tools.Save(d); err != nil {
		t.Fatal(err)
	}
	df, cleanup, err := PrepareBuild(d, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(df)
	want := "FROM debian\nUSER 501:20\n\n\n# Added by island build from tools.json and skills/; not in the Dockerfile on disk.\n" +
		"COPY .island-build/bin/ /usr/local/bin/\nCOPY .island-build/src/ /opt/src/\n" +
		"ENV PATH=\"/opt/src/pkg/bin:${PATH}\"\nCOPY skills/ /opt/skills/\n"
	if string(b) != want {
		t.Errorf("Dockerfile:\n%s\nwant:\n%s", b, want)
	}
	for _, p := range []string{"bin/hello", "bin/mine", "src/pkg/bin/run", "src/pkg/share/data"} {
		fi, err := os.Stat(filepath.Join(d, stageDir, p))
		if err != nil {
			t.Errorf("staged %s: %v", p, err)
		} else if strings.HasPrefix(p, "bin/") && fi.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v", p, fi.Mode())
		}
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(d, stageDir)); err == nil {
		t.Error("cleanup left the staging directory")
	}
	if _, _, err := PrepareBuild(d, "amd64"); err == nil || !strings.Contains(err.Error(), "mine has no amd64 build") {
		t.Errorf("arm64-only tool on amd64: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, stageDir)); err == nil {
		t.Error("a failed prepare left the staging directory")
	}
}

func TestLoadToolsRejects(t *testing.T) {
	for _, body := range []string{
		`{"tools":[{"name":"x","files":{"arm64":{"url":"https://x/y"}}}]}`,          // url without sha256
		`{"tools":[{"name":"x","files":{"arm64":{"path":"../../etc/passwd"}}}]}`,    // leaves the dir
		`{"tools":[{"name":"x","files":{"riscv":{"path":"tools/x"}}}]}`,             // unknown arch
		`{"tools":[{"name":"X Y","files":{"any":{"path":"tools/x"}}}]}`,             // bad name
		`{"tools":[{"name":"x","files":{"any":{"path":"tools/x"}}, "typo": true}]}`, // unknown key
	} {
		d := t.TempDir()
		writeT(t, filepath.Join(d, ToolsFile), []byte(body), 0o644)
		if _, err := LoadTools(d); err == nil {
			t.Errorf("LoadTools accepted %s", body)
		}
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestFetchPinsAndCaches(t *testing.T) {
	isolateCache(t)
	body := []byte("payload")
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write(body)
	}))
	defer srv.Close()
	if _, _, err := Fetch(srv.URL+"/f", sum([]byte("other"))); err == nil || !strings.Contains(err.Error(), "changed upstream") {
		t.Errorf("a wrong pin must fail: %v", err)
	}
	p, got, err := Fetch(srv.URL+"/f", sum(body))
	if err != nil || got != sum(body) {
		t.Fatalf("Fetch = %v %v", got, err)
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, body) {
		t.Error("cached file differs")
	}
	before := hits
	if _, _, err := Fetch(srv.URL+"/f", sum(body)); err != nil || hits != before {
		t.Errorf("a pinned file in the cache should not download again (hits %d -> %d, %v)", before, hits, err)
	}
}

// fakeGitHub serves a release with an amd64 and an arm64 tarball, a repo
// commit, and a codeload tarball with a skill and a package in it.
func fakeGitHub(t *testing.T) *httptest.Server {
	amd := tgz(t, []entry{{name: "tool-2.0-x86_64-unknown-linux-musl/tool", body: string(fakeELF("amd64")), mode: 0o755}})
	arm := tgz(t, []entry{{name: "tool-2.0-aarch64-unknown-linux-musl/tool", body: string(fakeELF("arm64")), mode: 0o755}})
	src := tgz(t, []entry{
		{name: "repo-abc/README", body: "r", mode: 0o644},
		{name: "repo-abc/bin/run.sh", body: "#!/bin/sh\n", mode: 0o755},
		{name: "repo-abc/skills/fw/SKILL.md", body: "---\nname: fw\ndescription: d\n---\n", mode: 0o644},
		{name: "repo-abc/skills/fw/references/x.md", body: "x", mode: 0o644},
	})
	const sha = "0123456789abcdef0123456789abcdef01234567"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/tool/releases/tags/v2.0", "/repos/o/tool/releases/latest":
			json.NewEncoder(w).Encode(ghRelease{Tag: "v2.0", Assets: []ghAsset{
				{Name: "tool-2.0-x86_64-unknown-linux-musl.tar.gz", URL: srv.URL + "/dl/amd", Digest: "sha256:" + sum(amd)},
				{Name: "tool-2.0-aarch64-unknown-linux-musl.tar.gz", URL: srv.URL + "/dl/arm"},
				{Name: "tool-2.0-x86_64-apple-darwin.tar.gz", URL: srv.URL + "/dl/mac"},
				{Name: "tool-2.0.sha256sums", URL: srv.URL + "/dl/sums"},
				{Name: "install.sh", URL: srv.URL + "/dl/install.sh"},
			}})
		case "/dl/install.sh":
			fmt.Fprint(w, "#!/bin/sh\necho install\n")
		case "/dl/amd":
			w.Write(amd)
		case "/dl/arm":
			w.Write(arm)
		case "/repos/o/repo/commits/HEAD", "/repos/o/repo/commits/main":
			fmt.Fprint(w, sha)
		case "/o/repo/tar.gz/" + sha:
			w.Write(src)
		default:
			http.NotFound(w, r)
		}
	}))
	githubAPI, githubCodeload = srv.URL, srv.URL
	t.Cleanup(func() { githubAPI, githubCodeload = "https://api.github.com", "https://codeload.github.com" })
	return srv
}

func TestAddRelease(t *testing.T) {
	isolateCache(t)
	fakeGitHub(t)
	d := t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\n"), 0o644)
	if err := Add(d, "https://github.com/o/tool/releases/tag/v2.0", AddOptions{}); err != nil {
		t.Fatal(err)
	}
	tools, err := LoadTools(d)
	if err != nil || len(tools.Tools) != 1 {
		t.Fatalf("tools = %+v %v", tools, err)
	}
	tool := tools.Tools[0]
	if tool.Name != "tool" || tool.From != "github.com/o/tool@v2.0" || len(tool.Files) != 2 ||
		!strings.HasSuffix(tool.Files["amd64"].URL, "/dl/amd") || !strings.HasSuffix(tool.Files["arm64"].URL, "/dl/arm") ||
		len(tool.Files["arm64"].SHA256) != 64 {
		t.Errorf("tool = %+v", tool)
	}
	for _, arch := range Arches {
		df, cleanup, err := PrepareBuild(d, arch)
		if err != nil {
			t.Fatalf("%s: %v", arch, err)
		}
		if got := elfArch(filepath.Join(d, stageDir, "bin", "tool")); got != arch {
			t.Errorf("%s build staged a %s binary", arch, got)
		}
		_ = df
		cleanup()
	}
	if err := Remove(d, "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, ToolsFile)); err == nil {
		t.Error("removing the last tool should remove tools.json")
	}
}

func TestAddRepoSkillAndPackage(t *testing.T) {
	isolateCache(t)
	fakeGitHub(t)
	d := t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\n"), 0o644)
	if err := Add(d, "https://github.com/o/repo/tree/main/skills/fw", AddOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "skills/fw/references/x.md")); err != nil {
		t.Errorf("the skill should be copied in whole: %v", err)
	}
	if err := Add(d, "https://github.com/o/repo", AddOptions{}); err != nil {
		t.Fatal(err)
	}
	tools, _ := LoadTools(d)
	if len(tools.Tools) != 1 || !tools.Tools[0].Package || tools.Tools[0].Name != "repo" || tools.Tools[0].Files["any"].Name == "" {
		t.Fatalf("tools = %+v", tools)
	}
	df, cleanup, err := PrepareBuild(d, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	b, _ := os.ReadFile(df)
	if !strings.Contains(string(b), `ENV PATH="/opt/src/repo/bin:${PATH}"`) || !strings.Contains(string(b), "COPY skills/ /opt/skills/") {
		t.Errorf("Dockerfile:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(d, stageDir, "src/repo/bin/run.sh")); err != nil {
		t.Errorf("the package should be unwrapped from its top directory: %v", err)
	}
}

func TestAddLocalMergesArches(t *testing.T) {
	isolateCache(t)
	d, src := t.TempDir(), t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\n"), 0o644)
	writeT(t, filepath.Join(src, "mytool-arm64"), fakeELF("arm64"), 0o755)
	writeT(t, filepath.Join(src, "mytool-amd64"), fakeELF("amd64"), 0o755)
	writeT(t, filepath.Join(src, "myskill/SKILL.md"), []byte("---\nname: myskill\ndescription: d\n---\n"), 0o644)
	writeT(t, filepath.Join(src, "mypkg/bin/go"), []byte("#!/bin/sh\n"), 0o755)
	for _, p := range []string{"mytool-arm64", "mytool-amd64", "myskill", "mypkg"} {
		if err := Add(d, filepath.Join(src, p), AddOptions{}); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	tools, _ := LoadTools(d)
	got := map[string]string{}
	for _, tool := range tools.Tools {
		got[tool.Name] = tool.archList()
	}
	if !reflect.DeepEqual(got, map[string]string{"mytool": "amd64, arm64", "mypkg": "any"}) {
		t.Errorf("tools = %v", got)
	}
	if !reflect.DeepEqual(Skills(d), []string{"myskill"}) {
		t.Errorf("skills = %v", Skills(d))
	}
	if err := Remove(d, "myskill"); err != nil || len(Skills(d)) != 0 {
		t.Errorf("remove skill: %v %v", err, Skills(d))
	}
	if err := Add(d, filepath.Join(src, "mytool-arm64"), AddOptions{Package: true}); err == nil {
		t.Error("a bare binary can't be a package")
	}
}

// A chain of symlinks, each harmless on its own text: m/n/p -> q/../../../victim
// reads as "victim", but q is itself a link to ../z, so p really leads to
// ../victim, outside the directory.
func TestExtractSymlinkChainStaysInside(t *testing.T) {
	d := t.TempDir()
	arc := filepath.Join(d, "chain.tar.gz")
	writeT(t, arc, tgz(t, []entry{
		{name: "m/n/", typ: tar.TypeDir, mode: 0o755},
		{name: "m/z/", typ: tar.TypeDir, mode: 0o755},
		{name: "m/n/q", typ: tar.TypeSymlink, link: "../z"},
		{name: "m/n/p", typ: tar.TypeSymlink, link: "q/../../../victim"},
		{name: "m/n/p/evil", body: "pwned", mode: 0o644},
	}), 0o644)
	// The target must already exist (as ~/.ssh does): MkdirAll won't create
	// a directory through a dangling link, but follows one to a real one.
	if err := os.Mkdir(filepath.Join(d, "victim"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(d, "out")
	extract(arc, "tgz", out) // an error is fine; an escape is not
	if _, err := os.Lstat(filepath.Join(d, "victim", "evil")); err == nil {
		t.Fatalf("victim/evil exists: the archive wrote outside %s", out)
	}
}

// A folder link (…/tree/main/m/n/o/p) whose path runs through a symlink
// chain must not copy what's outside into the image. q sits four levels down
// but points two up, so p's four ".." read as staying inside yet climb out of
// the package, out of unpackTree's scratch directory, into $TMPDIR.
func TestUnpackSubdirStaysInside(t *testing.T) {
	d := t.TempDir()
	t.Setenv("TMPDIR", d)
	writeT(t, filepath.Join(d, "victim", "id_ed25519"), []byte("private"), 0o600)
	arc := filepath.Join(d, "repo.tar.gz")
	writeT(t, arc, tgz(t, []entry{
		{name: "repo-abc/m/n/o/", typ: tar.TypeDir, mode: 0o755},
		{name: "repo-abc/m/z/", typ: tar.TypeDir, mode: 0o755},
		{name: "repo-abc/m/n/o/q", typ: tar.TypeSymlink, link: "../../z"},
		{name: "repo-abc/m/n/o/p", typ: tar.TypeSymlink, link: "q/../../../../victim"},
	}), 0o644)
	out := filepath.Join(d, "out")
	err := unpackTree(arc, "tgz", out, "m/n/o/p")
	if _, statErr := os.Stat(filepath.Join(out, "id_ed25519")); statErr == nil {
		t.Fatal("copied a file from outside the package")
	}
	if err == nil {
		t.Error("a subdir that leads outside should fail")
	}
}

func TestReviewRegressions(t *testing.T) {
	isolateCache(t)
	// releases/latest/download/ASSET keeps the asset it names.
	if s, err := parseSource("https://github.com/o/r/releases/latest/download/tool-linux-arm64"); err != nil ||
		s != (source{kind: "release", repo: "o/r", asset: "tool-linux-arm64"}) {
		t.Errorf("latest/download = %+v %v", s, err)
	}
	// "source" as part of a word doesn't hide an asset.
	if a, _ := pickAsset(assets("opensource-tool-linux-x86_64.tar.gz", "tool-source.tar.gz"), "amd64"); a.Name != "opensource-tool-linux-x86_64.tar.gz" {
		t.Errorf("picked %q", a.Name)
	}
	// --platform decides the architecture.
	for _, c := range []struct {
		args []string
		want string
		bad  bool
	}{
		{nil, "arm64", false},
		{[]string{"--platform", "linux/amd64"}, "amd64", false},
		{[]string{"--platform=linux/amd64"}, "amd64", false},
		{[]string{"--platform", "linux/amd64,linux/arm64"}, "", true},
		{[]string{"--platform=linux/riscv64"}, "", true},
	} {
		got, err := BuildArch(c.args, "arm64")
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("BuildArch(%v) = %q %v", c.args, got, err)
		}
	}

	d, src := t.TempDir(), t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\n"), 0o644)
	writeT(t, filepath.Join(d, "agent", "auth.json"), []byte("{}"), 0o600)
	// Remove leaves a hand-written path, and so the island, alone.
	writeT(t, filepath.Join(d, ToolsFile), []byte(`{"tools":[{"name":"mine","files":{"any":{"path":"mine"}}}]}`), 0o644)
	if err := Remove(d, "mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "agent", "auth.json")); err != nil {
		t.Fatalf("Remove deleted the island: %v", err)
	}
	// A name that cleans to nothing fails, and deletes nothing.
	writeT(t, filepath.Join(d, "skills", "keep", "SKILL.md"), []byte("---\nname: keep\ndescription: d\n---\n"), 0o644)
	writeT(t, filepath.Join(src, "日本", "SKILL.md"), []byte("---\nname: x\ndescription: d\n---\n"), 0o644)
	if err := Add(d, filepath.Join(src, "日本"), AddOptions{}); err == nil {
		t.Error("a skill with no usable name should fail")
	}
	if !reflect.DeepEqual(Skills(d), []string{"keep"}) {
		t.Fatalf("skills = %v: a failed add deleted some", Skills(d))
	}
	// An arch-specific build added to a tool that has an "any" one keeps it.
	writeT(t, filepath.Join(src, "t.sh"), []byte("#!/bin/sh\n"), 0o755)
	writeT(t, filepath.Join(src, "t-arm64"), fakeELF("arm64"), 0o755)
	for _, p := range []string{"t.sh", "t-arm64"} {
		if err := Add(d, filepath.Join(src, p), AddOptions{Name: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	tools, _ := LoadTools(d)
	if got := tools.Tools[tools.find("t")].archList(); got != "any, arm64" {
		t.Errorf("t has %s", got)
	}
	// A pinned sha256 must be lowercase hex.
	writeT(t, filepath.Join(d, ToolsFile), []byte(`{"tools":[{"name":"u","files":{"any":{"url":"https://x/u","sha256":"`+strings.Repeat("A", 64)+`"}}}]}`), 0o644)
	if _, err := LoadTools(d); err == nil {
		t.Error("an uppercase sha256 should be rejected")
	}
}

func TestAddAssetWithoutArch(t *testing.T) {
	isolateCache(t)
	fakeGitHub(t)
	d := t.TempDir()
	writeT(t, filepath.Join(d, "Dockerfile"), []byte("FROM debian\n"), 0o644)
	if err := Add(d, "https://github.com/o/tool/releases/download/v2.0/install.sh", AddOptions{}); err != nil {
		t.Fatal(err)
	}
	tools, _ := LoadTools(d)
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "install-sh" || tools.Tools[0].archList() != "any" {
		t.Errorf("tools = %+v", tools.Tools)
	}
}

// The same symlink chain, as .tar.xz and .tar.zst, through whichever path
// this host takes (xz/zstd into the Go extractor, or the host's tar).
func TestExtractCompressedChainStaysInside(t *testing.T) {
	for _, c := range []struct{ ext, kind, tool string }{{"tar.xz", "txz", "xz"}, {"tar.zst", "tzst", "zstd"}} {
		d := t.TempDir()
		if err := os.Mkdir(filepath.Join(d, "victim"), 0o755); err != nil {
			t.Fatal(err)
		}
		plain := filepath.Join(d, "chain.tar")
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range []entry{
			{name: "m/n/", typ: tar.TypeDir, mode: 0o755},
			{name: "m/z/", typ: tar.TypeDir, mode: 0o755},
			{name: "m/n/q", typ: tar.TypeSymlink, link: "../z"},
			{name: "m/n/p", typ: tar.TypeSymlink, link: "q/../../../victim"},
			{name: "m/n/p/evil", body: "pwned", mode: 0o644, typ: tar.TypeReg},
		} {
			h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body))}
			tw.WriteHeader(h)
			tw.Write([]byte(e.body))
		}
		tw.Close()
		writeT(t, plain, buf.Bytes(), 0o644)
		arc := filepath.Join(d, "chain."+c.ext)
		var cmd *exec.Cmd
		switch c.tool {
		case "xz":
			cmd = exec.Command("sh", "-c", `tar -cJf "$2" -C "$(dirname "$1")" @"$(basename "$1")" 2>/dev/null || xz -c "$1" > "$2"`, "sh", plain, arc)
		default:
			cmd = exec.Command("sh", "-c", `tar --zstd -cf "$2" -C "$(dirname "$1")" @"$(basename "$1")" 2>/dev/null || zstd -q -c "$1" > "$2"`, "sh", plain, arc)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("can't make a %s here (%v: %s); skipped", c.ext, err, out)
			continue
		}
		extract(arc, c.kind, filepath.Join(d, "out")) // an error is fine; an escape is not
		if _, err := os.Lstat(filepath.Join(d, "victim", "evil")); err == nil {
			t.Errorf("%s: the archive wrote outside", c.ext)
		}
	}
}
