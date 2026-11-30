package island

import (
	"fmt"
	"os/exec"
	"strings"
)

// VMRuntime is the docker runtime that gives each session its own micro-VM on
// Linux: crun with libkrun, registered with the docker daemon as "krun"
// (the host's system configuration does this). libkrun's VMM
// runs inside the container's namespaces and proxies the guest's sockets
// through them, so the internal network and forwarders apply unchanged.
const VMRuntime = "krun"

// runtimeArgs are the docker run flags that select the island's isolation.
// Every container that stands in for a session, probes included, gets them,
// so `check` tests the boundary the session will actually have.
func (s *Island) runtimeArgs() ([]string, error) {
	if s.Isolation != "vm" {
		return nil, nil
	}
	out, err := docker("info", "--format", "{{json .Runtimes}}")
	if err != nil {
		return nil, err
	}
	if !strings.Contains(out, `"`+VMRuntime+`"`) {
		return nil, fmt.Errorf("isolation \"vm\" (from %s) needs the %q docker runtime, which this daemon does not have: "+
			"register crun built with libkrun as %q in the daemon's runtimes (`island doctor` shows what this machine has), "+
			"or choose the weaker boundary yourself with --isolation container", s.IsolationFrom, VMRuntime, VMRuntime)
	}
	// The open-files limit applies to libkrun's virtio-fs server on the host
	// side, which holds a host file descriptor for every file the guest has
	// open or recently looked up. Docker's default of 1024 runs out during an
	// ordinary `go build` ("too many open files" in the guest). The guest's
	// own limit is separate and stays at 1024.
	return []string{"--runtime", VMRuntime, "--ulimit", "nofile=65536:65536"}, nil
}

// dnsArgs are the resolver options for whichever container owns the
// session's network namespace: the sidecar, or the session itself without
// one. Docker refuses DNS options on a container that joins another's
// namespace, and gives it the owner's resolv.conf instead.
//
// use-vc makes glibc resolve over TCP. Under libkrun's socket proxy (TSI),
// glibc's UDP queries to docker's resolver at 127.0.0.11 never get an
// answer (EAI_AGAIN), though musl's do, which is why the probes, on an
// Alpine image, didn't notice. TCP to the same resolver works.
func (s *Island) dnsArgs() []string {
	if s.Isolation != "vm" {
		return nil
	}
	return []string{"--dns-option", "use-vc"}
}

// checkResolve resolves each route's name inside the session's own image,
// under the session's runtime and in its network (rt carries both). The probes run on the forwarder image, whose C
// library resolves differently, so they can pass while the session cannot
// resolve anything. An image without getent is reported, not failed.
func (s *Island) checkResolve(rt []string, host string) (bool, string) {
	args := append([]string{"run", "--rm"}, rt...)
	args = append(args, "--entrypoint", "getent", s.Image, "hosts", host)
	out, err := docker(args...)
	if err != nil {
		if strings.Contains(err.Error(), "executable file not found") {
			return true, "skipped: the image has no getent"
		}
		return false, "does not resolve in " + s.Image
	}
	return true, "resolves in " + s.Image + " to " + strings.Fields(out)[0]
}

// checkKernel proves a vm session gets its own kernel rather than the host's.
// Under runc a container reports the host's kernel release; under krun it
// reports libkrunfw's. A runtime that silently fell back to runc fails here.
func (s *Island) checkKernel(rt []string) (bool, string) {
	host, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return false, "cannot read the host kernel release: " + err.Error()
	}
	args := append([]string{"run", "--rm"}, rt...)
	args = append(args, "--entrypoint", "uname", forwarderRef(), "-r")
	guest, err := docker(args...)
	if err != nil {
		return false, err.Error()
	}
	h := strings.TrimSpace(string(host))
	if guest == h {
		return false, "guest kernel " + guest + " is the host's: not a VM"
	}
	return true, "guest kernel " + guest + ", host " + h
}
