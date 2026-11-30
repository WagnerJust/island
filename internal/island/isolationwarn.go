package island

import (
	"fmt"
	"io"
)

// IsolationWarning is the line `island run` and `island shell` print before
// a session whose isolation is weaker than vm, so that a weaker boundary is a
// choice someone can see rather than a default nobody noticed. It is "" for
// vm.
func (s *Island) IsolationWarning() string {
	var what string
	switch s.Isolation {
	case "vm":
		return ""
	case "container":
		what = "shares this host's kernel, so a kernel exploit escapes it"
	case "seatbelt":
		what = "is a host process under a Seatbelt profile, with no kernel or mount boundary of its own"
	default:
		what = "is not a vm"
	}
	from := s.IsolationFrom
	if from == "" {
		from = "unknown"
	}
	return fmt.Sprintf("island: warning: isolation %s (from %s): this session %s; vm is the stronger boundary",
		s.Isolation, from, what)
}

// WarnIsolation writes IsolationWarning to w, if there is one.
func (s *Island) WarnIsolation(w io.Writer) {
	if msg := s.IsolationWarning(); msg != "" {
		fmt.Fprintln(w, msg)
	}
}
