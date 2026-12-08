# Copyright (c) 2026 Jody Scott
# SPDX-License-Identifier: Apache-2.0
#
# Release image: the pre-built static coop binary on a minimal base. The binary
# is built by the fleet's image pipeline against the fleet's merged protos, or by
# this repository's gates against its own (`just binaries`: bin/coop-linux-<arch>,
# one per platform).
#
# Every service runs under the launcher (github.com/tacplus-dev/launcher): PID 1
# that forwards signals, propagates the exit code, and kills a deadlocked child
# on gRPC health. It is the pinned release LAUNCHER_VERSION, downloaded from its
# GitHub release and verified against that release's checksums.txt (the sha256 on
# each ADD below): a mismatch fails the build. To move it, change the version and
# both sha256s together (ci/release_test.sh checks the pin).
#
# The base is pinned by digest (its multi-platform index), never the floating tag, so a
# rebuild of the same commit ships the same, scanned base (#20, #21); nightly maintenance
# moves the digest (tacplus-dev/looper#234). ci/release_test.sh fails on any FROM without one.
ARG BASE_IMAGE=alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
ARG LAUNCHER_VERSION=v0.1.0

# One stage holds both platforms' binaries, each under its own name; the image copies
# its own platform's (TARGETARCH). No FROM names a stage through an ARG, which trivy
# reads as an untagged image (DS-0001, #16).
FROM scratch AS launcher
ARG LAUNCHER_VERSION
ADD --checksum=sha256:903693ab56879b5a5b54779c3e20efa3ddd5f1269fb0c2274882befb7df69e0f --chmod=755 https://github.com/tacplus-dev/launcher/releases/download/${LAUNCHER_VERSION}/launcher-linux-amd64 /launcher-linux-amd64
ADD --checksum=sha256:f07933da11e08812afa87d814ecbd187087f20c2af7f62d0c1d356754643ec16 --chmod=755 https://github.com/tacplus-dev/launcher/releases/download/${LAUNCHER_VERSION}/launcher-linux-arm64 /launcher-linux-arm64

FROM ${BASE_IMAGE}
ARG TARGETARCH
ARG VERSION=0.0.0
ARG VCS_REF=local
LABEL org.opencontainers.image.title="coop" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${VCS_REF}" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/tacplus-dev/coop"
# The base tag lags Alpine's fixes: 3.24.4's ships OpenSSL 3.5.9-r0 (libssl3, libcrypto3: CVE-2026-107494,
# CVE-2026-124709) and busybox 1.37.0-r31 (busybox, ssl_client: CVE-2026-140044). Upgrade its packages from the
# 3.24 line, then fail the build below the fixed versions (#31). Alpine keeps no dated snapshot of its index, so
# what the upgrade installs moves with the index: the floors are what pin. Move the digest once the tag carries
# them.
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && adduser -D -u 65532 app \
 && for floor in libssl3=3.5.10-r0 libcrypto3=3.5.10-r0 busybox=1.37.0-r32 ssl_client=1.37.0-r32; do \
      have="$(awk -v p="${floor%%=*}" '/^P:/ { n = substr($0, 3) } /^V:/ && n == p { print substr($0, 3) }' /lib/apk/db/installed)"; \
      [ -n "$have" ] && apk version -t "$have" "${floor#*=}" | grep -qx '[=>]' \
        || { echo "${floor%%=*} ${have:-(not installed)} is older than ${floor#*=} (#31)" >&2; exit 1; }; \
    done
# The binary of this image's platform, as the gates built it: they run on one machine, so a
# single bin/coop would ship that machine's binary into every platform's image.
COPY bin/coop-linux-${TARGETARCH} /usr/local/bin/coop
COPY --from=launcher /launcher-linux-${TARGETARCH} /usr/local/bin/launcher
USER 65532
# The launcher's probe is plaintext or verified TLS, never TLS unverified
# (launcher v0.1.0, tacplus-dev/launcher#7): it probes the chassis's plaintext
# grpc.health.v1 listener, health_probe_port (8444 by default), which reports the
# same status as the TLS port (8443), not 8443 itself, which with no HEALTH_CA it
# would fail every probe on and kill the coop after HEALTH_TIMEOUT (#14).
ENV LAUNCH_CMD="coop" HEALTH_PORT=8444
ENTRYPOINT ["launcher"]
