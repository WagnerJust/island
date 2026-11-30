package applecontainer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strings"
)

// Why the firewall is inside the guest.
//
// An `--internal` network in Apple's `container` is a vmnet host-only
// network. It doesn't forward to the internet or to other hosts, but it does
// deliver to the Mac's own IP stack, and the Mac accepts on every address it
// owns: the network's gateway, its LAN address, any VPN address. Every
// Mac service bound to a wildcard address, Apple's own among them, is then
// open to the island. Closing that from the Mac needs pf and sudo.
//
// So each session VM starts as root under islandInit, which loads the
// ruleset below and then drops to the image's user with no capabilities and
// no-new-privs before exec'ing the session. The session can't change or
// flush the rules: that needs CAP_NET_ADMIN, which is gone from every
// capability set, bounding set included, and no-new-privs stops a setuid
// binary bringing it back.
//
// The weak spot, accepted: the rules live in the guest kernel. A guest
// kernel exploit can flush them, and then the guest reaches the Mac's
// services (not the internet: the network still has no route out). On
// docker, the same exploit lands in Docker Desktop's VM instead.

// Forwarder is a route host's forwarder as a session sees it: its address on
// the island network and the ports it listens on.
type Forwarder struct {
	Host  string
	IP    string
	Ports []int
}

// Ruleset is the nftables ruleset a session gets, on one line so it fits in
// an environment variable (on one line, nft needs "};" after each chain). Output: loopback, replies, and new TCP
// connections to each forwarder's address and ports, nothing else; the
// gateway (the Mac) and IPv6 beyond loopback fall to the final reject.
// Input: loopback and replies only. Reject rather than drop, so a client that
// strays fails at once instead of hanging.
func Ruleset(fwds []Forwarder) (string, error) {
	var allow []string
	for _, f := range fwds {
		ip := net.ParseIP(f.IP)
		if ip == nil || ip.To4() == nil {
			return "", fmt.Errorf("forwarder for %s: %q is not an IPv4 address", f.Host, f.IP)
		}
		if len(f.Ports) == 0 {
			return "", fmt.Errorf("forwarder for %s has no ports", f.Host)
		}
		ports := make([]string, len(f.Ports))
		for i, p := range f.Ports {
			if p < 1 || p > 65535 {
				return "", fmt.Errorf("forwarder for %s: bad port %d", f.Host, p)
			}
			ports[i] = fmt.Sprint(p)
		}
		set := ports[0]
		if len(ports) > 1 {
			set = "{ " + strings.Join(ports, ", ") + " }"
		}
		// Log each new connection by its source address and port, which
		// the forwarder's log carries too: that names its session exactly.
		allow = append(allow,
			fmt.Sprintf(`ip daddr %s tcp dport %s ct state new meta skuid != 0 limit rate 20/second burst 40 packets log prefix "%s" flags skuid;`, ip.To4(), set, allowPrefix),
			fmt.Sprintf("ip daddr %s tcp dport %s accept;", ip.To4(), set))
	}
	return strings.Join([]string{
		"flush ruleset;",
		"table inet island {",
		"chain output { type filter hook output priority 0; policy drop;",
		"oif lo accept;",
		"ct state established,related accept;",
		strings.Join(allow, " "),
		// Log what's about to be refused, for `island logs`: packets from a
		// process's socket only, not the guest kernel's own (IPv6 neighbour
		// discovery), and root's processes here are island-init's. Rate-
		// limited so a flood can't fill the kernel log; beyond the limit
		// attempts are still refused, just not logged.
		`meta skuid != 0 limit rate 20/second burst 40 packets log prefix "` + logPrefix + `" flags skuid;`,
		"meta l4proto tcp reject with tcp reset;",
		"reject; };",
		"chain input { type filter hook input priority 0; policy drop;",
		"iif lo accept;",
		"ct state established,related accept; };",
		"chain forward { type filter hook forward priority 0; policy drop; };",
		"}",
	}, " "), nil
}

