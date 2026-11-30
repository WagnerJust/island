package island

import "syscall"

// zombie reports whether pid has exited and not yet been reaped. It says
// no when it can't tell, so a refresher waits, as it did before.
//
// The stdlib has no kinfo_proc on darwin (that is x/sys), and its exported
// Syscall6 is a raw trap that bypasses libc, which Apple doesn't support.
// kqueue goes through libc: attaching EVFILT_PROC to a pid that has exited
// fails with ESRCH even while it is a zombie, and one that is running has
// no event pending. A NOTE_EXIT, were the attach ever to succeed for an
// exited process, means the same.
func zombie(pid int) bool {
	kq, err := syscall.Kqueue()
	if err != nil {
		return false
	}
	defer syscall.Close(kq)
	change := []syscall.Kevent_t{{
		Ident: uint64(pid), Filter: syscall.EVFILT_PROC,
		Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT,
	}}
	ev := make([]syscall.Kevent_t, 1)
	n, err := syscall.Kevent(kq, change, ev, &syscall.Timespec{})
	if err == syscall.ESRCH {
		return true
	}
	if err != nil || n == 0 {
		return false
	}
	if ev[0].Flags&syscall.EV_ERROR != 0 {
		return syscall.Errno(ev[0].Data) == syscall.ESRCH
	}
	return ev[0].Fflags&syscall.NOTE_EXIT != 0
}
