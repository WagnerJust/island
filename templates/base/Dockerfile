# Image for island "{{.Name}}": a shell in Debian, the generic starting point.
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
FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2

# [shared:packages]
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash ca-certificates curl fd-find git jq less procps python3 ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/*
# [/shared:packages]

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

# [shared:session]
USER {{.UID}}:{{.GID}}
ENV HOME={{.Home}}
WORKDIR {{.Home}}
# [/shared:session]
