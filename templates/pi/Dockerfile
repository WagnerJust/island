# Image for island "{{.Name}}": the PI coding agent, against the model endpoint
# named in agent/models.json and routed in island.json (see SETUP.md).
#
# This directory is the build context: COPY anything else the image needs
# from here. For a binary, package or skill, `island add {{.Name}} <link or
# path>` is simpler: build adds it for you.
#
# Blocks between "# [shared:NAME]" and "# [/shared:NAME]" are kept identical
# in every built-in template that has them, and a test checks it. In your copy
# they are ordinary lines: edit them freely.
#
# Base images are pinned by their multi-arch index digest, not a tag, so a
# rebuild can't silently pick up different contents, and the same pin serves
# linux/amd64 and linux/arm64. To bump one:
#   docker buildx imagetools inspect <image>:<tag>   (copy the top-level Digest)
# Every template that uses the same image carries the same digest.
FROM node:22-trixie-slim@sha256:68c76cfad89921b927eae28ba21407475e29d0ce450afcdbe70c1532db042b64

# [shared:packages]
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash ca-certificates curl fd-find git jq less procps python3 ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/*
# [/shared:packages]

# [shared:pi]
# PI, pinned. Bump PI_VERSION deliberately: settings and models.json keys can
# change between versions. /opt/skills and /opt/src are where `island build`
# puts added skills and packages; agent/settings.json lists both, so they
# exist even when empty (a missing one is a warning at every start).
ARG PI_VERSION=1.0.0
ENV DO_NOT_TRACK=1 npm_config_update_notifier=false
RUN npm install -g @earendil-works/pi-coding-agent@${PI_VERSION} \
    && npm cache clean --force \
    && mkdir -p /opt/skills /opt/src
# [/shared:pi]

# [shared:user]
# A user matching yours on the host (uid {{.UID}}, gid {{.GID}}, home
# {{.Home}}), so files written into the mounted project are owned by you, and
# absolute paths under your home mean the same thing inside as outside.
# An image user already holding your uid is removed first: the node image's
# `node` is 1000, the usual first user on Linux. An image group already
# holding your gid is reused (macOS's gid 20, `staff`, is Debian's `dialout`).
RUN old="$(getent passwd {{.UID}} | cut -d: -f1)"; \
    if [ -n "$old" ]; then userdel -r "$old" 2>/dev/null || true; fi; \
    mkdir -p "$(dirname "{{.Home}}")" \
    && (getent group {{.GID}} >/dev/null || groupadd -g {{.GID}} {{.User}}) \
    && useradd -u {{.UID}} -g {{.GID}} -d "{{.Home}}" -m -s /bin/bash {{.User}}
# [/shared:user]

# [shared:pi-agent-dir]
# The island mounts agent/ at {{.Dir}}/agent, PI's agent dir. Docker
# creates a missing parent of a mount point owned by root, which would leave
# directories under your home (~/.config, say) unwritable. So make the path
# now, and give every part of it under your home to you.
RUN set -e; d="{{.Dir}}/agent"; mkdir -p "$d"; \
    while case "$d" in "{{.Home}}"/*) true ;; *) false ;; esac; do \
      chown {{.UID}}:{{.GID}} "$d"; d="$(dirname "$d")"; \
    done
# [/shared:pi-agent-dir]

# [shared:session]
USER {{.UID}}:{{.GID}}
ENV HOME={{.Home}}
WORKDIR {{.Home}}
# [/shared:session]
