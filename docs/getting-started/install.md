---
title: Install with Docker Compose
label: Install with Docker Compose
description: Two containers, PostgreSQL and Pulseward. Nothing to configure for a local try-out.
order: 10
---

Requirements: Docker Engine 25 or newer with Compose 2.23.1 or newer. Download `compose.yaml` into an empty directory and start it:

```sh
mkdir pulseward && cd pulseward
curl -fsSLO https://raw.githubusercontent.com/pulseward/pulseward/main/compose.yaml
docker compose up -d --wait
```

Then open `http://localhost:8080/setup` and create the first account. It becomes the instance administrator.

## What Compose does

- Pulls the image `pulseward/pulseward` and starts PostgreSQL next to it.
- Generates the database password and the application encryption key on first start, and keeps them in volumes.
- Applies the database migrations at startup.
- Publishes the app on `127.0.0.1:8080` only. For access from other machines, see [Public install](public-install.md).

The Compose project is named `pulseward-host`. Keep that name stable: the volumes (`pgdata`, `app-data`, `db-auth`) belong to it.

## Pin a release

Compose uses the `latest` tag by default. To stay on one release line, set `PULSEWARD_VERSION` in a `.env` file next to `compose.yaml`:

```sh
# .env next to compose.yaml
PULSEWARD_VERSION=X.Y
```

## Change the port

```sh
# .env next to compose.yaml
PULSEWARD_PORT=8090
```

## Build from source

In a checkout of the repository:

```sh
docker compose up -d --build --wait
```

On a host with only the Compose file, point the build at a release tag:

```sh
PULSEWARD_BUILD_CONTEXT='https://github.com/pulseward/pulseward.git#vX.Y.Z' docker compose up -d --build --wait
```

## Email (optional)

Without email Pulseward works, but cannot send invitations, password reset links or email alerts. Enter your provider's SMTP server under **Account > Instance admin** and send a test email. For automated rollouts set the `PULSEWARD_SMTP_*` variables in `.env` instead (see [Configuration](../operations/configuration.md#email-smtp)); the page is then read-only.

With email, new accounts verify their address before they can accept invitations.

## Next

- [Public install behind an HTTPS proxy](public-install.md)
- [First steps](first-steps.md): organization, project and your first app
- [Back up the database and the key](../operations.md#backup) before you rely on it
