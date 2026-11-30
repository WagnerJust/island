package applecontainer

import (
	"encoding/binary"
	"fmt"
)

// Why the session gets a seccomp filter.
//
// A Virtualization.framework guest can open vsock sockets to the Mac (CID 2),
// and nftables doesn't see vsock at all, so the firewall can't close it.
// `container`'s own agent in the guest needs vsock; the session doesn't. So
// islandInit's final setpriv loads this filter on the session process, after
// no-new-privs and the drop, and every process the session starts inherits
// it: socket(AF_VSOCK, ...) fails with EACCES.
//
// io_uring is refused too (io_uring_setup fails with ENOSYS, which runtimes
// such as libuv take as "fall back to plain syscalls"): IORING_OP_SOCKET
// creates sockets without the socket syscall, so it would walk past the
// filter. A syscall from any other architecture's table (AArch32 or x32
// compat) kills the process, since its numbers would mean different calls.
//
// The filter is classic BPF in the layout setpriv --seccomp-filter reads: an
// array of struct sock_filter in the guest's (little-endian) byte order.
// It's generated here rather than compiled in the image, so the image needs
// no compiler and the bytes are the same on every build.

// FilterPath is where the derived image keeps the session's filter.
const FilterPath = "/usr/local/lib/island/session.bpf"

const (
	afVsock = 40

	eacces = 13
	enosys = 38

	nrIoUringSetup = 425 // the same in every architecture's table since 5.1

	x32Bit = 0x40000000

	bpfLdWAbs = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJeqK   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfJgeK   = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	bpfRetK   = 0x06 // BPF_RET | BPF_K

	retKillProcess = 0x80000000
	retErrno       = 0x00050000
	retAllow       = 0x7fff0000

	// struct seccomp_data offsets: nr, arch, then args[0]'s low 32 bits on
	// a little-endian machine. socket()'s domain is an int, and the kernel
	// reads only those 32 bits of it.
	offNr   = 0
	offArch = 4
	offArg0 = 16
)

// seccompArch is what the filter needs to know about one architecture.
type seccompArch struct {
	audit    uint32 // AUDIT_ARCH_*
	nrSocket uint32
	x32      bool // syscall numbers with x32Bit set are another ABI
}

var seccompArches = map[string]seccompArch{
	"arm64": {audit: 0xC00000B7, nrSocket: 198},
	"amd64": {audit: 0xC000003E, nrSocket: 41, x32: true},
}

type sockFilter struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

// SessionFilter is the seccomp filter a session runs under on goarch.
func SessionFilter(goarch string) ([]byte, error) {
	a, ok := seccompArches[goarch]
	if !ok {
		return nil, fmt.Errorf("no seccomp filter for linux/%s", goarch)
	}
	// Return instructions sit at the end; jumps to them are relative to the
	// next instruction, so each is computed from its distance there.
	var p []sockFilter
	const (
		lAllow = iota
		lEacces
		lEnosys
		lKill
	)
	type fix struct {
		at   int
		jt   bool // which branch to patch
		dest int
	}
	var fixes []fix
	jump := func(code uint16, k uint32, jt, jf int) {
		// jt/jf: -1 falls through, otherwise a label.
		at := len(p)
		p = append(p, sockFilter{code: code, k: k})
		if jt >= 0 {
			fixes = append(fixes, fix{at, true, jt})
		}
		if jf >= 0 {
			fixes = append(fixes, fix{at, false, jf})
		}
	}
	load := func(off uint32) { p = append(p, sockFilter{code: bpfLdWAbs, k: off}) }

	load(offArch)
	jump(bpfJeqK, a.audit, -1, lKill)
	load(offNr)
	if a.x32 {
		jump(bpfJgeK, x32Bit, lKill, -1)
	}
	jump(bpfJeqK, nrIoUringSetup, lEnosys, -1)
	jump(bpfJeqK, a.nrSocket, -1, lAllow)
	load(offArg0)
	jump(bpfJeqK, afVsock, lEacces, lAllow)

	labels := map[int]int{}
	for _, r := range []struct {
		label int
		k     uint32
	}{
		{lAllow, retAllow},
		{lEacces, retErrno | eacces},
		{lEnosys, retErrno | enosys},
		{lKill, retKillProcess},
	} {
		labels[r.label] = len(p)
		p = append(p, sockFilter{code: bpfRetK, k: r.k})
	}
	for _, f := range fixes {
		d := labels[f.dest] - f.at - 1
		if d < 0 || d > 255 {
			return nil, fmt.Errorf("seccomp filter: jump of %d out of range", d)
		}
		if f.jt {
			p[f.at].jt = uint8(d)
		} else {
			p[f.at].jf = uint8(d)
		}
	}

	b := make([]byte, 0, 8*len(p))
	for _, in := range p {
		b = binary.LittleEndian.AppendUint16(b, in.code)
		b = append(b, in.jt, in.jf)
		b = binary.LittleEndian.AppendUint32(b, in.k)
	}
	return b, nil
}
