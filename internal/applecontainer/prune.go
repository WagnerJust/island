package applecontainer

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// pruneCLI runs container for pruneBases. A variable so tests can fake it.
var pruneCLI = cli

// pruneBases removes the island's base tags (island-vm-base/<key>:<digest>,
// key being its ImageKey) other than the ones in keep. build calls it only after a derive that
// succeeded, with the base it just derived from; every build tags a new
// base, and nothing else ever removes the old ones.
//
// The only image built on an island's base is its derived image,
// island-vm/<key>, which names its base in a label, so once that image is
// rebuilt on the new base no image uses the old ones. Removing a tag
// removes a name; layers another image still references stay.
//
// Pruning is housekeeping: when it fails the build has still succeeded, so
// it warns and returns.
func pruneBases(s *island.Island, keep ...string) {
	out, err := pruneCLI("image", "list", "--format", "json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: not removing old %s bases: %v\n", s.Name, err)
		return
	}
	refs, err := imageRefs(out)
	if err == nil {
		refs, err = staleBases(s.ImageKey(), refs, keep)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "island: warning: not removing old %s bases: %v\n", s.Name, err)
		return
	}
	for _, r := range refs {
		if _, err := pruneCLI("image", "rm", r); err != nil {
			fmt.Fprintf(os.Stderr, "island: warning: removing old base %s: %v\n", r, err)
			continue
		}
		fmt.Fprintf(os.Stderr, "island: removed %s, an old base no image uses\n", r)
	}
}

// imageRefs reads the references out of `container image list --format
// json`: a list of objects naming the image in "reference" or "name", at
// the top level or under "configuration" (the shape `image inspect` has).
func imageRefs(out string) ([]string, error) {
	var list []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("container image list: %w", err)
	}
	var refs []string
	for _, im := range list {
		if r := refField(im); r != "" {
			refs = append(refs, r)
			continue
		}
		var cfg map[string]json.RawMessage
		if json.Unmarshal(im["configuration"], &cfg) == nil {
			if r := refField(cfg); r != "" {
				refs = append(refs, r)
			}
		}
	}
	return refs, nil
}

func refField(m map[string]json.RawMessage) string {
	for _, k := range []string{"reference", "name"} {
		var v string
		if json.Unmarshal(m[k], &v) == nil && v != "" {
			return v
		}
	}
	return ""
}

// staleBases picks, from the references the image store lists, the base
// tags of island name that keep doesn't name. It refuses to pick anything
// unless the store lists one of keep: a list that doesn't show the base
// just built is a list this code doesn't understand, and guessing from it
// could remove the base the current image depends on.
//
// A base tag is exactly island-vm-base/<name>:<hex>, as baseTag makes it,
// so another island's bases (island-vm-base/<name>-x) and any tag a person
// made by hand are left alone. References are compared with a registry
// prefix (docker.io/) removed, since the store may list them normalized.
func staleBases(name string, refs, keep []string) ([]string, error) {
	kept := map[string]bool{}
	for _, k := range keep {
		if k != "" {
			kept[normalRef(k)] = true
		}
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("no current base given")
	}
	repo := "island-vm-base/" + name
	seen, stale := false, map[string]bool{}
	for _, r := range refs {
		n := normalRef(r)
		if kept[n] {
			seen = true
			continue
		}
		path, tag, ok := strings.Cut(n, ":")
		if ok && path == repo && isHex(tag) {
			stale[r] = true
		}
	}
	if !seen {
		return nil, fmt.Errorf("container image list doesn't show the current base (%s)", strings.Join(keep, ", "))
	}
	out := make([]string, 0, len(stale))
	for r := range stale {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

// normalRef drops a registry host and a digest from an image reference.
func normalRef(r string) string {
	r, _, _ = strings.Cut(r, "@")
	if first, rest, ok := strings.Cut(r, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r = rest
	}
	return r
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
