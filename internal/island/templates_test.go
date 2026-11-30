package island_test

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/island"
	"github.com/WagnerJust/island/internal/ownersetup"
)

// sharedBlocks says which built-in templates carry each shared Dockerfile
// block. The template mechanism copies a directory and has no includes, so
// the blocks are written out in each Dockerfile; this list and
// TestTemplateSharedBlocks keep them from drifting apart. pi-iot is the union
// of pi and iot.
var sharedBlocks = map[string][]string{
	"packages":     {"base", "iot", "pi", "pi-iot"},
	"user":         {"base", "iot", "pi", "pi-iot"},
	"session":      {"base", "iot", "pi", "pi-iot"},
	"pi":           {"pi", "pi-iot"},
	"pi-agent-dir": {"pi", "pi-iot"},
	"firmware":     {"iot", "pi-iot"},
	"cve-mirror":   {"iot", "pi-iot"},
}

func templateFile(t *testing.T, name, file string) string {
	t.Helper()
	b, err := fs.ReadFile(root.TemplatesFS, path.Join("templates", name, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// blocks parses the "# [shared:NAME]" ... "# [/shared:NAME]" blocks of a
// Dockerfile, unrendered.
func blocks(t *testing.T, name, df string) map[string]string {
	t.Helper()
	begin := regexp.MustCompile(`^# \[shared:([a-z0-9-]+)\]$`)
	end := regexp.MustCompile(`^# \[/shared:([a-z0-9-]+)\]$`)
	out := map[string]string{}
	var cur string
	var body strings.Builder
	sc := bufio.NewScanner(strings.NewReader(df))
	for sc.Scan() {
		line := sc.Text()
		if m := begin.FindStringSubmatch(line); m != nil {
			if cur != "" {
				t.Fatalf("%s: block %s opens inside block %s", name, m[1], cur)
			}
			if _, dup := out[m[1]]; dup {
				t.Fatalf("%s: block %s appears twice", name, m[1])
			}
			cur = m[1]
			body.Reset()
			continue
		}
		if m := end.FindStringSubmatch(line); m != nil {
			if m[1] != cur {
				t.Fatalf("%s: block end %s, but the open block is %q", name, m[1], cur)
			}
			out[cur] = body.String()
			cur = ""
			continue
		}
		if strings.HasPrefix(line, "# [shared") || strings.HasPrefix(line, "# [/shared") {
			t.Fatalf("%s: malformed block marker %q", name, line)
		}
		if cur != "" {
			body.WriteString(line + "\n")
		}
	}
	if cur != "" {
		t.Fatalf("%s: block %s is never closed", name, cur)
	}
	return out
}

func TestTemplateNames(t *testing.T) {
	names, err := island.Templates(root.TemplatesFS)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names, " "); got != "base iot pi pi-iot" {
		t.Errorf("templates %q; a new one needs its shared blocks listed in sharedBlocks", got)
	}
}

// TestTemplateSharedBlocks fails when a shared block (the PI install, the
// firmware toolchain and its pinned commits, the user) differs between the
// templates that carry it, or goes missing from one.
func TestTemplateSharedBlocks(t *testing.T) {
	names, _ := island.Templates(root.TemplatesFS)
	parsed := map[string]map[string]string{}
	for _, n := range names {
		parsed[n] = blocks(t, n, templateFile(t, n, "Dockerfile"))
	}
	for block, want := range sharedBlocks {
		var first string
		for _, n := range want {
			body, ok := parsed[n][block]
			if !ok {
				t.Errorf("%s/Dockerfile: no shared block %s", n, block)
				continue
			}
			if strings.TrimSpace(body) == "" {
				t.Errorf("%s/Dockerfile: shared block %s is empty", n, block)
			}
			if first == "" {
				first = n
				continue
			}
			if body != parsed[first][block] {
				t.Errorf("shared block %s differs between %s and %s/Dockerfile; make them the same", block, first, n)
			}
		}
	}
	for n, bs := range parsed {
		for block := range bs {
			found := false
			for _, m := range sharedBlocks[block] {
				found = found || m == n
			}
			if !found {
				t.Errorf("%s/Dockerfile: block %s is not listed for it in sharedBlocks", n, block)
			}
		}
	}
}

// TestTemplateImagesPinned: every FROM is pinned by digest, and one image
// carries one digest across templates.
func TestTemplateImagesPinned(t *testing.T) {
	from := regexp.MustCompile(`(?m)^FROM\s+(\S+)`)
	pinned := regexp.MustCompile(`^([^@\s]+)@sha256:[0-9a-f]{64}$`)
	seen := map[string]string{}
	names, _ := island.Templates(root.TemplatesFS)
	for _, n := range names {
		for _, m := range from.FindAllStringSubmatch(templateFile(t, n, "Dockerfile"), -1) {
			p := pinned.FindStringSubmatch(m[1])
			if p == nil {
				t.Errorf("%s: FROM %s is not pinned by a sha256 digest", n, m[1])
				continue
			}
			if prev, ok := seen[p[1]]; ok && prev != m[1] {
				t.Errorf("%s: FROM %s, but another template pins %s", n, m[1], prev)
			}
			seen[p[1]] = m[1]
		}
	}
}

// TestPiFilesShared: pi-iot carries pi's agent dir and SETUP.md unchanged.
func TestPiFilesShared(t *testing.T) {
	err := fs.WalkDir(root.TemplatesFS, "templates/pi", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "templates/pi/")
		if rel == "Dockerfile" || rel == island.ConfigFile {
			return nil
		}
		if got, want := templateFile(t, "pi-iot", rel), templateFile(t, "pi", rel); got != want {
			t.Errorf("pi-iot/%s differs from pi/%s; make them the same", rel, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestTemplatesArePersonalFree: the templates are for anyone, so nothing in
// them names one person's machines, tailnet, tools or paths. The names are
// in the gitignored list ownersetup reads; without it this test skips.
func TestTemplatesArePersonalFree(t *testing.T) {
	m, err := ownersetup.Load(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		t.Skip("no " + ownersetup.File + ": the owner's names are not in this checkout")
	}
	err = fs.WalkDir(root.TemplatesFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		lines := []string{p}
		if !d.IsDir() {
			b, err := fs.ReadFile(root.TemplatesFS, p)
			if err != nil {
				return err
			}
			lines = append(lines, strings.Split(string(b), "\n")...)
		}
		for _, line := range lines {
			if got := m.Find(line); got != "" {
				t.Errorf("%s mentions %q", p, got)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestPiTemplateEndpoint renders the PI templates and checks that the URL PI
// calls goes to the route: same host, same port. Inside an island the client
// must use the route's host name, and the placeholder must be one that
// cannot resolve, so an unedited island fails at up, naming it.
func TestPiTemplateEndpoint(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	for _, n := range []string{"pi", "pi-iot"} {
		dir, err := island.New(root.TemplatesFS, "e-"+n, n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		s, err := island.LoadWith(dir, island.LoadOptions{})
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		var models struct {
			Providers map[string]struct {
				BaseURL string `json:"baseUrl"`
				Models  []struct {
					ID string `json:"id"`
				} `json:"models"`
			} `json:"providers"`
		}
		var settings struct {
			DefaultProvider string   `json:"defaultProvider"`
			DefaultModel    string   `json:"defaultModel"`
			Skills          []string `json:"skills"`
		}
		readJSON(t, filepath.Join(dir, "agent", "models.json"), &models)
		readJSON(t, filepath.Join(dir, "agent", "settings.json"), &settings)

		prov, ok := models.Providers[settings.DefaultProvider]
		if !ok {
			t.Fatalf("%s: defaultProvider %q is not in models.json", n, settings.DefaultProvider)
		}
		var ids []string
		for _, m := range prov.Models {
			ids = append(ids, m.ID)
		}
		if !strings.Contains(" "+strings.Join(ids, " ")+" ", " "+settings.DefaultModel+" ") {
			t.Errorf("%s: defaultModel %q is not among %v", n, settings.DefaultModel, ids)
		}
		u, err := url.Parse(prov.BaseURL)
		if err != nil {
			t.Fatal(err)
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		// PI calls a fixed name; the endpoint is the route's upstream alone,
		// a reserved .example name until the owner sets it.
		placeholder := ""
		for _, r := range s.Routes {
			if r.Host == u.Hostname() && strconv.Itoa(r.Port) == port {
				placeholder = r.Upstream
			}
		}
		if placeholder == "" {
			t.Fatalf("%s: PI calls %s, but no route with an upstream is %s:%s", n, prov.BaseURL, u.Hostname(), port)
		}
		ph, _, err := net.SplitHostPort(placeholder)
		if err != nil || !strings.HasSuffix(ph, ".example") {
			t.Errorf("%s: endpoint placeholder %q should be a reserved .example name with a port", n, placeholder)
		}
		if setup := island.Setup(dir); !strings.Contains(setup, placeholder) || !strings.Contains(setup, dir) {
			t.Errorf("%s: SETUP.md should name the placeholder and the island directory:\n%s", n, setup)
		}
		for _, want := range []string{"/opt/skills", "/opt/src"} {
			if !strings.Contains(strings.Join(settings.Skills, " "), want) {
				t.Errorf("%s: settings.json skills %v lacks %s, where island build puts skills and packages", n, settings.Skills, want)
			}
		}
	}
}

// TestTemplatesRender: every template renders, its island.json loads, and
// every JSON file in it parses.
func TestTemplatesRender(t *testing.T) {
	t.Setenv("ISLAND_HOME", t.TempDir())
	names, _ := island.Templates(root.TemplatesFS)
	for _, n := range names {
		dir, err := island.New(root.TemplatesFS, "r-"+n, n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if _, err := island.LoadWith(dir, island.LoadOptions{}); err != nil {
			t.Errorf("%s: %v", n, err)
		}
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(p) != ".json" {
				return err
			}
			var v any
			readJSON(t, p, &v)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if island.TemplateDescription(root.TemplatesFS, n) == "" {
			t.Errorf("%s: no description", n)
		}
	}
}

func readJSON(t *testing.T, p string, v any) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
}