// HostsEntries is what islandInit appends to /etc/hosts: each route host at
// its forwarder, so clients keep their URLs and TLS still verifies. Apple's
// `container` has no DNS on internal networks, and its network aliases need a
// DNS domain configured with sudo, so /etc/hosts stands in for docker's
// aliases. Comma-separated "ip name" pairs.
func HostsEntries(fwds []Forwarder) string {
	var es []string
	for _, f := range fwds {
		es = append(es, f.IP+" "+f.Host)
	}
	sort.Strings(es)
	return strings.Join(es, ",")
}

// islandInit is the derived image's entrypoint. It runs as root with
// CAP_NET_ADMIN, CAP_SETUID, CAP_SETGID and CAP_SETPCAP only, and gives all
// of them up before the session runs. If any step fails it exits, so a
// session never starts without its rules.
const islandInit = `#!/bin/sh
# island-init: installed by island for isolation "vm" on Apple container.
# Loads the session's firewall, writes its route names into /etc/hosts, then
# drops to the image's user with no capabilities, no-new-privs and a seccomp
# filter that refuses vsock, and execs the session. Inputs: ISLAND_NFT (the ruleset), ISLAND_HOSTS ("ip name"
# pairs, comma-separated), ISLAND_CWD (the session's directory),
# ISLAND_LOG (where the session's record file is mounted), and
# ISLAND_USER and ISLAND_WORKDIR (the image's USER and WORKDIR, baked in
# at build).
set -eu
die() { echo "island-init: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "must start as root"
[ -n "${ISLAND_NFT:-}" ] || die "no firewall rules (ISLAND_NFT is empty)"
[ -n "${ISLAND_USER:-}" ] || die "no session user (ISLAND_USER is empty)"

printf '%s\n' "$ISLAND_NFT" | /usr/sbin/nft -f - || die "loading the firewall failed"
/usr/sbin/nft list chain inet island output >/dev/null || die "the firewall did not load"

if [ -n "${ISLAND_HOSTS:-}" ]; then
  printf '%s\n' "$ISLAND_HOSTS" | tr ',' '\n' >> /etc/hosts
fi
echo '# no DNS in an island: route names are in /etc/hosts' > /etc/resolv.conf

u=${ISLAND_USER%%:*}
g=
case "$ISLAND_USER" in *:*) g=${ISLAND_USER#*:} ;; esac
case "$u" in
  ''|*[!0-9]*) uid=$(id -u "$u") || die "no user $u in the image" ;;
  *) uid=$u ;;
esac
case "$g" in
  '') gid=$(getent passwd "$uid" | cut -d: -f4); [ -n "$gid" ] || gid=$uid ;;
  *[!0-9]*) gid=$(getent group "$g" | cut -d: -f3); [ -n "$gid" ] || die "no group $g in the image" ;;
  *) gid=$g ;;
esac
[ "$uid" != 0 ] || die "the image's user is root; a session must not keep root"
groups=--clear-groups
if getent passwd "$uid" >/dev/null; then groups=--init-groups; fi
# The VM starts as root, so HOME is root's unless the image set one.
if [ "${HOME:-/root}" = /root ]; then
  home=$(getent passwd "$uid" | cut -d: -f6)
  export HOME="${home:-/}"
fi

# The record file: a start record, then the firewall's blocked attempts,
# copied from the kernel log by a logger that runs as root without any
# capability, so the session user can't kill it. The logger keeps the file
# open, and the share it came through is unmounted before the drop, so the
# session can't see the file, let alone change it: what it finds at that
# path is the empty, root-owned placeholder underneath.
logger=
if [ -n "${ISLAND_LOG:-}" ]; then
  [ -f "$ISLAND_LOG" ] || die "no record file at $ISLAND_LOG"
  exec 3>>"$ISLAND_LOG" || die "can't open $ISLAND_LOG"
  now() { date -u +%Y-%m-%dT%H:%M:%S.%NZ; }
  host=$(cat /proc/sys/kernel/hostname)
  addr=$(awk -v h="$host" '$2 == h { print $1; exit }' /etc/hosts)
  printf 'start %s %s %s\n' "$(now)" "$host" "${addr:--}" >&3
  /usr/bin/setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all --no-new-privs -- /bin/sh -c '
    now() { date -u +%Y-%m-%dT%H:%M:%S.%NZ; }
    cat /dev/kmsg | while IFS= read -r l; do
      case "$l" in
        *"island-block "*) printf "block %s %s\n" "$(now)" "${l#*;}" >&3 ;;
        *"island-allow "*) printf "allow %s %s\n" "$(now)" "${l#*;}" >&3 ;;
        *"island-flush"*) printf "end %s\n" "$(now)" >&3; break ;;
      esac
    done' </dev/null >/dev/null 2>&1 &
  logger=$!
  umount -l "$ISLAND_LOG" || die "can't unmount the record file's share"
  if grep -q " $ISLAND_LOG " /proc/self/mountinfo; then die "the record file's share is still mounted"; fi
  exec 3>&-
fi

# The working directory is entered after the drop, as the session user:
# root here has no CAP_DAC_READ_SEARCH, so it can't enter a 0700 home, and
# the user's own permissions are the ones that should decide.
dir=${ISLAND_CWD:-${ISLAND_WORKDIR:-/}}
unset ISLAND_NFT ISLAND_HOSTS ISLAND_USER ISLAND_CWD ISLAND_WORKDIR ISLAND_LOG
# The seccomp filter (seccomp.go) goes on last, after no-new-privs: the
# session and everything it starts can't create vsock sockets to the Mac.
[ -s /usr/local/lib/island/session.bpf ] || die "no seccomp filter in the image"
set -- /usr/bin/setpriv --reuid="$uid" --regid="$gid" "$groups" \
  --bounding-set=-all --inh-caps=-all --ambient-caps=-all --no-new-privs \
  --seccomp-filter /usr/local/lib/island/session.bpf -- \
  /bin/sh -c 'cd -- "$0" || exit 125
    # The waiter below starts the session with "&", and a shell without job
    # control starts such a command with SIGINT and SIGQUIT ignored. That is
    # inherited: ^C in a session shell then interrupts nothing. A shell
    # cannot un-ignore what it was started with, so env (coreutils 8.31+)
    # does; where env cannot, the session runs as before.
    if env --default-signal=INT,QUIT true 2>/dev/null; then
      exec env --default-signal=INT,QUIT "$@"
    fi
    exec "$@"' "$dir" "$@"
[ -n "$logger" ] || exec "$@"

# With a logger, the session runs as a child, so that when it ends the
# logger can catch up before the VM stops: the VM stops the moment its main
# process exits, which lost the last attempts. This process waits, as root
# with only the capabilities it needs (starting the session, forwarding a
# stop to it). It writes a marker to the kernel log, which only root can,
# and the logger exits on reaching it.
exec /usr/bin/setpriv --bounding-set=-all,+setuid,+setgid,+setpcap,+kill --inh-caps=-all --ambient-caps=-all -- /bin/sh -c '
  logger=$1; shift
  trap : INT QUIT HUP
  trap "kill -TERM \$child 2>/dev/null" TERM
  exec 5<&0
  "$@" 0<&5 5<&- &
  child=$!
  exec 5<&-
  while :; do
    wait "$child"; rc=$?
    kill -0 "$child" 2>/dev/null || break
  done
  echo island-flush > /dev/kmsg; echo island-flush > /dev/kmsg
  i=0; while kill -0 "$logger" 2>/dev/null && [ $i -lt 40 ]; do sleep 0.05; i=$((i + 1)); done
  exit $rc' island-wait "$logger" "$@"
`

// initCaps are the capabilities islandInit needs, and all a session VM
// starts with: the firewall, unmounting the log share, the uid and gid
// change, emptying the bounding set, and the waiter forwarding a stop to
// the session.
var initCaps = []string{"CAP_NET_ADMIN", "CAP_SYS_ADMIN", "CAP_SETUID", "CAP_SETGID", "CAP_SETPCAP", "CAP_KILL"}

// logPrefix and allowPrefix mark the firewall's kernel log lines.
const (
	logPrefix   = "island-block "
	allowPrefix = "island-allow "
)

// LogMount is where a session's record file is mounted for islandInit,
// which opens it and unmounts the share before the drop.
const LogMount = "/run/island/log"

// initVersion identifies islandInit and the session's seccomp filter, so a
// session refuses an image built with a different one of either.
func initVersion() string {
	h := sha256.New()
	h.Write([]byte(islandInit))
	for _, a := range []string{"arm64", "amd64"} {
		f, _ := SessionFilter(a)
		h.Write(f)
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}
