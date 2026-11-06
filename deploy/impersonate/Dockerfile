# syntax=docker/dockerfile:1
#
# impersonate-proxy: in-stack uTLS MITM CONNECT proxy. Every tool that honours
# HTTPS_PROXY (nuclei, httpx, ffuf, sqlmap, curl) then presents a Chrome
# ClientHello and Chrome h2 fingerprint instead of its own Go/Python one.
#
# Upstream is ytkoka/impersonate-proxy (MIT). Source is fetched at a pinned
# commit rather than vendored, so this image tracks one reviewed revision and
# nothing from `main` can drift in unnoticed.
#
# Build context is this directory (the image needs no repo files):
#   docker build -t kudeta-impersonate:local deploy/impersonate

# Both base images are digest-pinned (multi-arch index) so a retag upstream
# cannot change what we build against.
ARG GO_VERSION=1.25
FROM golang:${GO_VERSION}-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59 AS build

# Full 40-char commit SHA. Bump deliberately, never a branch or tag.
ARG SRC_REPO=https://github.com/ytkoka/impersonate-proxy.git
ARG SRC_SHA=cfd1df7c14d023de265c16a559e579aa059e65a1

RUN apk add --no-cache git
WORKDIR /src

# Fetch exactly that commit and verify the checkout really is that commit: a
# force-pushed or mistyped SHA fails the build instead of silently shipping
# different code. --depth 1 keeps the layer small.
RUN git init -q \
 && git remote add origin "$SRC_REPO" \
 && git fetch -q --depth 1 origin "$SRC_SHA" \
 && git checkout -q FETCH_HEAD \
 && test "$(git rev-parse HEAD)" = "$SRC_SHA"

RUN go mod download

ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
      go build -trimpath -ldflags="-s -w" -o /out/impersonate-proxy .

# /data holds ca.crt + ca.key. Pre-create it owned by the runtime uid so the
# first run can generate the CA even when the volume is populated by Docker
# root (distroless:nonroot runs as 65532 and has no shell to chown with).
RUN mkdir -p /data && chown 65532:65532 /data

# Distroless static: no shell, no libc, CA bundle from the base image.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/impersonate-proxy /impersonate-proxy
COPY --from=build --chown=65532:65532 /data /data
# Default config baked in, world-readable (the container is uid 65532): a bare
# `docker run` works, and a compose `configs:` mount or -v overrides it.
COPY --chmod=0644 config.yaml /config.yaml

EXPOSE 8080 8081
ENTRYPOINT ["/impersonate-proxy"]
CMD ["-config", "/config.yaml"]
