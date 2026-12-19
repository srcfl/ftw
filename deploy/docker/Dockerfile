# FTW in Docker, built from the same release package the native installer
# uses. The package's SHA-256 is checked before it is unpacked. Nothing is
# compiled here, so a Raspberry Pi builds this in about a minute.
FROM debian:trixie-slim

ARG FTW_VERSION
# FTW_RELEASE_MIRROR serves packages at /download/<tag>/, as GitHub does and
# as Core's variable of the same name reads them. It exists to test releases
# that are not published; leave it unset.
ARG FTW_RELEASE_MIRROR
# The account Core runs as, and the owner of its data. Docker's own compose
# keeps the default. deploy/balena sets 0:0: on balenaOS only root may ask
# the host's NetworkManager for a network, and Core checks that its keys
# belong to the account it runs as, so the data and the release slots are
# that account's from the start and need no capability to write.
ARG FTW_RUN_AS=100:101
# "on" makes a new device start empty and wait for its owner on FTW Cloud,
# as install.sh's answer does on a native install, in place of the setup
# wizard alone: Bluetooth setup needs it. The file lands in a new data
# volume the first time it is mounted; a bind mount never sees it.
ARG FTW_CLAIM_LINK
# tzdata keeps zoneinfo for plan windows; curl fetches the package and runs
# the health check.
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl tzdata && \
    rm -rf /var/lib/apt/lists/*

# /app/image keeps the package for the launcher, which installs Core from it
# into the release slots. /app holds it unpacked for the launcher and the ftw
# command; Core runs from the slots, in Docker and on balena alike.
RUN set -eu; \
    test -n "${FTW_VERSION}" || { echo "Set FTW_VERSION to an exact published new 0.x tag" >&2; exit 1; }; \
    pkg="ftw-linux-$(dpkg --print-architecture).tar.gz"; \
    url="${FTW_RELEASE_MIRROR:-https://github.com/srcfl/ftw/releases}/download/${FTW_VERSION}"; \
    mkdir -p /app/image /app/data/drivers /opt/ftw; \
    cd /app/image; \
    curl -fsSLO "${url}/${pkg}" -O "${url}/${pkg}.sha256"; \
    sha256sum -c "${pkg}.sha256"; \
    tar -xzf "${pkg}" -C /app; \
    cp /app/release-version.json /app/image/; \
    ln -s /app/ftw-cli /usr/local/bin/ftw; \
    case "${FTW_CLAIM_LINK}" in \
      "") ;; \
      on|off) printf '%s\n' "${FTW_CLAIM_LINK}" > /app/data/claim-link ;; \
      *) echo "FTW_CLAIM_LINK is on, off or unset" >&2; exit 1 ;; \
    esac; \
    chown -R "${FTW_RUN_AS}" /app/data /opt/ftw

# `docker compose exec ftw ftw status` runs the same status, update, rollback,
# backup and support commands as a native install.

# The new, separate data directory belongs to uid:gid 100:101. This does not
# make data from an older FTW compatible. HOME points into the data volume
# because no account exists.
ENV HOME=/app/data
USER ${FTW_RUN_AS}
WORKDIR /app/data
EXPOSE 8080
# Core runs through ftw-launcher from release slots in /opt/ftw, as on a
# native install; deploy/docker/compose.yaml and deploy/balena keep them in
# a volume. The first start installs the image's release there. After that
# the launcher starts the release the box updated itself to, and a newer
# image's release once as a trial, so a balena fleet deploy still brings a
# newer release. The engine's restart policy, Docker's or balena's, restarts
# the launcher as systemd does.
ENTRYPOINT ["/app/ftw-launcher", "-root", "/opt/ftw", "-config", "/app/data/config.yaml", "-user-drivers", "/app/data/drivers", "-image", "/app/image", "run"]
