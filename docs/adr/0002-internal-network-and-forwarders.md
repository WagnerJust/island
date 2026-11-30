# ADR 0002: Internal network plus one forwarder per route

- **Status:** accepted
- **Date:** 2026-10-10

## Context

The goal is to stop a local-model agent damaging the machine through a bad
command, while it keeps the local models, the network MCP servers it already uses,
and whatever MCP servers or extensions get added later.

Alternatives considered:

- **macOS `sandbox-exec`.** Cheap, and it can limit writes. But it has no
  per-host network control, and it is macOS-only, so it wouldn't run on
  the Linux host.
- **An HTTP proxy with an allowlist.** Only works for clients that honour proxy
  settings, and HTTPS needs CONNECT handling.

An earlier project of the owner's had already proven a third design.

## Decision

- Each island gets an `--internal` docker network, which has no route out.
- Each route gets a `socat` forwarder container on that network and on the
  default bridge. The forwarder carries the route's real host name as a network
  alias, so clients keep their URLs and TLS still verifies.
- The upstream is resolved on the host at `up` time, because the forwarder
  would resolve its own alias. Loopback answers are refused. A route can name a
  different `upstream` to dial.
- `check` passes a route only if both legs connect: island to forwarder, and
  forwarder to upstream. Controls must fail: the internet, and each route's real
  address with the forwarder bypassed.

## Consequences

- Works the same on Docker Desktop (Mac) and native Docker (Linux).
- Anything that runs inside an island, such as a stdio MCP server, needs a Linux
  build in the image.
- On the machine a route points at, traffic arrives on `docker0`, so the host
  firewall must allow that port there. The Linux host needed this for a
  model server on it.
- A forwarder's upstream IP is fixed until the next `up`. (Revised by ADR
  0009: it is re-resolved while a session runs.)
