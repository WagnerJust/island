# PI's agent dir for this island

PI runs with `PI_CODING_AGENT_DIR` pointing here, not at the host's
`~/.pi/agent`. It is mounted read-write: PI keeps its settings, sessions and
trust here, and `/login` keeps credentials in `auth.json` here. What a session
writes affects only later sessions of this island.

The host's `~/.pi/agent` is deliberately not mounted. The host's own `pi`
loads every extension in it at startup, so a writable mount would let a
session plant code that later runs outside any island.

- `models.json`: the models PI offers. Its `baseUrl` is `http://model/v1`,
  the fixed name of the route in `../island.json`; where that goes is the
  route's `upstream`, so a new endpoint is a change there, not here. See
  `../SETUP.md`.
- `settings.json`: the default provider and model, and where skills load
  from. `/opt/skills` is where `island build` puts a skill added with
  `island add`; `/opt/src` holds added packages, and a package's skills in
  `skills/` load from there. A package whose skills sit in a dot directory
  (`.agents/skills/`, `.claude/skills/`) needs that path added here, e.g.
  `"/opt/src/PKG/.agents/skills"`: PI skips dot directories when it scans.
- `mcp.json`: MCP servers. A stdio server must be a Linux build in the image;
  a network one needs a route.
- Extensions: mount the extension's directory read-only and list it under
  `"extensions"` in `settings.json`. A file put in `extensions/` here works
  too, but a session can change it. `../extensions/` is mounted that way and
  listed; it holds two for unattended runs, both idle in a directory without
  a `PROGRESS.md`: `progress-nudge.ts` reminds the model at the end of a
  request when `PROGRESS.md` is 10 minutes stale, and `tool-timer.ts` logs
  each tool call's duration (never its content) to `.tool-timer.log`. Each
  file's header says why.
