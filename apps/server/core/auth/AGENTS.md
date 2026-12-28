# core/auth

Schema `auth`. Web: `apps/web/src/core/auth`.

## API tokens

- API tokens (`tokens.go`, `auth.api_tokens`, `pwt_` + SHA-256 hash, max 50 active per user, audited `auth.token.created/revoked`): `Authorization: Bearer pwt_...` authenticates as the token's user (cookies then ignored, no CSRF header needed), `Principal.TokenID/Scopes/TokenOrg` set.
  - Scopes are permission patterns (`kernel.ScopeMatch`: `*`, `<module>.*`, `*.*.view`, `<module>.*.view`, exact keys; each must match a registered permission, via `SetCatalog` wired in `cmd/pulseward`), optional org restriction and expiry.
  - The token keeps the creating session's sign-in method, so org sign-in policies apply.
- A token counts as 2FA only if its creating session had 2FA (`two_factor`) and 2FA is still on
- `revokeAll` (password change or reset, admin disable) revokes all tokens too; the account's public handlers (`GET /auth/session`, OAuth start/callback incl. identity linking) use `authenticateSession` (cookie only), never a token
- `DELETE /orgs/{org}/membership` (leave) is a session-only `User` route in tenancy, so neither tokens nor the org's session policy apply (a route whose permission is a `.view` must not change state for a token).
- Managed only in a session (`/account/tokens`, `/account/tokens/scopes`; UI Account > API tokens with the MCP setup snippet, Account > API reference reading `GET /api/v1/reference` from core/mcp), so a token never mints a token.
- Disabled users' tokens stop working.

## Instance admin

- `startSession` is the one gate refusing disabled users on every sign-in path; `Authenticate` drops their sessions.
- `/api/v1/auth/admin/users`: list, disable/enable, reset link. Disabling the last enabled instance admin answers 409 `last_admin`, locking the admin rows in the same order as `setInstanceAdmin`.
- `POST /auth/admin/users/{id}/admin {admin}` grants or revokes instance admin (recent auth, 409 `last_admin` for the last enabled admin, admin rows locked, audited `auth.user.admin_granted`/`auth.user.admin_revoked`).
- CLI for a locked-out admin: `pulseward admin promote <email>` and `pulseward admin reset [--disable-2fa] <email>` (Docker: `docker compose exec pulseward docker-entrypoint.sh admin ...`). Reset prints a one-time 1 h link and revokes every session and token (`revokeAll`); 2FA stays on unless `--disable-2fa` (lost second factor and no recovery codes), which deletes TOTP, recovery codes and all passkeys. Audited without actor, `via: "cli"`, `twoFactorDisabled`.
- With SMTP the account owner gets a security notice mail (tag `auth.security_notice`) after a password change, 2FA turned off, the authenticator app removed, a passkey added or removed, or a new API token.
- `GET /auth/admin/mail`: `mail.Settings` (enabled, env, host, port, username, hasPassword, from, tls) plus `openSignup`; the admin page warns when open sign-up runs without SMTP. `PUT /auth/admin/mail` (recent auth, audited `auth.mail.updated` with host and `previousHost`). `POST /auth/admin/mail/test`: a test email to the admin's own address via core/mail's `SendNow`, audited `auth.mail.tested`.
- Instance settings (`settings.go`, `auth.settings`, migration 0010: one row per key, `value` jsonb, `updated_at`, `updated_by`; no row = default): `GET/PUT /auth/admin/settings` (absent field = unchanged, audited `auth.settings.updated`). A module's setting is a `kernel.Setting` returned from its `Settings()` (`kernel.Configurable`), nothing else: these routes list, validate and save them as `settings` (key -> value, null = default; needs recent auth), the web groups them by the key's ending (`core/auth/account/settings.tsx`).
  - `LoadSettings` runs before the modules start and must succeed (with defaults, retention could delete data to be kept); `Run` reloads every 30 s for the other instances. An environment variable that is set wins (`Locked`).
  - `instance_name` (default "Pulseward", max 40 characters): the installed app's name and the end of the browser tab's title. `InstanceName(ctx)` (cached 30 s) is read by `httpserver`'s `spa`. Public: the sign-in page's title shows it.
