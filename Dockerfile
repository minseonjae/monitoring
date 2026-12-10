# Dashboard server image (~80 MB). Also builds the agent binaries and serves
# them at /downloads/, so hosts on an offline network can install from the
# dashboard itself.
#
#   docker build -t monitoring-server .
#   ./release.sh                      # versioned images + offline bundle
#
# Go cross-compiles on the build machine ($BUILDPLATFORM), so building the
# amd64 image on an ARM Mac (or the reverse) needs no emulation.
#
# Base images are pinned by the digest of their multi-arch index (the tag is
# only for readers), so a rebuild uses the same Go toolchain and base files.
# These are the digests the 2026.12.09 release was built from. To take a
# security update, look up the new index digest and change it here:
#   docker buildx imagetools inspect golang:1.26-alpine     (the "Digest:" line)
ARG GO_IMAGE=golang:1.26-alpine@sha256:7092ef53ed1c692a612acc4547cd4f7779deff8936f5e12bd0da12e61fc06b95
ARG RUN_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS src
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0

# Agents do not depend on TARGETARCH, so BuildKit builds this stage once and
# reuses it for every server platform: all images and the release bundle's
# agents/ carry the same bytes (release.sh checks). The Go build cache lives
# in a BuildKit cache mount, so a rebuild recompiles only what changed.
FROM src AS agents
ARG VERSION=dev
RUN --mount=type=cache,target=/root/.cache/go-build \
    set -e; \
    for f in linux-amd64 linux-arm64 linux-armv7 darwin-arm64 darwin-amd64 windows-amd64.exe; do \
      os=${f%%-*}; arch=${f#*-}; arch=${arch%.exe}; arm=; \
      if [ "$arch" = armv7 ]; then arch=arm; arm=7; fi; \
      GOOS=$os GOARCH=$arch GOARM=$arm go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
        -o /out/downloads/monitoring-agent-$f ./cmd/agent; \
    done

FROM src AS server
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/monitoring-server ./cmd/server \
 && mkdir -p /out/data

FROM ${RUN_IMAGE}
ARG VERSION=dev
LABEL org.opencontainers.image.title="monitoring-server" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=server /out/monitoring-server /app/monitoring-server
COPY --from=agents /out/downloads /app/downloads
# SQLite volume mount point; a fresh named volume copies this ownership.
COPY --from=server --chown=65532:65532 /out/data /data
USER nonroot:nonroot
# 8080 dashboard, 8090 agents (HTTPS)
EXPOSE 8080 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/app/monitoring-server", "healthcheck"]
ENTRYPOINT ["/app/monitoring-server"]
