package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/island"
)

// runTemplates lists the user's templates and the built-ins, one per line:
// name, description, then source, which is "built-in" or the template's
// directory with $HOME shown as ~. The source is last so that a long path
// pushes nothing right, and is the line's last field. Lines are sorted by
// name, and a user template comes before the built-in it shadows, the order
// `new --from NAME` looks them up in.
func runTemplates(w io.Writer) error {
	names, err := island.Templates(root.TemplatesFS)
	if err != nil {
		return err
	}
	yours, err := island.UserTemplates(root.TemplatesFS)
	if err != nil {
		return err
	}
	shadowed := map[string]bool{}
	var all []*island.Template
	for _, t := range yours {
		all = append(all, t)
		shadowed[t.Name] = t.Shadows
	}
	for _, n := range names {
		t, err := island.BuiltinTemplate(root.TemplatesFS, n)
		if err != nil {
			return err
		}
		all = append(all, t)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Name < all[j].Name })

	nw := 8
	for _, t := range all {
		nw = max(nw, len(t.Name))
	}
	home, _ := os.UserHomeDir()
	for _, t := range all {
		desc := t.Description()
		switch {
		case t.Shadows:
			desc = "(shadows the built-in) " + desc
		case t.Builtin() && shadowed[t.Name]:
			desc = "(shadowed by yours) " + desc
		}
		fmt.Fprintf(w, "  %-*s %s  %s\n", nw, t.Name, desc, tilde(t.Source(), home))
	}
	return nil
}

// tilde shows p under home as ~/...
func tilde(p, home string) string {
	if home == "" || home == "/" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return p
}

// shadowNote is appended to `new`'s "created ... from template ..." line.
func shadowNote(t *island.Template) string {
	if t.Shadows {
		return fmt.Sprintf(" (yours; shadows the built-in %s)", t.Name)
	}
	return ""
}
