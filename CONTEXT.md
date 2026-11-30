# CONTEXT.md

Shared vocabulary for **island**. A **glossary and nothing else** — canonical
terms and their precise meaning. No implementation details, no specs, no
decisions (those live in `docs/adr/`).

Agents: use these terms exactly. If you catch a term used two different ways,
stop and flag it.

## Terms

### island
A directory holding `island.json` and, unless it is a borrower, a
`Dockerfile`, that defines one isolated environment: an image, its mounts,
and its routes. Not a running container.
_Avoid:_ sandbox (the old name, and every other tool's word for isolation), box,
jail, environment (for the definition)

### owner
The island whose `Dockerfile` builds an image. An image no island builds
(built or pulled by hand) has no owner.
_Avoid:_ parent, base island

### borrower
An island with no `Dockerfile` whose `image` is one an owner builds. It runs
that image with its own `island.json`, so rebuilding the owner changes it.
_Avoid:_ child, alias, variant

### session
One running container started from an island by `island run` or `island shell`.
_Avoid:_ instance, run (as a noun)

### tool
A binary set or package that `island add` pinned in an island's `tools.json`,
and that `island build` adds to the image. A skill added the same way goes in
the island's `skills/` instead.
_Avoid:_ dependency, plugin

### template
A directory, built in or the user's own, that `island new` renders once
into a new island. It is not consulted again after that. A **user template**
lives in `$ISLAND_TEMPLATES` (default `~/.config/island-templates`) or is
named by path with `--from`.
_Avoid:_ profile, preset

### route
One host and port an island may reach, implemented as a forwarder.
_Avoid:_ allowlist entry, egress rule

### fetching route
A route whose upstream can itself fetch arbitrary URLs for the session (a
search or fetch service, a proxy), so the session can reach past the routes
through it. Marked `"fetches": true` by the owner, who alone knows; `island
check` warns about each one.
_Avoid:_ open route, leaky route

### forwarder
A small container that listens on the island's network under a route's host name
and passes TCP through to that route's upstream. It is the only thing on the
network with a way out. An http route's forwarder is the one exception to
"passes through": it terminates TLS.
_Avoid:_ proxy (a forwarder for a plain route does not parse or terminate anything)

### use
A session's or check's hold on its island's forwarders, on docker and Apple
`container`: a locked file in the state dir, taken with the `up` that makes
them and kept until it ends; the session's engine client holds it too. A
reap removes the forwarders its state dir made when no use is held and no
session or check container is live (ADR 0013, ADR 0014).
_Avoid:_ lease, reference count (nothing is counted; the kernel drops a dead holder's lock)

### http route
A route with `"type": "http"`. Its forwarder terminates TLS with a certificate
the session trusts, sets one header to a secret read on the host, and makes its
own verified TLS connection to the upstream. Every other route is a plain
route: pass-through.
_Avoid:_ proxy route, MITM route

### secret
The value an http route injects. It lives on the host and in the forwarder, and
never in the session.
_Avoid:_ token, credential (for the configured value)

### control
A probe in `island check` that must fail: proof the boundary holds, as opposed
to proof that a route works.

### write scope
The host paths a session can write: its working directory when `cwd` is `rw`,
and the source of each read-write mount.
_Avoid:_ workspace, writable area

### working directory
The directory a session is started in, mounted at the same path. In a
definition, `${cwd}` stands for it.
_Avoid:_ run directory, workdir

### audit
The comparison of a session's write scope before and after it, reporting what
is new or changed where host tools run things by themselves. Each item it
reports is a finding. In `island check`, a plant is a write a session attempts
that must be blocked or flagged by the audit.
_Avoid:_ scan, diff (for the audit itself)
