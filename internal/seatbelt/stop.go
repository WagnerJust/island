package seatbelt

import (
	"fmt"
	"strconv"
	"syscall"
	"time"

	"github.com/WagnerJust/island/internal/island"
)

// Stop ends a seatbelt session. Its ID is the `island run` process, which
// forwards SIGTERM to the command and cleans up its proxy and record. If it
// hasn't exited after 10 seconds it gets SIGKILL, and Sessions reaps the
// record.
func (backend) Stop(sess island.Session) error {
	pid, err := strconv.Atoi(sess.ID)
	if err != nil || pid <= 1 {
		return fmt.Errorf("seatbelt session id %q isn't a pid", sess.ID)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stopping %d: %w", pid, err)
	}
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}
