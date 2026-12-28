# syntax=docker/dockerfile:1
#
# Multi-stage build: a full Go toolchain compiles a static binary, and only
# that binary ships in a minimal, non-root runtime image (no shell, no
# package manager, ~2 MB base). Build from the repository root:
#   docker build -t p2pfs-node:dev .
# For reproducible production builds, pin both images by digest (@sha256:...).

ARG GO_VERSION=1.24
FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src

# Dependencies first: this layer is cached until go.mod/go.sum change.
COPY source/go.mod source/go.sum ./
RUN go mod download && go mod verify

COPY source/ ./
# CGO off = fully static binary that runs on distroless/scratch.
# -trimpath removes local paths from the binary; -s -w strips debug symbols.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/node ./cmd/node \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/p2pctl ./cmd/p2pctl \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/node /out/p2pctl /usr/local/bin/
# Named volumes copy this directory's ownership on first use, so the
# non-root user (65532) can write to /data.
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
VOLUME ["/data"]
# Same ports in every container: each has its own network namespace.
EXPOSE 8080/tcp 7070/tcp 7070/udp 9090/tcp
ENV NODE_HTTP_ADDR=0.0.0.0:8080 \
    NODE_TCP_ADDR=0.0.0.0:7070 \
    NODE_UDP_ADDR=0.0.0.0:7070 \
    NODE_GRPC_ADDR=0.0.0.0:9090 \
    NODE_DATA_DIR=/data
HEALTHCHECK --interval=5s --timeout=2s --start-period=3s --retries=3 CMD ["/usr/local/bin/node", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/node"]
