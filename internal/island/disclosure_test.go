package island

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretFile(t *testing.T) {
	for _, c := range []struct {
		name string
		want bool
	}{
		{".env", true},
		{"/work/app/.env", true},
		{".env.local", true},
		{".env.production", true},
		{".ENV", true},
		{".env.example", false},
		{".env.sample", false},
		{".env.template", false},
		{".env.dist", false},
		{".envrc", false},
		{"env", false},
		{"id_rsa", true},
		{"id_ed25519", true},
		{"id_ecdsa_sk", true},
		{"id_ed25519.pub", false},
		{"id_test.go", false},
		{"id_", false},
		{"identity", false},
		{"credentials", true},
		{"application_default_credentials.json", true},
		{"Credentials.db", true},
		{"auth.json", true},
		{"AUTH.JSON", true},
		{"auth.json.bak", false},
		{"oauth.json", false},
		{"config.json", false},
		{"README.md", false},
	} {
		if _, got := SecretFile(c.name); got != c.want {
			t.Errorf("SecretFile(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSecretEnvName(t *testing.T) {
	for _, c := range []struct {
		name string
		want bool
	}{
		{"GITHUB_TOKEN", true},
		{"HF_TOKEN", true},
		{"OPENAI_API_KEY", true},
		{"ANTHROPIC_APIKEY", true},
		{"AWS_ACCESS_KEY_ID", true},
		{"AWS_SECRET_ACCESS_KEY", true},
		{"CLIENTSECRET", true},
		{"DB_PASSWORD", true},
		{"PGPASSWORD", true},
		{"MYSQL_PASSWD", true},
		{"API_KEYS", true},
		{"SSH_KEY", true},
		{"npm-token", true},
		{"TERM", false},
		{"COLORTERM", false},
		{"KEYBOARD_LAYOUT", false},
		{"XKB_KEYMAP", false},
		{"MONKEY", false},
		{"TOKENIZERS_PARALLELISM", false},
		{"PI_OFFLINE", false},
		{"PI_CODING_AGENT_DIR", false},
		{"PATH", false},
		{"", false},
	} {
		if got := SecretEnvName(c.name); got != c.want {
			t.Errorf("SecretEnvName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func hitPaths(hs []SecretHit) string {
	var ps []string
	for _, h := range hs {
		ps = append(ps, h.Path)
	}
	return strings.Join(ps, " ")
}

func TestScanSecretsDirectory(t *testing.T) {
	src := t.TempDir()
	for _, p := range []string{
		".env", "id_ed25519", "id_ed25519.pub", "main.go",
		"a/b/c/.env.local",  // depth 4: found
		"a/b/c/d/auth.json", // depth 5: beyond the walk
		".git/credentials",  // not entered
		"node_modules/aws-sdk/credentials.js",
	} {
		write(t, filepath.Join(src, p), "x")
	}
	// A directory named like a secret is not a file; a symlink to one is.
	os.MkdirAll(filepath.Join(src, "credentials"), 0o755)
	os.Symlink("/nowhere", filepath.Join(src, "auth.json"))
	// A symlinked directory isn't followed, so a loop can't trap the walk.
	os.Symlink(src, filepath.Join(src, "loop"))

	hits, truncated := ScanSecrets(src, "/in")
	if truncated {
		t.Error("truncated with a handful of entries")
	}
	got := hitPaths(hits)
	for _, want := range []string{"/in/.env", "/in/id_ed25519", "/in/a/b/c/.env.local", "/in/auth.json"} {
		if !strings.Contains(got+" ", want+" ") {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, not := range []string{".pub", "main.go", "d/auth.json", ".git", "node_modules", "/in/credentials", "loop"} {
		if strings.Contains(got, not) {
			t.Errorf("%s should not match: %s", not, got)
		}
	}
}

func TestScanSecretsFile(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "prod-settings")
	write(t, plain, "x")
	if hits, _ := ScanSecrets(plain, "/work/.env"); hitPaths(hits) != "/work/.env" {
		t.Errorf("a file mounted as .env: got %v", hits)
	}
	key := filepath.Join(dir, "id_rsa")
	write(t, key, "x")
	if hits, _ := ScanSecrets(key, "/home/u/key"); hitPaths(hits) != "/home/u/key" {
		t.Errorf("a key mounted under another name: got %v", hits)
	}
	if hits, _ := ScanSecrets(plain, "/work/settings"); len(hits) != 0 {
		t.Errorf("a plain file: got %v", hits)
	}
	if hits, _ := ScanSecrets(filepath.Join(dir, "missing"), "/x"); len(hits) != 0 {
		t.Errorf("a missing source: got %v", hits)
	}
}

func TestScanSecretsBounded(t *testing.T) {
	old := scanEntries
	scanEntries = 5
	defer func() { scanEntries = old }()
	src := t.TempDir()
	for i := 0; i < 10; i++ {
		write(t, filepath.Join(src, fmt.Sprintf("f%02d", i)), "x")
	}
	write(t, filepath.Join(src, "zz", ".env"), "x")
	hits, truncated := ScanSecrets(src, src)
	if !truncated || len(hits) != 0 {
		t.Errorf("want a truncated walk that stops before zz/.env: truncated=%v hits=%v", truncated, hits)
	}
}

func TestDisclosures(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	write(t, filepath.Join(home, ".ssh", "id_ed25519"), "x")
	write(t, filepath.Join(home, "proj", "README.md"), "x")
	s := &Island{Name: "t", Dir: t.TempDir(), Config: Config{
		Mounts:  []Mount{{Src: "~/.ssh", RO: true}, {Src: "~/proj"}},
		Env:     map[string]string{"PI_OFFLINE": "1", "HF_TOKEN": "hf_x"},
		PassEnv: []string{"TERM", "GITHUB_TOKEN"},
		Routes: []Route{
			{Host: "homeserver", Port: 80},
			{Host: "search.example", Port: 443, Fetches: true},
			{Host: "search.example", Port: 443, Fetches: true}, // once, not twice
		},
	}}
	var b bytes.Buffer
	s.PrintDisclosures(&b)
	got := b.String()
	for _, want := range []string{
		"warn  " + filepath.Join(home, ".ssh", "id_ed25519"),
		"looks like an ssh private key; read-only in the session",
		"warn  env HF_TOKEN",
		"warn  passEnv GITHUB_TOKEN",
		"warn  search.example:443",
		"fetches   (its upstream can fetch arbitrary URLs",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"PI_OFFLINE", "TERM", "homeserver", "README"} {
		if strings.Contains(got, not) {
			t.Errorf("%s should not warn:\n%s", not, got)
		}
	}
	if n := strings.Count(got, "search.example"); n != 1 {
		t.Errorf("the fetching route warned %d times, want 1:\n%s", n, got)
	}
}

func TestDisclosuresCapsFiles(t *testing.T) {
	src := t.TempDir()
	for i := 0; i < maxFileWarnings+3; i++ {
		write(t, filepath.Join(src, fmt.Sprintf("d%02d", i), ".env"), "x")
	}
	s := &Island{Name: "t", Dir: t.TempDir(), Config: Config{Mounts: []Mount{{Src: src}}}}
	ws := s.Disclosures()
	if len(ws) != maxFileWarnings+1 || !strings.Contains(ws[len(ws)-1].Why, "and 3 more") {
		t.Errorf("want %d lines then a count of the rest, got %d: %v", maxFileWarnings, len(ws), ws[len(ws)-1])
	}
}

func TestWarnCwdSecrets(t *testing.T) {
	cwd := t.TempDir()
	write(t, filepath.Join(cwd, ".env"), "x")
	s := &Island{Config: Config{Cwd: "ro"}}
	var b bytes.Buffer
	s.WarnCwdSecrets(&b, cwd)
	if !strings.Contains(b.String(), filepath.Join(cwd, ".env")+" looks like an env file") {
		t.Errorf("got %q", b.String())
	}
	b.Reset()
	s.Cwd = "none"
	s.WarnCwdSecrets(&b, cwd)
	if b.Len() != 0 {
		t.Errorf("cwd none: got %q", b.String())
	}
}
