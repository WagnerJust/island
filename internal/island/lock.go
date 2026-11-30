package island

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// LockForwarders takes the lock on the island's forwarders under its
// engine, so that up and the refreshers of several sessions never recreate
// the same forwarder at once. It blocks until the lock is free and returns
// its release. The lock is an flock on a file in the state dir, so it is
// released if its holder dies.
//
// Within one process it is reentrant: a refresher holds it while calling
// up, which takes it too. It is meant for nested use on one goroutine, not
// to exclude goroutines from each other.
func (s *Island) LockForwarders() (func(), error) {
	dir, err := s.StateDir()
	if err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(dir, "forwarders.lock"))
}

var (
	heldMu sync.Mutex
	held   = map[string]*heldLock{}
)

type heldLock struct {
	f *os.File
	n int
}

func lockFile(path string) (func(), error) {
	heldMu.Lock()
	if h := held[path]; h != nil {
		h.n++
		heldMu.Unlock()
		return func() { release(path) }, nil
	}
	heldMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	heldMu.Lock()
	held[path] = &heldLock{f: f, n: 1}
	heldMu.Unlock()
	return func() { release(path) }, nil
}

func release(path string) {
	heldMu.Lock()
	defer heldMu.Unlock()
	h := held[path]
	if h == nil {
		return
	}
	if h.n--; h.n > 0 {
		return
	}
	delete(held, path)
	syscall.Flock(int(h.f.Fd()), syscall.LOCK_UN)
	h.f.Close()
}
