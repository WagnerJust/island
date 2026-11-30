package island

import (
	"os"
	"strconv"
)

// zombie reports whether pid has exited and not yet been reaped. It says
// no when it can't tell, so a refresher waits, as it did before.
func zombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	st := procState(string(b))
	return st == 'Z' || st == 'X' || st == 'x'
}
