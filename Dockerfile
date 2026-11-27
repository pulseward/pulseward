# Build stages run on the builder's platform; only the Go binary is compiled for the target, so an
# arm64 image needs no emulation (add linux/arm64 to the release workflow's platforms).
FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS web
WORKDIR /src
RUN corepack enable
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY apps/web/package.json apps/web/
COPY packages/security-sdk/package.json packages/security-sdk/
RUN pnpm install --frozen-lockfile
COPY apps/web/ apps/web/
COPY packages/security-sdk/ packages/security-sdk/
RUN pnpm --filter web build

FROM --platform=$BUILDPLATFORM golang:1.27.4 AS server
ARG TARGETOS TARGETARCH
# Shown by "pulseward version" and GET /api/v1/version; the release workflow passes the tag's version.
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/server/ apps/server/
COPY --from=web /src/apps/server/internal/webui/dist/ apps/server/internal/webui/dist/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags timetzdata -trimpath -ldflags="-s -w -X github.com/pulseward/pulseward/apps/server/internal/config.Version=${VERSION}" -o /pulseward ./apps/server/cmd/pulseward
RUN mkdir -p /data

FROM alpine:3.24
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=server /pulseward /usr/local/bin/pulseward
COPY --chmod=755 scripts/docker-entrypoint.sh /usr/local/bin/
# No RUN in this stage: it would execute on the target platform (emulated for a foreign one).
COPY --from=server --chown=10001:10001 --chmod=700 /data /var/lib/pulseward
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
