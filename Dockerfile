# Kite in a container: `kite serve` with the dashboard on port 7878.
#
#   docker run -p 7878:7878 -v kite-data:/home/kite/.kite \
#     -v "$PWD:/home/kite/work" ghcr.io/devmoos/kite
#
# The Go build runs on the build machine and cross-compiles, so no emulation
# is needed for it.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/devmoos/kite/internal/version.Version=$VERSION -X github.com/devmoos/kite/internal/version.Commit=$COMMIT" \
      -o /out/kite ./cmd/kite

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# the tools the agent uses in a workspace, and bubblewrap for isolation where
# the container runtime allows user namespaces (kite doctor shows what is active)
RUN apk add --no-cache bash ca-certificates git ripgrep bubblewrap tini \
 && adduser -D -h /home/kite kite \
 && mkdir -p /home/kite/.kite /home/kite/work \
 && chown -R kite:kite /home/kite
COPY --from=build /out/kite /usr/local/bin/kite
USER kite
ENV KITE_HOME=/home/kite/.kite
WORKDIR /home/kite/work
VOLUME ["/home/kite/.kite"]
EXPOSE 7878
ENTRYPOINT ["/sbin/tini", "--", "kite"]
CMD ["serve", "--addr", "0.0.0.0:7878"]

LABEL org.opencontainers.image.title="Kite" \
      org.opencontainers.image.description="A lightweight, secure, cost-aware agent runtime for coding and automation" \
      org.opencontainers.image.source="https://github.com/devmoos/kite" \
      org.opencontainers.image.licenses="Apache-2.0"
