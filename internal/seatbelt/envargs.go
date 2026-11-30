package seatbelt

import (
	"os"
	"strings"

	"github.com/WagnerJust/island/internal/island"
)

// argsEnv is env for Args, which prints the command line. A passEnv value
// came from this shell's environment, and may be a secret, so it is printed
// as a reference to that variable (K="$K"), which a shell expands when the
// line is run, as docker's `-e K` does, rather than as the value itself.
func argsEnv(s *island.Island, cwd, tmp, proxy string) []string {
	passed := map[string]bool{}
	for _, k := range s.PassEnv {
		if _, ok := os.LookupEnv(k); ok {
			passed[k] = true
		}
	}
	out := env(s, cwd, tmp, proxy)
	for i, kv := range out {
		k, _, _ := strings.Cut(kv, "=")
		if passed[k] {
			out[i] = k + `="$` + k + `"`
		} else {
			out[i] = quoteEnv(kv)
		}
	}
	return out
}
