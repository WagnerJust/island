# ADR 0008: http routes, which keep a secret outside the session

- **Status:** accepted (2026-11-21). Unit-tested only: no forwarder has run
  in a container, and no `check` has passed with an http route on any host.
- **Date:** 2026-11-21

## Context

Every route is a forwarder that passes raw TCP through (ADR 0002). TLS is
end to end, so the forwarder can't add credentials. A session that calls an
authenticated API, typically a model API, has to hold the key itself, where
anything running in the session, including a model following injected
instructions, can read it and send it out through any route that accepts
data.

What runs as a forwarder today: docker runs `alpine/socat` by digest, one
container per route. Apple `container` runs the same image, one VM per route
host, all its ports in one `sh -c`. Seatbelt has no forwarder: an HTTP proxy
in the `island` process tunnels CONNECTs. None is a program island controls,
except seatbelt's proxy. The `island` binary is darwin on the Mac. Forwarder
containers are linux.

Alternatives considered:

- **A shared HTTP proxy for every route.** Rejected for the reason ADR 0002
  gives: it only works for clients that honour proxy settings. It would also
  change every route, and pass-through must stay as it is.
- **Building a forwarder image per host from source, in a golang image.**
  That needs a golang image pinned by digest, a second toolchain in the
  boundary, and a build on each host. Rejected for cross-compiling.
- **The forwarder on the host, reached through a socat forwarder.** It would
  need a host daemon with its own lifetime, outside the forwarder
  containers' `--restart`, and on Linux a host port reachable from docker's
  bridge.
- **The secret in the forwarder's environment.** `docker inspect` prints it,
  and so does anything that logs container configs. Rejected for a file.
- **One CA per island.** Adding a route host would mean either a CA without
  name constraints, or a new CA that sessions already running don't trust.
  Rejected for one CA per route host.

## Decision

### Configuration

A route takes `"type": "http"` and an `inject`, which names a header and
where its value comes from on the host:

```json
{"host": "api.anthropic.com", "port": 443, "type": "http",
 "inject": {"header": "x-api-key", "file": "~/.config/island-secrets/anthropic"}}
```

`file` is a host path, absolute or `~/`. `env` is a variable set wherever
`island` brings the route up. `prefix` goes before the value, as in
`"Bearer "`. A literal value can't be written: there is no key for one, and
unknown keys are an error. `type` defaults to `tcp`, pass-through, unchanged.
`inject` without `type: http` is an error. So is an `env` that is also in
`passEnv`, a header that frames or routes the request (`Host`,
`Content-Length`, hop-by-hop), and setting `NODE_EXTRA_CA_CERTS` or
`ISLAND_HTTP_CA` alongside an http route. A dummy value under the same name in
`env` is allowed: it is how a client that insists on a key gets one, and the
forwarder replaces the header it sends.

### The forwarder

`internal/httpfwd`, stdlib only, imports nothing else from island. For one
route, it:

- serves the route's host name over TLS, with a leaf certificate from that
  host's CA. It accepts only https, and only requests whose `Host` is the
  route (421 otherwise).
- runs the per-request hook `Config.Allow` (nil for now). Method and path
  rules go there later, and run before the secret is read.
- deletes every header of the injected name the session sent, in any case,
  from headers and trailers, then sets it to `prefix` + the secret.
- sends the request on its own TLS connection to the upstream address that
  was resolved on the host, verified against the route's host name. There
  is no option to skip verification, and a plaintext upstream fails. A
  failure returns 502, and the header never left.
- removes the header from the response, in case the upstream echoes it.
- logs one line per request (method, path without the query, status), never
  a header.

The secret is read from its file on every request. Rotating it on the host,
then any `up`, takes effect without recreating the forwarder.

### Per backend

- **docker** (`container`, and `vm` on Linux through krun): the forwarder is
  `ForwarderImage`, already pinned and pulled (run by its local tag,
  `ForwarderTag`, since `export` and `import`), with `--entrypoint` set to the
  httpfwd program. The program is cross-compiled for linux on the CLI's own
  architecture by `go generate ./internal/httpfwd` (`just build` and `just
  install` run it) and embedded in the binary. Docker Desktop on Apple
  silicon runs linux/arm64 and a Linux amd64 host linux/amd64, which matches the CLI
  each one builds. `up` writes it to the state dir as `httpfwd-<sha>` and
  mounts it read-only, so no image is built. Also read-only: the leaf and its
  key, the secret's copy, and the host's root certificates (`/etc/ssl/cert.pem`
  on macOS). It runs as the host user with a read-only root and no
  capabilities. It binds its port through
  `net.ipv4.ip_unprivileged_port_start=0`. It is on the internal network
  under the route's alias, then on the bridge, like a socat forwarder. A
  binary built without the program refuses http routes, saying how to build.
