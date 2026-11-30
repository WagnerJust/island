package island

// Downloads for `island add` and `island build`: checked against a pinned
// sha256 and cached by it, and GitHub's API for turning a release, repo or
// folder link into the files to pin.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// These are variables so tests can point them at a local server.
var (
	githubAPI      = "https://api.github.com"
	githubCodeload = "https://codeload.github.com"
	httpClient     = &http.Client{Timeout: 15 * time.Minute}
)

// A generic client name: nothing about the user goes to GitHub.
const userAgent = "island"

// downloadDir is where downloads are cached, named by their sha256.
func downloadDir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	d = filepath.Join(d, "island", "downloads")
	return d, os.MkdirAll(d, 0o755)
}

// Fetch returns a local copy of url whose sha256 is want, from the cache or
// downloaded. An empty want takes whatever comes, for `add` to pin. It
// returns the file's path and its sha256.
func Fetch(url, want string) (string, string, error) {
	dir, err := downloadDir()
	if err != nil {
		return "", "", err
	}
	if want != "" {
		p := filepath.Join(dir, want)
		if got, err := fileSHA256(p); err == nil && got == want {
			return p, want, nil
		}
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	tmp, err := os.CreateTemp(dir, "part-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return "", "", fmt.Errorf("download %s: %w", url, err)
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && got != want {
		return "", "", fmt.Errorf("download %s: sha256 is %s, but tools.json pins %s. The file changed upstream; if that's expected, add it again", url, got, want)
	}
	p := filepath.Join(dir, got)
	if err := os.Rename(tmp.Name(), p); err != nil {
		return "", "", err
	}
	return p, got, nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func githubGet(path, accept string, v any) error {
	req, err := http.NewRequest("GET", githubAPI+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("github %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		var e struct{ Message string }
		if json.Unmarshal(body, &e) == nil && e.Message != "" {
			msg = e.Message
		}
		return fmt.Errorf("github %s: %s: %s", path, resp.Status, msg)
	}
	if s, ok := v.(*string); ok {
		*s = strings.TrimSpace(string(body))
		return nil
	}
	return json.Unmarshal(body, v)
}

type ghAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // "sha256:…", on assets uploaded since 2025
}

type ghRelease struct {
	Tag    string    `json:"tag_name"`
	Assets []ghAsset `json:"assets"`
}

func githubRelease(repo, tag string) (*ghRelease, error) {
	path := "/repos/" + repo + "/releases/latest"
	if tag != "" {
		path = "/repos/" + repo + "/releases/tags/" + tag
	}
	var r ghRelease
	if err := githubGet(path, "application/vnd.github+json", &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// githubCommit resolves a branch, tag or commit (or HEAD, the default
// branch) to a full commit sha.
func githubCommit(repo, ref string) (string, error) {
	var sha string
	if err := githubGet("/repos/"+repo+"/commits/"+ref, "application/vnd.github.sha", &sha); err != nil {
		return "", err
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
		return "", fmt.Errorf("github: %s@%s didn't resolve to a commit", repo, ref)
	}
	return sha, nil
}

// archTokens name each architecture in release asset names, and the 32-bit
// and other ones a name must not mention.
var (
	archTokens = map[string][]string{
		"amd64": {"x86_64", "x86-64", "amd64", "x64"},
		"arm64": {"aarch64", "arm64", "armv8"},
	}
	otherArch = []string{"i386", "i686", "386", "x86_32", "armv7", "armv6", "armhf", "armel", "arm32",
		"mips", "ppc64", "powerpc", "s390x", "riscv", "loong", "sparc"}
	otherOS = []string{"darwin", "macos", "apple", "osx", "windows", "win32", "win64", "freebsd",
		"netbsd", "openbsd", "dragonfly", "illumos", "solaris", "android", "ios", "plan9", "aix"}
	notBinary = regexp.MustCompile(`(?i)(\.(sha\d*|sha\d+sum|md5|sig|asc|pem|crt|cert|sbom|spdx|json|txt|yml|yaml|deb|rpm|apk|msi|exe|dmg|pkg|snap|flatpak|appimage|blockmap|jsonl|bundle)$|checksum|sbom|provenance|attestation|(^|[-_.])(source|src)([-_.]|$))`)
)

// token reports whether name contains tok as a word: not inside a longer
// run of letters or digits ("x64" not in "x642", "arm64" not in "farm64").
func token(name, tok string) bool {
	for i := 0; ; {
		j := strings.Index(name[i:], tok)
		if j < 0 {
			return false
		}
		j += i
		before := j == 0 || !isAlnum(name[j-1])
		k := j + len(tok)
		after := k == len(name) || !isAlnum(name[k])
		if before && after {
			return true
		}
		i = j + 1
	}
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// pickAsset chooses the release asset for arch on Linux, or "" if none fits.
// It must name arch, not name another OS or architecture, and not be a
// checksum, signature or distro package. Among those, a static or musl build
// beats a glibc one, a name that says linux beats one that doesn't, and a
// tar.gz beats a zip beats a bare binary.
func pickAsset(assets []ghAsset, arch string) (ghAsset, []string) {
	type cand struct {
		a     ghAsset
		score int
	}
	var cs []cand
	for _, a := range assets {
		n := strings.ToLower(a.Name)
		if notBinary.MatchString(n) {
			continue
		}
		ok := false
		for _, t := range archTokens[arch] {
			ok = ok || token(n, t)
		}
		for other, ts := range archTokens {
			if other == arch {
				continue
			}
			for _, t := range ts {
				if token(n, t) {
					ok = false
				}
			}
		}
		for _, t := range append(append([]string{}, otherArch...), otherOS...) {
			if token(n, t) {
				ok = false
			}
		}
		if !ok {
			continue
		}
		s := 0
		if token(n, "linux") {
			s += 8
		}
		if token(n, "musl") || token(n, "static") {
			s += 4
		}
		switch kind(n) {
		case "tgz":
			s += 3
		case "zip", "txz":
			s += 2
		case "raw", "gz":
			s += 1
		}
		cs = append(cs, cand{a, s})
	}
	if len(cs) == 0 {
		return ghAsset{}, nil
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].a.Name < cs[j].a.Name
	})
	var also []string
	for _, c := range cs[1:] {
		also = append(also, c.a.Name)
	}
	return cs[0].a, also
}

// counterpart finds the asset for arch that a hand-picked asset for another
// architecture implies: the same name with the architecture swapped.
func counterpart(assets []ghAsset, picked, arch string) (ghAsset, bool) {
	n := picked
	for _, from := range archTokens {
		for _, f := range from {
			for _, to := range archTokens[arch] {
				if !strings.Contains(strings.ToLower(n), f) {
					continue
				}
				i := strings.Index(strings.ToLower(n), f)
				cand := n[:i] + to + n[i+len(f):]
				for _, a := range assets {
					if a.Name == cand {
						return a, true
					}
				}
			}
		}
	}
	return ghAsset{}, false
}
