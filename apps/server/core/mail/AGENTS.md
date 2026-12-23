# core/mail

Email over the operator's SMTP server, sealed outbox and worker. No routes, no permissions.

- SMTP is set on the instance admin page (`mail.settings`, one row, migration 0002; `Settings()`/`Save()` used by auth's `GET/PUT /auth/admin/mail`; password sealed, write-only, kept only while host and username stay the same; applied at once, other instances `Reload` every 30 s and at startup from `cmd/pulseward`), or by `PULSEWARD_SMTP_HOST/PORT/USERNAME/PASSWORD/FROM/TLS`, which then win and make `Save` answer 409 `mail_env` (the page greys out; `LoadConfig` fails startup on mistakes and needs `PULSEWARD_BASE_URL`; `none` refuses a password unless the host is localhost).
- The current configuration is an atomic pointer (`m.cfg()`), so `Enabled()` changes at runtime: callers check it per request.
- Implements `kernel.Mailer` as `Deps.Mail` (created first in `cmd/pulseward`): `Send` seals the message (AES-GCM, key derived from `PULSEWARD_SECRET_KEY`) into `mail.outbox` and returns.
  - The worker (`SKIP LOCKED` + lease, sequential, backoff 1m/4m/16m/64m, 5 attempts, permanent on 5xx and TLS/config errors) claims one message at a time (the 3-minute lease outlasts one SMTP conversation, dial 15 s + session 60 s, so no instance sends a message twice) and sends with stdlib `net/smtp` (implicit TLS or required STARTTLS, AUTH PLAIN, all recipients in one transaction), wipes the body once sent or failed and keeps metadata (tag, recipient count, status, attempts, error) 7 days.
- `SendNow` delivers synchronously (the admin test email) and `SendEach` too, one message per recipient (own `To`) as separate transactions in one SMTP conversation, returning one error per recipient (notify's Email channels) and `Status()` gives host and sender, handed over by setters (`notify.SetMail`, `auth.SetMail`).
- Errors name the stage and reply code or a coarse class ("SMTP connection failed", "SMTP TLS handshake failed", "timed out", invalid certificate), never the server's reply text (it may echo addresses) or network details (host IPs, certificate names: org admins read the delivery log); the detail is logged server-side once (`detail`); logs carry outbox IDs and tags only.
- `kernel.Mail.Unsubscribe` (absolute https URL, http only with an http `PULSEWARD_BASE_URL`, printable ASCII without `<>,"`, else `Send` refuses) adds `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`.
- `ValidAddress` is the address rule callers check user input with.
- Messages: text/plain or multipart/alternative, quoted-printable UTF-8, RFC 2047 subject and sender name, Date, Message-ID.
- Without SMTP `Enabled()` is false and `Send` drops the mail, so callers hide email features.
- Tests: a fake SMTP server (`mail_test.go`).
