# extensions/

PI extensions for this island. The directory is mounted read-only into every
session and listed under `"extensions"` in `../agent/settings.json`, so PI
loads each `.ts` and `.js` file here when it starts.

island ships none: what an agent should be nudged, stopped or logged for is
yours to decide. Put an extension here and the next session loads it; no
rebuild is needed, since the directory is mounted, not copied into the image.

It lives here, outside `agent/`, because an extension is code PI runs: a
session can write to `agent/` (it is mounted read-write) but not to this
directory, so it can't plant code that a later session runs. For the same
reason, never mount the host's `~/.pi/agent`.

Write an extension against the PI version the Dockerfile pins (`PI_VERSION`):
the extension API changes between PI releases.