- `GET /auth/admin/geoip` (`clientinfo.Status()`), `POST /auth/admin/geoip/check` (audited `auth.geoip.checked`, 409 outside download mode).

## Sessions and sign-in

- 2FA is on while the account has TOTP or a passkey: ask the `twoFactorOn` SQL condition (`auth.go`), never one table alone.
- Sessions store their sign-in method (`password`, `passkey`, `oauth:<id>`) and `two_factor` (signed in with a passkey, passed a second factor, or added the account's first factor; `Principal.TwoFactor` = that and 2FA still on, so sessions older than the 2FA never count; adding the first factor signs out the user's other sessions and creates the recovery codes, `firstFactorAdded`).
- Adding or removing a factor, or unlinking an identity, locks the user row first (`lockPasskeyOwner`), so there is one first and one last factor. It also refuses a session revoked meanwhile (401): the router checks the session before the body has arrived, and a client can hold the body back until after a reset. Recovery codes go with the last factor. The last way in (password, identity, passkey) cannot be removed; unlinking counts a passkey only while WebAuthn is available.
- A new sign-in revokes the browser's previous session.
- Sensitive account changes (2FA setup, recovery codes, linking an identity, setting a first password without a code, adding or removing a passkey, creating an API token) need a sign-in or `POST /account/reauth` (passkey or 2FA code when 2FA is on, else password; 409 `reauth_sign_in` for accounts with neither) within 10 minutes (`requireRecentAuth`, 403 `reauth_required`, 401 for a session revoked meanwhile; the web's `useReauth` in `core/auth/account/reauth.tsx` asks and retries).
- First password: with TOTP a code is required; with only passkeys a code or a recent sign-in (so it need not cost a recovery code).
- Wrong second-factor codes are counted in `auth.totp.failures` (10 per hour, then 429, in `verifySecondFactor` for every caller); recovery codes are stored as HMAC under a derived key (older plain SHA-256 rows still verify until regenerated). An `auth.totp` row without a secret only counts failures (accounts without TOTP): `totpOn` means `enabled_at IS NOT NULL`, never that a row exists.
- Password sign-in failures (only failures) are limited per (email, source) and, higher, per email, counted in Postgres (`auth.login_failures`, migration 0008, HMAC keys, fixed window from the first failure, pruned after a day) so every instance shares them; other limiters stay in memory.
- Rate limiters are `internal/ratelimit.Window` (sliding window; also used by tenancy and notify).

## Passkeys

- `passkeys.go`, migration 0011: `auth.passkeys`, `auth.passkey_challenges`. User verification is required; the user handle is the user ID as text. At most 10 per user.
- Available only when `newWebAuthn(BaseURL)` accepts it (https, or http on `localhost`; a domain). Else the passkey routes answer 404 `passkeys_unavailable` and `GET /auth/providers` has `passkeyOrigin: ""`.
- The web shows passkeys only when `passkeyOrigin` equals `location.origin`: with Vite, set `PULSEWARD_BASE_URL` to the Vite address, or use the built binary.
- Routes: `POST /auth/passkey/options`, `POST /auth/passkey` (sign-in without email); `POST /auth/setup/options`, `POST /auth/register/options` (then `setup`/`register` take `passkey` instead of `password`); `GET /auth/login/2fa`, `POST /auth/login/2fa/options` (then `POST /auth/login/2fa {passkey}`); `POST /account/reauth/options`; `GET/POST /account/passkeys`, `POST /account/passkeys/options`, `DELETE /account/passkeys/{id}` (session only).
- A challenge works once, for one purpose and, where bound, one session: cookie `pw_passkey`, 5 minutes. `takeChallenge` runs before the answer is verified, so a refused attempt uses it up.
- Passkey confirmations (second factor, reauth) have their own rate limit, so wrong codes do not lock them out.
- Tests use `passkeyEnv` (`passkey_env_test.go`): `newEnv`'s `127.0.0.1` cannot do WebAuthn.

## Password reset, email, account changes

- Using a reset link (`resetPassword`) also unlinks the user's identities and invalidates their other reset links (`revokeAll`); creating one changes nothing. TOTP, recovery codes and passkeys stay: the mailbox alone must not get past the second factor. While the account has a passkey, a self-service link does not verify the address: a passkey signs in on its own, and someone else may have signed up with the address and added it. The mail says so; `admin reset --disable-2fa` clears such an account.
- Forgot password (`mail.go`, only with SMTP; `GET /auth/providers` says `passwordReset`, the sign-in page then links `/forgot-password`): `POST /auth/forgot-password {email}` answers the same for every address and looks up and mails after responding (no timing signal), limited per IP (10/h) and per address (3/h).
  - An account with a password or without linked identities (passkey only) gets a 30-minute link (one self-service link at a time: `created_by` NULL), one with identities and no password a hint to sign in with its provider (a link would unlink it; an unverified account with a passkey gets the link anyway, its identities may be someone else's), a disabled account nothing; audited `auth.password_reset.requested` without actor.
- Forgot-password mail is prepared by at most 4 background goroutines (`resetSlots`; more are dropped with a log line).
- Email verification (`verify.go`, migration 0007, `auth.users.email_verified_at`, existing users verified on upgrade; `emailVerified` in the account/session user): verified by instance setup, a sign-in provider asserting the account's own address as verified (new OAuth users, sign-in with a known identity, linking), using a self-service reset link (`created_by` NULL: it was mailed; not while the account has a passkey), or the link mailed at password sign-up (`/verify-email/<token>`, SHA-256 hash in `auth.email_verifications`, 24 h, one use, a new link replaces the old; `POST /auth/verify-email {token}` public, `POST /account/verify-email` resends, 3/h per user, 409 `mail_disabled`/`already_verified`; audited `auth.email.verified`).
- An invitation link never verifies (the inviter sees it).
- `EmailVerified(ctx, userID)` is read by tenancy through the Directory (`emailVerifier`)
- `GET /auth/providers` says `emailVerification` (SMTP on)
- Account changes (`profile.go`, all session only, recent sign-in needed): `POST /account/email {email}` answers `sent` (SMTP: the link in the mail to the new address does it, `/verify-email/<token>` as at sign-up; a sealed `emailChange`, nothing stored, void once the address, its verification or the password changed, so single-use; the old address is mailed at the request and after the change, and its reset links die) or `changed` (no SMTP: at once, unverified).
  - 5/h per user, audited `auth.email.change_requested`/`auth.email.changed` without addresses. `DELETE /account {confirm: <email>}` deletes the user row after `tenancy.RemoveUser` (every org as on leaving, in auth's transaction) and answers 409 `last_owner` (names the orgs) or `last_admin`.
  - A new table with a user reference decides between `ON DELETE CASCADE` and `SET NULL`; audited `auth.user.deleted`. `DELETE /account/sessions` signs out all other sessions (API tokens stay), audited `auth.session.others_revoked`.

## Other

- `GET /api/v1/geoip` (signed in) names the providers of the configured geolocation databases (`{sources: [{name, url}]}`, from the mmdb metadata) and with `?ip=` adds `location` (the IP page's geo/ASN summary).
- Web: an account page is listed twice: the tabs in `core/auth/account/layout.tsx` and `accountNav` in `core/shell/account-nav.ts` (sidebar and quick menu); add new pages to both (the instance admin page: `accountPages(instanceAdmin)` there). The rest of the web imports only `core/auth/routes.tsx`.
