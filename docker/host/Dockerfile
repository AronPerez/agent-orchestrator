# syntax=docker/dockerfile:1
# The headless Orchestrator host (daemon and `ao` CLI), published as
# ghcr.io/aronperez/agent-orchestrator by .github/workflows/fork-image.yml.
#
# Nothing is compiled here: the image unpacks the ao-host-linux-*.tar.gz that a
# fork release already published, so it runs the same bytes as that release.
# The build context is a directory holding that tarball and the LICENSE:
#   docker build -f docker/host/Dockerfile --build-arg VERSION=X.Y.Z-fork.N <dir>
#
# Debian slim rather than distroless: the daemon runs git and gh, sessions run
# shells and agent CLIs, and people install those CLIs into the container.
ARG BASE_IMAGE=debian:trixie-slim

FROM scratch AS host-amd64
ADD ao-host-linux-x64.tar.gz /
FROM scratch AS host-arm64
ADD ao-host-linux-arm64.tar.gz /
FROM host-${TARGETARCH} AS host

FROM ${BASE_IMAGE}
RUN apt-get update \
 && apt-get install --yes --no-install-recommends \
      ca-certificates curl gh git openssh-client procps tini \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 1000 --user-group --create-home --home-dir /data/home --shell /bin/bash ao \
 && chown ao:ao /data \
 && chmod 700 /data /data/home \
 # Login shells reset PATH, so session terminals need these added back.
 && echo 'export PATH="$HOME/.local/bin:$PATH:/opt/ao/resources/acp-runtime/node/bin"' > /etc/profile.d/ao.sh

COPY --from=host --chown=root:root /resources /opt/ao/resources
COPY LICENSE /opt/ao/LICENSE
RUN ln -s /opt/ao/resources/daemon/ao /usr/local/bin/ao
# The entrypoint makes two things right before anything runs:
# - Docker fills a new named volume from the image, but not a bind mount, so
#   create HOME when it is missing.
# - A killed container leaves running.json behind, and the next boot's ao
#   usually gets the same PID, takes it for a live but sick daemon and exits.
#   The daemon holds daemon.lock for as long as it lives, so a free lock means a
#   stale file.
COPY --chmod=755 <<'SH' /usr/local/bin/ao-entrypoint
#!/bin/sh
[ -d "$HOME" ] || { cp -R /etc/skel "$HOME" && chmod 700 "$HOME"; }
if [ -f "$AO_RUN_FILE" ]; then
  flock --nonblock "$AO_DATA_DIR/daemon.lock" rm -f "$AO_RUN_FILE" || true
fi
exec "$@"
SH

# One volume holds everything: AO_DATA_DIR and the run file in /data, and HOME
# under it, so ~/.ao, agent sign-ins, git and gh settings and clones persist.
ENV AO_DATA_DIR=/data \
    AO_RUN_FILE=/data/running.json \
    HOME=/data/home \
    LANG=C.UTF-8 \
    SHELL=/bin/bash \
    PATH=/data/home/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/ao/resources/acp-runtime/node/bin

ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.title="Agent Orchestrator host" \
      org.opencontainers.image.description="Headless Agent Orchestrator host: the daemon and the ao CLI" \
      org.opencontainers.image.source="https://github.com/AronPerez/agent-orchestrator" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

USER ao
# Not HOME: Docker creates a missing working directory as root.
WORKDIR /data
VOLUME ["/data"]

# 3011 is the authenticated remote listener, closed until `ao remote on`. The
# daemon's own API on 3001 has no authentication and stays on the container's
# loopback, so it cannot be published.
EXPOSE 3011

HEALTHCHECK --interval=30s --timeout=10s --start-period=120s --start-interval=2s --retries=3 \
  CMD ao status --json | grep -q '"state": *"ready"'

# tini reaps the processes that agents leave behind.
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/ao-entrypoint"]
CMD ["ao", "serve", "--foreground"]
