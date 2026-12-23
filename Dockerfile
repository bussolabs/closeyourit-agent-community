# syntax=docker/dockerfile:1
# Base images are pinned by digest, not only by name: a name can be moved to other content, a digest
# cannot (CYAG-30). The tag next to it says which version it is; Dependabot (.github/dependabot.yml)
# proposes the new digest when the tag moves. internal/ci refuses a FROM without a digest.
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build \
      -ldflags "-s -w -X github.com/bussolabs/closeyourit-agent/internal/version.Version=${VERSION}" \
      -o /closeyourit-agent ./cmd/closeyourit-agent

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
# Links the ghcr.io package to the public repository, which makes its page and visibility follow it (CYRA-914 P23).
LABEL org.opencontainers.image.source="https://github.com/bussolabs/closeyourit-agent-community" \
      org.opencontainers.image.description="CloseYourIt server monitoring agent" \
      org.opencontainers.image.licenses="MIT"
# smartmontools for SMART (the agent shells out to smartctl); tzdata for correct timestamps;
# su-exec drops root once the entrypoint has prepared data folder and container access.
RUN apk add --no-cache smartmontools tzdata su-exec
# The agent runs as this unprivileged user (CYAG-30). Fixed ids, so a volume or a bind mount can be
# prepared for it from the host.
RUN addgroup -S -g 10001 closeyourit \
 && adduser -S -D -H -u 10001 -G closeyourit -h /var/lib/closeyourit-agent -s /sbin/nologin closeyourit \
 && mkdir -p /var/lib/closeyourit-agent \
 && chown closeyourit:closeyourit /var/lib/closeyourit-agent \
 && chmod 0700 /var/lib/closeyourit-agent
COPY --from=build /closeyourit-agent /usr/local/bin/closeyourit-agent
COPY script/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
# Persistent data (fingerprint id, host credential, pending actions): mount a volume here. Declared
# explicitly: if it is not writable the agent stops with a clear error instead of falling back to a
# folder that disappears with the container (CYAG-30).
ENV CYI_AGENT_DATA_DIR=/var/lib/closeyourit-agent
VOLUME /var/lib/closeyourit-agent
# The health check goes through the entrypoint too, so it runs as the agent user, not as root.
HEALTHCHECK --interval=120s --timeout=10s --start-period=90s \
  CMD ["/usr/local/bin/docker-entrypoint.sh", "health"]
# Starts as root only to hand the data folder (volumes written by images before CYAG-30 belong to
# root) and the container engine socket to the agent user, then drops root for good: see
# script/docker-entrypoint.sh.
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
