# syntax=docker/dockerfile:1

# One image for every container host: Render, Fly, Railway, Koyeb, Cloud Run or a
# plain VPS. It builds the static binary and serves the MCP endpoint; README.md
# has the commands under "Hosting".

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
# git lets the toolchain stamp the version from the tag in .git; a build without
# a checkout (a tarball) still works and reports "(devel)".
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags='-s -w' -o /out/explorerepo ./cmd/explorerepo
# With no arguments the entrypoint serves mcp on $PORT, the variable container
# hosts set; arguments replace that default, so "docker run IMAGE --version" and
# "docker run IMAGE mcp --http :9000" both work.
RUN printf '%s\n' \
        '#!/bin/sh' \
        'set -eu' \
        'if [ "$#" -eq 0 ]; then' \
        '  set -- mcp --http "0.0.0.0:${PORT:-8080}" --cache-dir /tmp/cache' \
        'fi' \
        'exec explorerepo "$@"' \
        > /out/entrypoint.sh && chmod 0755 /out/entrypoint.sh

FROM alpine:3
RUN apk add --no-cache ca-certificates \
 && adduser -D -H -u 10001 explorerepo
COPY --from=build /out/explorerepo /out/entrypoint.sh /usr/local/bin/
# The account has no home; point HOME at the writable temp dir so the default
# cache directory resolves when the command does not pass --cache-dir.
ENV HOME=/tmp
USER explorerepo
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
