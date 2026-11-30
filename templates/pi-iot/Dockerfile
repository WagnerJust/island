# Image for island "{{.Name}}": PI with the firmware toolchain and Ghidra.
# It is the union of the pi and iot templates (their shared blocks, in the
# same order), plus Ghidra and ghid. PI calls the model endpoint named in
# agent/models.json and routed in island.json (see SETUP.md).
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

# Ghidra, headless, for `ghid` below. The release ships its native decompiler
# for linux x86_64 only (and Windows), so on arm64 (Apple silicon, arm64
# Linux) the natives are built here from the sources the release also ships,
# with Ghidra's own gradle task. That needs the JDK, g++ and make (the
# firmware block above installs those two), and the gradle that Ghidra's
# wrapper downloads, pinned here by sha256 too. The test after the build fails
# it if no decompiler exists for this architecture.
# --max-workers=2 for the same reason as -j2 above.
# To bump Ghidra: change GHIDRA_URL and GHIDRA_SHA256 together (the release
# page lists the SHA-256), then check that the JDK satisfies
# application.java.min in Ghidra/application.properties, and set
# GRADLE_SHA256 for the version named in support/gradle/gradle-wrapper.properties
# (https://services.gradle.org/distributions/gradle-<version>-bin.zip.sha256).
ARG GHIDRA_URL=https://github.com/NationalSecurityAgency/ghidra/releases/download/Ghidra_12.2_build/ghidra_12.2_PUBLIC_20261016.zip
ARG GHIDRA_SHA256=2c2cd776db3c1f6a097ba418922378ac3649cadd5e844a6f5f088ae628a7be67
# gradle-9.8.0-bin.zip, the version Ghidra 12.2's wrapper names.
ARG GRADLE_SHA256=bafd5ce9cfaea0fbccfdc8439a1ac42fbd4cd9c89dc9a988228d8a2639a58e6c
RUN apt-get update && apt-get install -y --no-install-recommends openjdk-25-jdk-headless \
    && rm -rf /var/lib/apt/lists/* \
    && curl -fsSL "$GHIDRA_URL" -o /tmp/ghidra.zip \
    && echo "$GHIDRA_SHA256  /tmp/ghidra.zip" | sha256sum -c - \
    && unzip -q /tmp/ghidra.zip -d /opt && mv /opt/ghidra_*_PUBLIC /opt/ghidra && rm /tmp/ghidra.zip \
    && if [ "$(uname -m)" = aarch64 ]; then \
         printf '\ndistributionSha256Sum=%s\n' "$GRADLE_SHA256" >> /opt/ghidra/support/gradle/gradle-wrapper.properties \
         && cd /opt/ghidra/support/gradle && ./gradlew --no-daemon --max-workers=2 -q buildNatives \
         && rm -rf /root/.gradle; \
       fi \
    && test -x "$(ls -d /opt/ghidra/Ghidra/Features/Decompiler/build/os/*/decompile /opt/ghidra/Ghidra/Features/Decompiler/os/linux_x86_64/decompile 2>/dev/null | head -1)" \
    && { test -n "$(java -cp /opt/ghidra/support/LaunchSupport.jar LaunchSupport /opt/ghidra -jdk_home)" \
         || { echo "Ghidra rejects this JDK: see application.java.min in /opt/ghidra/Ghidra/application.properties" >&2; exit 1; }; }
ENV GHIDRA_INSTALL_DIR=/opt/ghidra

# jadx, CLI only: Android dex, apk and jar to Java source. It is a jar and a
# launcher script, one zip for every architecture, run on the JDK above. The
# GUI and the Windows launchers are dropped: a session has no display.
# To bump jadx: change JADX_URL and JADX_SHA256 together (the release page
# lists the SHA-256).
ARG JADX_URL=https://github.com/skylot/jadx/releases/download/v1.5.7/jadx-1.5.7.zip
ARG JADX_SHA256=1755e4242ade71a077438723689f404079592ec7764a3a0572f98fef94ebcbf3
RUN curl -fsSL "$JADX_URL" -o /tmp/jadx.zip \
    && echo "$JADX_SHA256  /tmp/jadx.zip" | sha256sum -c - \
    && unzip -q /tmp/jadx.zip -d /opt/jadx && rm /tmp/jadx.zip \
    && rm -f /opt/jadx/bin/jadx-gui /opt/jadx/bin/*.bat \
    && ln -s /opt/jadx/bin/jadx /usr/local/bin/jadx \
    && jadx --version

# ghid: small, bounded questions to Ghidra about one binary (ghid -h). Its
# skill is skills/ghidra/, which island build copies to /opt/skills.
COPY ghid/ /opt/ghid/
RUN chmod 755 /opt/ghid/bin/ghid && ln -s /opt/ghid/bin/ghid /usr/local/bin/ghid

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

# [shared:cve-mirror]
# mithril's CVE mirror, fetched at build time into ~/.local: the one
# networked step, since scans never touch the network. The build caches this
# layer, so a rebuild keeps the old mirror. To fetch a fresh one:
#   island build {{.Name}} --build-arg CVE_MIRROR_DATE=$(date +%F)
ARG CVE_MIRROR_DATE
RUN echo "CVE mirror for ${CVE_MIRROR_DATE:-the first build}" && mithril --fetch-db
# [/shared:cve-mirror]
