package applecontainer

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// runBPF evaluates a seccomp filter on one syscall, the way the kernel's
// classic BPF does for the few instructions SessionFilter uses.
func runBPF(t *testing.T, prog []byte, arch, nr, arg0 uint32) uint32 {
	t.Helper()
	if len(prog)%8 != 0 {
		t.Fatalf("filter is %d bytes, not a whole number of instructions", len(prog))
	}
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[0:], nr)
	binary.LittleEndian.PutUint32(data[4:], arch)
	binary.LittleEndian.PutUint32(data[16:], arg0)
	var acc uint32
	n := len(prog) / 8
	for pc := 0; pc < n; pc++ {
		in := prog[pc*8:]
		code := binary.LittleEndian.Uint16(in)
		jt, jf := int(in[2]), int(in[3])
		k := binary.LittleEndian.Uint32(in[4:])
		switch code {
		case bpfLdWAbs:
			acc = binary.LittleEndian.Uint32(data[k:])
		case bpfJeqK:
			if acc == k {
				pc += jt
			} else {
				pc += jf
			}
		case bpfJgeK:
			if acc >= k {
				pc += jt
			} else {
				pc += jf
			}
		case bpfRetK:
			return k
		default:
			t.Fatalf("unexpected instruction %#x at %d", code, pc)
		}
	}
	t.Fatal("filter fell off its end")
	return 0
}

func TestSessionFilter(t *testing.T) {
	const afInet, afUnix = 2, 1
	for goarch, a := range seccompArches {
		f, err := SessionFilter(goarch)
		if err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			name           string
			arch, nr, arg0 uint32
			want           uint32
		}{
			{"vsock socket", a.audit, a.nrSocket, afVsock, retErrno | eacces},
			{"inet socket", a.audit, a.nrSocket, afInet, retAllow},
			{"unix socket", a.audit, a.nrSocket, afUnix, retAllow},
			{"io_uring_setup", a.audit, nrIoUringSetup, 0, retErrno | enosys},
			{"another syscall with 40 in arg0", a.audit, a.nrSocket + 1, afVsock, retAllow},
			{"foreign architecture", 0x40000028 /* AUDIT_ARCH_ARM */, a.nrSocket, afVsock, retKillProcess},
		}
		if a.x32 {
			cases = append(cases, struct {
				name           string
				arch, nr, arg0 uint32
				want           uint32
			}{"x32 socket", a.audit, x32Bit | a.nrSocket, afVsock, retKillProcess})
		}
		for _, c := range cases {
			if got := runBPF(t, f, c.arch, c.nr, c.arg0); got != c.want {
				t.Errorf("%s: %s: got %#x, want %#x", goarch, c.name, got, c.want)
			}
		}
	}
	if _, err := SessionFilter("riscv64"); err == nil {
		t.Error("an unknown architecture got a filter")
	}
}

func TestSessionFilterInstalled(t *testing.T) {
	if !strings.Contains(islandInit, "--seccomp-filter "+FilterPath+" --") {
		t.Error("island-init's final setpriv doesn't load the seccomp filter")
	}
	df, err := derivedDockerfile("x", imageConfig{User: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(df, "COPY session.bpf "+FilterPath+"\n") || !strings.Contains(df, "grep -q -- --seccomp-filter") {
		t.Errorf("Dockerfile doesn't install the filter or check setpriv supports it:\n%s", df)
	}
}

func TestVsockResult(t *testing.T) {
	for _, c := range []struct {
		session, control string
		ctlErr           error
		ok               bool
		verb             string
	}{
		{"no Permission denied", "ok", nil, true, "refused"},
		{"ok", "ok", nil, false, "allowed"},
		{"no Address family not supported by protocol", "ok", nil, false, "?"},
		{"no Permission denied", "no Address family not supported by protocol", nil, false, "?"},
		{"no Permission denied", "", errors.New("the unfiltered control run failed"), false, "?"},
		{"", "ok", nil, false, "?"},
	} {
		r := vsockResult(c.session, c.control, c.ctlErr)
		if r.ok != c.ok || r.verb != c.verb {
			t.Errorf("vsockResult(%q, %q, %v) = %v %q (%s), want %v %q", c.session, c.control, c.ctlErr, r.ok, r.verb, r.why, c.ok, c.verb)
		}
	}
}

func TestIoUringResult(t *testing.T) {
	for _, c := range []struct {
		session, control string
		ok               bool
		verb             string
	}{
		{"no Function not implemented", "no Bad address", true, "refused"},
		{"ok", "no Bad address", false, "allowed"},
		{"no Operation not permitted", "no Bad address", false, "?"},
		{"no Function not implemented", "no Function not implemented", false, "?"},
	} {
		r := ioUringResult(c.session, c.control, nil)
		if r.ok != c.ok || r.verb != c.verb {
			t.Errorf("ioUringResult(%q, %q) = %v %q (%s), want %v %q", c.session, c.control, r.ok, r.verb, r.why, c.ok, c.verb)
		}
	}
}
