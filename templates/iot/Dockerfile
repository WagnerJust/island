# Image for island "{{.Name}}": a shell with the firmware toolchain (moria,
# mithril, mitmrouter), and no agent. pi-iot is the same with PI.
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

# [shared:firmware]
# The firmware toolchain, built from pinned commits of github.com/nmatt0:
#   moria      identify and extract firmware images
#   mithril    static scan: secrets, SBOM, CVEs, licenses, keys
#   mitmrouter a router setup script, kept as source in /opt/src/mitmrouter
#              with what it drives (hostapd, dnsmasq, iproute2, nftables), so
#              it can be read, edited or dry-run. Running it needs real
#              interfaces and CAP_NET_ADMIN, which a session does not have.
# file and xxd: what is this blob, and what bytes does it hold.
# Bump a tool by changing its SHA; the codec dev libraries are what moria's
# --extract decompresses with.
RUN apt-get update && apt-get install -y --no-install-recommends \
      cmake file g++ make tar unzip xxd \
      zlib1g-dev liblzma-dev liblz4-dev libzstd-dev \
      hostapd dnsmasq iproute2 nftables \
    && rm -rf /var/lib/apt/lists/*

ARG MORIA_SHA=ae463d6ac74e1fd077db5af037e7de69dcfeee81
ARG MITHRIL_SHA=8dcf57784505c3a83a91d9c2a18f941e322aeda4
ARG MITMROUTER_SHA=0d69f0f8596c8865a44f1fb8d45061bf37a02279

# -j2, not -j: a C++ build's limit is the build machine's memory, not its
# cores, and a bare -j OOM-kills cc1plus in an 8 GiB Docker Desktop VM. On a
# builder with less memory than that, use -j1.
RUN git clone -q https://github.com/nmatt0/moria /opt/src/moria \
    && cd /opt/src/moria && git checkout -q ${MORIA_SHA} \
    && cmake -S . -B build -DCMAKE_BUILD_TYPE=Release \
    && cmake --build build -j2 && cmake --install build --prefix /usr/local
RUN git clone -q https://github.com/nmatt0/mithril /opt/src/mithril \
    && cd /opt/src/mithril && git checkout -q ${MITHRIL_SHA} \
    && cmake -S . -B build -DCMAKE_BUILD_TYPE=Release \
    && cmake --build build -j2 && cmake --install build --prefix /usr/local
RUN git clone -q https://github.com/nmatt0/mitmrouter /opt/src/mitmrouter \
    && cd /opt/src/mitmrouter && git checkout -q ${MITMROUTER_SHA}
# [/shared:firmware]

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

# [shared:cve-mirror]
# mithril's CVE mirror, fetched at build time into ~/.local: the one
# networked step, since scans never touch the network. The build caches this
# layer, so a rebuild keeps the old mirror. To fetch a fresh one:
#   island build {{.Name}} --build-arg CVE_MIRROR_DATE=$(date +%F)
ARG CVE_MIRROR_DATE
RUN echo "CVE mirror for ${CVE_MIRROR_DATE:-the first build}" && mithril --fetch-db
# [/shared:cve-mirror]
