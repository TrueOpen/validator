# syntax=docker/dockerfile:1.6
#
# TrueOpen Node — multi-stage container image.
#
# Runbook: docs/runbooks/release_artifacts.md.
#
# Design notes:
#   - Stage `builder` uses the official golang image, pinned by digest to
#     the exact version go.mod declares. It is the one place release
#     binaries are built: the release workflow and `make release-binary`
#     both export the `artifact` stage. The toolchain, the module cache
#     path (/go/pkg/mod) and the flags are fixed here, because each of them
#     can change the bytes of the binary; -trimpath alone does not remove
#     the module cache path from every assembly file.
#   - Stage `artifact` holds nothing but the binary.
#   - Stage `runtime` starts from Debian slim so the image ships with
#     the CA certs + libc noded links against, and the operator can
#     still `exec` a shell for debugging. Distroless is tempting for
#     size but blocks the "exec into a running validator" workflow
#     that daily operations lean on.
#   - Non-root user `noded` (uid 1000) matches the recommended systemd
#     unit so bind-mounted volumes with 0755 perms just work.

# Update the tag and the digest together, with the go line of go.mod.
ARG GO_IMAGE=docker.io/library/golang:1.25.10-trixie@sha256:adc12eea75e38959793d88b5c15f9f8ad20fee5ece9d3d5ae05c7d7c2d430f4b
ARG DEBIAN_CODENAME=trixie

# ---- builder ----------------------------------------------------------
FROM ${GO_IMAGE} AS builder

# GOENV=off and an empty GOFLAGS keep settings from outside this file out.
ENV CGO_ENABLED=0 \
    GOAMD64=v1 \
    GOARM64=v8.0 \
    GOENV=off \
    GOFLAGS= \
    GOMODCACHE=/go/pkg/mod \
    GOTOOLCHAIN=local

WORKDIR /src

# Prime module cache in its own layer so source-only edits do not
# re-download deps.
COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
# A mainnet image needs --build-arg BUILD_TAGS=mainnet.
ARG BUILD_TAGS=""
ARG BUILD_GOOS=linux
# Empty means the architecture of the builder image.
ARG BUILD_GOARCH=""

# Match the ldflags Makefile uses so the container binary and the
# host make-build binary produce the same `noded version` output.
# No build cache is mounted: a release is always compiled from scratch.
RUN GOOS="${BUILD_GOOS}" GOARCH="${BUILD_GOARCH}" \
    go build \
      -mod=readonly \
      -trimpath \
      -buildvcs=false \
      -tags "${BUILD_TAGS}" \
      -ldflags "-s -w \
        -X github.com/cosmos/cosmos-sdk/version.Name=node \
        -X github.com/cosmos/cosmos-sdk/version.AppName=noded \
        -X github.com/cosmos/cosmos-sdk/version.Version=${VERSION} \
        -X github.com/cosmos/cosmos-sdk/version.Commit=${COMMIT} \
        -X github.com/cosmos/cosmos-sdk/version.BuildTags=${BUILD_TAGS}" \
      -o /out/noded \
      ./cmd/noded \
    && sha256sum /out/noded

# ---- artifact ---------------------------------------------------------
FROM scratch AS artifact

COPY --from=builder /out/noded /noded

# ---- runtime ----------------------------------------------------------
FROM docker.io/library/debian:${DEBIAN_CODENAME}-slim AS runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        jq \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1000 noded \
    && useradd  --uid 1000 --gid 1000 --home /home/noded --create-home --shell /bin/bash noded

COPY --from=builder /out/noded /usr/local/bin/noded

USER noded
WORKDIR /home/noded
ENV NODED_HOME=/home/noded/.node

# 26656 p2p / 26657 rpc / 1317 rest / 9090 grpc / 26660 prometheus
EXPOSE 26656 26657 1317 9090 26660

# Default entrypoint launches the node against the mounted home dir.
# Compose / K8s override this for `noded init`, `noded keys`, etc.
ENTRYPOINT ["noded"]
CMD ["start", "--home", "/home/noded/.node"]