- **seatbelt**: the proxy is already Go in the `island` process. A CONNECT
  to an http route makes a verified TLS connection to the upstream first, as
  a tunnel dials first. Then it answers 200 and serves the connection with
  httpfwd in-process. A route marked http that wasn't set up is refused,
  never tunnelled. Absolute `http://` requests to it are refused. A secret
  from `env` is refused: the session runs as the same user, next to the
  process whose environment would hold it.
- **vm on macOS (Apple `container`)**: refused, by `specs`, which `up`, `run`,
  `args` and `check` all start from. Its forwarders are one VM per host with
  all ports in one shell. Its session images are derived and filtered. It
  would need its own forwarder command, mounts and session trust, none of
  which can be unit-tested. It is the next step, not a fallback: until it
  exists, an http route there is an error.

### The CA

One CA per route host, under `$XDG_STATE_HOME/island/<name>/<engine>/http/`
(0700), with `ca.key` at 0600. It is P-256, valid ten years, path length 0,
and name-constrained (critical) to that host, with every IP range excluded.
An IP route gets the reverse. The host signs a 397-day leaf and renews it
within 30 days of expiry. Only the leaf and its key go to the forwarder. The
CA key is never mounted anywhere, and `check` proves that under seatbelt.

Sessions trust the bundle of every http route host's CA, `ca-bundle.crt`
(0644, rewritten in place so a running session's mount sees a new route).
On docker it is mounted read-only at `/etc/island/http-ca.crt`; under
seatbelt it is copied into the session's temp dir. `NODE_EXTRA_CA_CERTS` and
`ISLAND_HTTP_CA` point at it. Node adds it to its roots. Nothing does that
portably for other clients. Python, curl and Go need the bundle passed
explicitly, or built into the image. A Go binary on macOS (seatbelt) verifies
through the keychain and ignores it, and this ADR never touches the
keychain.

The session can read the CA certificate. It is public material: with it, a
session can only verify the forwarder, which it already trusts. It can't
mint certificates. Copied elsewhere and trusted by mistake, the name
constraints still limit it to the one host.

### Where the secret is, and check

On the host it is in its source and in a 0600 copy in the state dir. On
docker it is also in the forwarder's bind mount and in httpfwd's memory, in a
container the session has no way into. Under seatbelt it is in the `island`
process's memory. Run refuses a session that could read it:

- a secret file, or the http state dir, inside any mount, the working
  directory, or the island directory (the build context, which `install`
  copied to other hosts until ADR 0010), or a mount inside them.
- under seatbelt, any of them readable by the profile.

`island check` lists an http route's probe as "http route: TLS terminated,
sets <header>". On docker, its second leg is the forwarder's own verified TLS
probe (`httpfwd -probe`) rather than socat. Controls:

- **docker:** per route, the secret, read on the host, must not appear in
  the session's env (env values, and passEnv values as the host has them),
  the session image's config or build history, or the forwarder's whole
  `docker inspect`. No secret file or state dir may be under a mount or the
  island directory. The comparison runs on the host, so the secret is never
  sent into a container to look for itself.
- **seatbelt:** the session reading the secret file, its copy and the CA key
  must fail, and reading them outside must succeed. The session's own `env`
  output must not hold the secret. Reading the `island` process's memory
  (`vmmap`) and environment (`ps -E`) must fail inside and succeed outside.
  The https request through the route must answer with the session
  trusting only the bundle.

## Consequences

- What isn't proven, because none of it has run: Docker Desktop and native
  docker running a linux binary from a bind mount under `--read-only` and
  `--user`. A 0600 file being readable to the forwarder on Docker Desktop's
  file sharing. `ip_unprivileged_port_start` accepted as a `--sysctl`.
  krun sessions reading a single-file bind mount. Seatbelt denying `vmmap`
  and `ps -E` on the parent. Node honouring a name-constrained CA from
  `NODE_EXTRA_CA_CERTS`.
- `island logs` doesn't attribute an http forwarder's requests to sessions:
  its log lines aren't socat's. The lines are there in `docker logs`.
- A plain `go build` or `go install` makes a binary without the forwarder,
  so it refuses http routes. Build through `just`, or run `go generate
  ./internal/httpfwd` first (with `GOOS=linux GOARCH=<host arch>` when
  cross-compiling for another host). Binaries grow by about 6 MiB.
- A forwarder is recreated only when its spec changes: upstream, header,
  prefix, leaf, paths, user. A new httpfwd program alone waits until no
  session runs, as socat forwarders that predate logging do. Leaf renewal,
  once a year, recreates the forwarder and cuts its connections.
- The upstream is verified against the route's host, as the session would
  verify it on a pass-through route. An `upstream` override changes only
  what is dialled, not the name its certificate must carry.
- An injected credential can still be spent by the session: anything it
  sends to the route goes out with the key. The key itself can't leave.
  Per-request rules (`Config.Allow`) are where spending gets narrowed.
- The upstream sees the forwarder's TLS fingerprint, not the client's.
