# Server core

The shared services product modules reach only through the kernel. Each package below has its own `AGENTS.md`; read it before changing that package.

| Package | Implements | Role |
|---|---|---|
| `auth` | `kernel.Authenticator` | users, sessions, passwords, passkeys, OAuth/OIDC, 2FA, email verification, personal API tokens (`pwt_`), instance admin API |
| `tenancy` | `kernel.Tenancy` (incl. `Can`), `kernel.KeyAuthenticator` | orgs, projects, environments, memberships, roles, grants, invitations, project API keys; the access model |
| `audit` | `kernel.Auditor` | audit log storage and API |
| `mail` | `kernel.Mailer` (`Deps.Mail`) | SMTP email with a sealed outbox |
| `notify` | `kernel.Notifier` (`Deps.Notify`), `kernel.ChannelImporter` | org notification channels, delivery outbox, all formatting, silences |
| `notifications` | `kernel.UserNotifier` (`Deps.UserNotify`) | personal in-app notifications |
| `usage` | `kernel.Usage` (`Deps.Usage`) | metering, per-org quotas and retention |
| `archive` | `kernel.Archive` (`Deps.Archive`) | copies data of an organization to its S3 bucket or the server's archive directory before retention deletes it |
| `mcp` | - | MCP endpoint, API reference, OpenAPI, version route; no schema, no permissions |

- Creation order in `apps/server/cmd/pulseward` matters: mail first, notify right after audit (so every later module gets it), then notifications, usage and archive; core modules before products. Links between core packages are setters called there (`SetMail`, `SetCore`, `SetModules`, `SetTenancy`).
- The server (`newServer`) speaks HTTP/1.1 and cleartext HTTP/2 (h2c with prior knowledge) for gRPC clients.
