FROM node:24-bookworm-slim AS web
WORKDIR /src
RUN corepack enable
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY apps/web/package.json apps/web/
COPY packages/security-sdk/package.json packages/security-sdk/
COPY third_party/ third_party/
RUN pnpm install --frozen-lockfile
COPY apps/web/ apps/web/
COPY packages/security-sdk/ packages/security-sdk/
RUN pnpm --filter web build

FROM golang:1.27.4 AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/server/ apps/server/
COPY --from=web /src/apps/server/internal/webui/dist/ apps/server/internal/webui/dist/
RUN CGO_ENABLED=0 go build -tags timetzdata -trimpath -ldflags="-s -w" -o /pulseward ./apps/server/cmd/pulseward

FROM alpine:3.23
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=server /pulseward /usr/local/bin/pulseward
COPY --chmod=755 scripts/docker-entrypoint.sh /usr/local/bin/
RUN mkdir -p /var/lib/pulseward && chown 10001:10001 /var/lib/pulseward && chmod 700 /var/lib/pulseward
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
