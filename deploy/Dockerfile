# syntax=docker/dockerfile:1
#
# alert-relay image. Build from the repository root:
#   docker build -f deploy/Dockerfile -t alert-relay:dev --build-arg VERSION=dev .
# Static binary (CGO_ENABLED=0), distroless runtime, runs as UID 65532.

# Base images are pinned by digest (the multi-arch index, looked up 2026-12-04);
# Dependabot's docker ecosystem proposes updates (.github/dependabot.yml).
# The build stage always runs on the builder's own platform and cross-compiles for the target one
# (Go needs no emulation), so a multi-arch build does not run the compiler under QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
# GOTOOLCHAIN=local: use the compiler of this image (it matches the toolchain line of go.mod) and never
# download another one during the build.
ENV GOTOOLCHAIN=local GOFLAGS=-mod=readonly
WORKDIR /src
# Dependencies first so this layer is reused until go.mod/go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
# The web assets are minified for the build platform (the generator is a Go program run here, with a
# pinned minify release that is not part of the binary), then embedded with -tags minassets.
# /out/data becomes the (empty, 0700, nonroot-owned) SQLite volume in the final image.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go run ./internal/httpapi/web/gen dist \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -buildvcs=false -tags minassets -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/alert-relay ./cmd/alert-relay \
    && mkdir -m 0700 /out/data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
LABEL org.opencontainers.image.title="alert-relay" \
      org.opencontainers.image.description="Alertmanager and Grafana webhooks to Telegram and WhatsApp" \
      org.opencontainers.image.source="https://github.com/NoobforAl/alert-relay" \
      org.opencontainers.image.url="https://github.com/NoobforAl/alert-relay" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.documentation="https://github.com/NoobforAl/alert-relay/blob/main/docs/webhook/README.md" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/alert-relay /usr/local/bin/alert-relay
COPY --from=build --chown=65532:65532 /out/data /data
# The working directory is / so the default database.path (./data/alert-relay.db)
# is /data/alert-relay.db: no ENV is needed, and none is set because config
# validation rejects database.path with database.driver=postgres. The compose
# file sets it for its SQLite service. Keep /data on a volume: it also holds the
# WhatsApp session (device keys, in the clear inside the database file) when that
# provider is enabled, so the volume must be private to this container. The
# directory is 0700; the binary sets umask 077 itself (distroless has no shell to
# do it), so the database, -wal, -shm and log files are created 0600. A bind
# mount must be owned by UID 65532 and not be readable by others.
WORKDIR /
VOLUME /data
# 8080 receives the alert webhooks (server.listen); 8081 is the admin web UI and API (admin.listen).
# Publish 8080 to the network your senders are on, and 8081 only to localhost or a private network.
# The image does not set admin.listen itself: the Compose file sets it, and with docker run you pass
# -e ALERT_RELAY_ADMIN__LISTEN=0.0.0.0:8081. Without it the admin shares port 8080.
EXPOSE 8080 8081
USER 65532:65532
# Reads the same environment/config as `serve`, so it follows server.listen.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD ["/usr/local/bin/alert-relay", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/alert-relay"]
CMD ["serve"]
