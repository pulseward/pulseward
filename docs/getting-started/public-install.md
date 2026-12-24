---
title: Public install behind an HTTPS proxy
label: Public install (HTTPS)
description: Set the public URL, put an HTTPS reverse proxy in front of the loopback port, and complete setup before you open access.
order: 20
---

Compose publishes Pulseward on `127.0.0.1:8080` only. For anything public, put an HTTPS reverse proxy in front and tell Pulseward its public URL. **Complete setup at `/setup` before you open access to others**: the first account becomes the instance administrator.

## Set the public URL

```sh
# .env next to compose.yaml
PULSEWARD_BASE_URL=https://pulseward.example.com
PULSEWARD_PORT=8080   # loopback port your HTTPS proxy points at
```

`PULSEWARD_BASE_URL` is used for links in alerts and emails, DSNs, OAuth callbacks, and `https` makes cookies `Secure`. Restart after changing it: `docker compose up -d --wait`.

## Option 1: the bundled Caddy

`compose.yaml` has an opt-in Caddy service that gets certificates automatically. Point your domain's DNS at the host, set `PULSEWARD_BASE_URL` to the `https://` URL and start with the `caddy` profile:

```sh
# .env next to compose.yaml
PULSEWARD_BASE_URL=https://pulseward.example.com
PULSEWARD_TRUST_PROXY=true
```

```sh
docker compose --profile caddy up -d --wait
```

Caddy listens on ports 80 and 443. It also issues certificates on demand for the custom domains of your status pages, but only for domains Pulseward confirms.

## Option 2: your own proxy

- Forward to `127.0.0.1:8080` (or your `PULSEWARD_PORT`).
- Set `PULSEWARD_TRUST_PROXY` to the number of proxies in front that append `X-Forwarded-For`: `true` (= 1) for one, `2` for Cloudflare in front of your own. Without a proxy leave it `false`. A wrong number shows the proxy's address (too low) or lets clients choose theirs (too high).
- OTLP/gRPC needs HTTP/2 all the way: forward HTTP/2 to the app as cleartext h2c. OTLP over HTTP works through any proxy.
- Allow request bodies up to 20 MB (nginx: `client_max_body_size 20m`) for Sentry envelopes and source map uploads.

Caddy:

```
pulseward.example.com {
    reverse_proxy h2c://127.0.0.1:8080
}
```

With nginx, send the gRPC paths (`/opentelemetry.proto.collector.`) with `grpc_pass grpc://127.0.0.1:8080` and the rest with `proxy_pass`. More in the [operations guide](../operations.md#reverse-proxy).

## Sign-up

By default, sign-up needs an invitation. `PULSEWARD_OPEN_SIGNUP=true` lets anyone register (with Compose, set it in a [`compose.override.yaml`](../operations/configuration.md)). Do not combine open sign-up with an instance without SMTP: without email nothing can verify addresses, so anyone could register someone else's address and accept the invitations sent to it.

## Security contact

Set `PULSEWARD_SECURITY_CONTACT` (a `mailto:` or `https:` URI) to serve `/.well-known/security.txt` for your installation (with Compose, in a [`compose.override.yaml`](../operations/configuration.md)).
