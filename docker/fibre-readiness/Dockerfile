# Builds the fibre-readiness tool (tools/fibre-readiness) the way
# standalone.Dockerfile builds celestia-appd: cgo, linked statically against
# musl, so the binary also runs outside this image.
#
# Build from a full clone (not a linked worktree) at a clean tag: the report's
# tool_commit is HEAD of the build context.
#
# The static binary alone, into ./build: make build-fibre-readiness-docker
ARG BUILDER_IMAGE=docker.io/golang:1.26.11-alpine3.24
ARG RUNTIME_IMAGE=docker.io/alpine:3.24

# xx cross-compiles the cgo build for the target platform without emulation.
FROM --platform=$BUILDPLATFORM docker.io/tonistiigi/xx:1.10.0@sha256:40fe21f44bb8cddf1eb1226db190d0a984118f62ee02a91b77d99448d28264a6 AS xx

# hadolint ignore=DL3006
FROM --platform=$BUILDPLATFORM ${BUILDER_IMAGE} AS builder
# hadolint ignore=DL3067
COPY --from=xx / /

ENV CGO_ENABLED=1
ENV GO111MODULE=on
# hadolint ignore=DL3018
RUN apk update && apk add --no-cache \
    clang \
    git \
    lld \
    make
WORKDIR /celestia-app

# cache go module dependencies
COPY go.mod go.sum ./
COPY docker/download-go-modules.sh /usr/local/bin/download-go-modules.sh
RUN sh /usr/local/bin/download-go-modules.sh

COPY . .

ARG TARGETPLATFORM
# hadolint ignore=DL3018
RUN xx-apk add --no-cache gcc linux-headers musl-dev

# The greps fail a build without cgo, and one without .git in the build
# context: the report names the commit the tool was built from.
# hadolint ignore=DL4006
RUN xx-go --wrap && \
    make build-fibre-readiness STATIC=true && \
    xx-verify --static build/fibre-readiness && \
    go version -m build/fibre-readiness | grep -q CGO_ENABLED=1 && \
    go version -m build/fibre-readiness | grep -q vcs.revision

FROM scratch AS binary
COPY --from=builder /celestia-app/build/fibre-readiness /fibre-readiness

# hadolint ignore=DL3006
FROM ${RUNTIME_IMAGE} AS runtime
# The S3 endpoint is HTTPS. /out takes the report when it is not a bind mount
# of a directory the --user can write to.
# hadolint ignore=DL3018
RUN apk add --no-cache ca-certificates && mkdir -m 1777 /out
COPY --from=builder /celestia-app/build/fibre-readiness /bin/fibre-readiness
# Bind mounts: the fibre home at /fibre, and a directory for the report at /out.
# No USER: run it as the user that owns the fibre home (docker run --user).
ENV FIBRE_HOME=/fibre
WORKDIR /out
ENTRYPOINT [ "/bin/fibre-readiness" ]
