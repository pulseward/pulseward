// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

var (
	errNotFound   = kernel.Errorf(http.StatusNotFound, "not_found", "Not found, or you have no access.")
	errWrongCode  = kernel.Invalid(map[string]string{"code": "is wrong"})
	errNo2FA      = kernel.Errorf(http.StatusConflict, "two_factor_disabled", "Two-factor authentication is not enabled.")
	errHas2FA     = kernel.Errorf(http.StatusConflict, "two_factor_enabled", "Two-factor authentication is already enabled.")
	errLastMethod = kernel.Errorf(http.StatusConflict, "last_sign_in_method", "This is your only way to sign in. Set a password or link another account first.")
	errSignedOut  = kernel.Errorf(http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
	errReauth     = kernel.Errorf(http.StatusForbidden, "reauth_required", "Confirm it's you first.")
	// Wrong second-factor codes are counted across requests and restarts (auth.totp.failures).
	errTooManyCodes = kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many wrong codes. Try again in an hour.")
)

const (
	recoveryCodeCount = 10
	// reauthTTL: how long a sign-in or a confirmation (POST /account/reauth) allows sensitive changes.
	reauthTTL = 10 * time.Minute
	// maxCodeFailures wrong second-factor codes within codeFailureWindow block further codes until
	// the window has passed since the last failure.
	maxCodeFailures   = 10
	codeFailureWindow = time.Hour
)

func principal(r *http.Request) kernel.Principal {
	p, _ := kernel.PrincipalFrom(r.Context())
	return p
}

func (m *Module) getAccount(w http.ResponseWriter, r *http.Request) error {
	u, err := m.userByID(r.Context(), principal(r).UserID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, u)
	return nil
}

func (m *Module) patchAccount(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name string `json:"name"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	f := map[string]string{}
	validName(f, in.Name)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	uid := principal(r).UserID
	if _, err := m.deps.Pool.Exec(r.Context(), `UPDATE auth.users SET name = $2, updated_at = now() WHERE id = $1`,
		uid, strings.TrimSpace(in.Name)); err != nil {
		return err
	}
	m.audit(r.Context(), uid, kernel.AuditEvent{Action: "auth.user.updated", TargetType: "user", TargetID: uid,
		Meta: map[string]any{"name": strings.TrimSpace(in.Name)}})
	return m.getAccount(w, r)
}

// revokeAll revokes every session of userID except keep (may be "") and every API token, and drops pending 2FA logins.
func (m *Module) revokeAll(ctx context.Context, tx pgx.Tx, userID, keep string) error {
	if _, err := tx.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now()
		WHERE user_id = $1 AND revoked_at IS NULL AND id::text <> $2`, userID, keep); err != nil {
		return err
	}
	// API tokens too: a password change or reset (or disabling the user) must lock out whoever had access.
	if _, err := tx.Exec(ctx, `UPDATE auth.api_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth.pending_logins WHERE user_id = $1`, userID); err != nil {
		return err
	}
	// Other reset links too: one leaked link must not outlive a reset with another.
	_, err := tx.Exec(ctx, `UPDATE auth.password_resets SET used_at = now() WHERE user_id = $1 AND used_at IS NULL`, userID)
	return err
}

// has2FA reports whether the user has two-factor authentication enabled (Principal.TwoFactor says
// whether the session passed it).
func (m *Module) has2FA(ctx context.Context, userID string) (bool, error) {
	var on bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users u WHERE u.id = $1 AND `+twoFactorOn+`)`, userID).Scan(&on)
	return on, err
}

// requireRecentAuth guards changes that hand out a lasting way in (an authenticator, recovery codes,
// a linked account, a first password, an API token): a stolen session alone must not be enough. The session must have signed in or
// confirmed with a password, 2FA code or passkey (reauth) within reauthTTL.
//
// A session revoked since the router checked it is refused too: a client can hold its request body
// back until after a password reset.
func (m *Module) requireRecentAuth(ctx context.Context, sessionID string) error {
	var recent bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT coalesce(reauth_at, created_at) > now() - make_interval(secs => $2)
		FROM auth.sessions WHERE id = $1 AND revoked_at IS NULL`, sessionID, reauthTTL.Seconds()).Scan(&recent)
	if errors.Is(err, pgx.ErrNoRows) {
		return errSignedOut
	}
	if err != nil {
		return err
	}
	if !recent {
		return errReauth
	}
	return nil
}

func (m *Module) reauthOptions(w http.ResponseWriter, r *http.Request) error {
	if m.webauthn == nil {
		return errPasskeysOff
	}
	p := principal(r)
	if !m.allowAccount("reauth-options:user:"+p.UserID, limitPerIP) {
		return errRateLimited
	}
	return m.passkeyOptions(w, r, purposeReauth, p.SessionID, p.UserID)
}

// reauth confirms the session's user: a passkey or the 2FA code when 2FA is on (a password alone
// must not unlock what 2FA protects), else the password. Accounts with neither sign in again (409).
func (m *Module) reauth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		Password string          `json:"password"`
		Code     string          `json:"code"`
		Passkey  json.RawMessage `json:"passkey"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	passkey := len(in.Passkey) > 0
	if passkey && m.webauthn == nil {
		return errPasskeysOff
	}
	if !passkey && !m.allowAccount("reauth:user:"+p.UserID, limitPerEmail) {
		return errRateLimited
	}
	var hash *string
	var twoFactor bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT password_hash, `+twoFactorOn+`
		FROM auth.users u WHERE id = $1`, p.UserID).Scan(&hash, &twoFactor); err != nil {
		return err
	}
	switch {
	case passkey:
		if err := m.confirmPasskey(w, r, purposeReauth, p.SessionID, p.UserID, in.Passkey); err != nil {
			return err
		}
	case twoFactor:
		if in.Code == "" {
			return kernel.Invalid(map[string]string{"code": "is required"})
		}
		valid, err := m.verifySecondFactor(ctx, p.UserID, in.Code)
		if err != nil {
			return err
		}
		if !valid {
			return errWrongCode
		}
	case hash != nil:
		if in.Password == "" {
			return kernel.Invalid(map[string]string{"password": "is required"})
		}
		if !verifyPassword(*hash, truncate(in.Password, 1024)) {
			return kernel.Invalid(map[string]string{"password": "is wrong"})
		}
	default:
		return kernel.Errorf(http.StatusConflict, "reauth_sign_in", "Sign in again with your linked account to confirm it's you.")
	}
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE auth.sessions SET reauth_at = now() WHERE id = $1`, p.SessionID); err != nil {
		return err
	}
	return ok(w, "ok")
}

func (m *Module) changePassword(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
		// Code (TOTP or recovery code) proves identity when setting a first password on an account
		// with 2FA. Required with an authenticator app; an account with only a passkey can do
		// without it after a recent sign-in, or a password would cost it a recovery code.
		Code string `json:"code"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowAccount("password:user:"+p.UserID, limitPerEmail) {
		return errRateLimited
	}
	var current *string
	var totp, passkey bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT u.password_hash, `+totpOn+`, `+hasPasskey+` FROM auth.users u WHERE u.id = $1`,
		p.UserID).Scan(&current, &totp, &passkey); err != nil {
		return err
	}
	byCode := current == nil && (totp || passkey && in.Code != "")
	f := map[string]string{}
	if current != nil {
		if in.CurrentPassword == "" {
			f["currentPassword"] = "is required"
		} else if !verifyPassword(*current, truncate(in.CurrentPassword, 1024)) {
			f["currentPassword"] = "is wrong"
		}
	} else if byCode {
		if in.Code == "" {
			f["code"] = "is required"
		} else if valid, err := m.verifySecondFactor(ctx, p.UserID, in.Code); err != nil {
			return err
		} else if !valid {
			f["code"] = "is wrong"
		}
	}
	validPassword(f, "newPassword", in.NewPassword)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	// A first password without a code has no proof of identity in the request: only after a recent
	// sign-in or confirmation, so a stolen session cannot turn itself into a lasting credential.
	if current == nil && !byCode {
		if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
			return err
		}
	}
	hash := hashPassword(in.NewPassword)
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE auth.users SET password_hash = $2, updated_at = now() WHERE id = $1`, p.UserID, hash); err != nil {
			return err
		}
		return m.revokeAll(ctx, tx, p.UserID, p.SessionID)
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.password.changed", TargetType: "user", TargetID: p.UserID,
		Meta: map[string]any{"method": "account", "had_password": current != nil}})
	m.securityMail(ctx, p.UserID, "Your Pulseward password was changed", "Your password was changed")
	return ok(w, "ok")
}

func (m *Module) setup2FA(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	u, err := m.userByID(ctx, p.UserID)
	if err != nil {
		return err
	}
	if u.TOTPEnabled {
		return errHas2FA
	}
	// Binding an authenticator locks out whoever lacks it: only after a recent sign-in or
	// confirmation. enable2FA needs no check, it only accepts codes of the secret handed out here.
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	secret := newTOTPSecret()
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.totp (user_id, secret) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET secret = excluded.secret, last_step = 0, created_at = now()
		WHERE auth.totp.enabled_at IS NULL`, p.UserID, seal(m.totpKey, secret)); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"secret": b32.EncodeToString(secret), "otpauthUrl": otpauthURL(secret, u.Email)})
	return nil
}

func (m *Module) enable2FA(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		Code string `json:"code"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowAccount("2fa-account:user:"+p.UserID, limitPerEmail) {
		return errRateLimited
	}
	var sealed []byte
	err := m.deps.Pool.QueryRow(ctx, `SELECT secret FROM auth.totp WHERE user_id = $1 AND enabled_at IS NULL AND secret IS NOT NULL`, p.UserID).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusConflict, "two_factor_not_set_up", "Start the two-factor setup first.")
	}
	if err != nil {
		return err
	}
	secret, err := open(m.totpKey, sealed)
	if err != nil {
		return err
	}
	step := matchTOTP(secret, normalizeCode(in.Code), time.Now())
	if step == 0 {
		return errWrongCode
	}
	codes := []string{}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		passkey, err := m.lockPasskeyOwner(ctx, tx, p)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE auth.totp SET enabled_at = now(), last_step = $2 WHERE user_id = $1 AND enabled_at IS NULL`, p.UserID, step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errHas2FA
		}
		if !passkey {
			codes, err = m.firstFactorAdded(ctx, tx, p.UserID, p.SessionID)
		}
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.two_factor.enabled", TargetType: "user", TargetID: p.UserID})
	kernel.WriteJSON(w, http.StatusOK, map[string][]string{"recoveryCodes": codes})
	return nil
}

// lockPasskeyOwner locks p's user row, which serialises every change of the account's factors, and
// then reports whether the account has a passkey. Two statements: one that waited for the lock
// would still see the passkeys from before the wait. It refuses a session revoked since the router
// checked it: a client can hold its request body back until after a password reset.
func (m *Module) lockPasskeyOwner(ctx context.Context, tx pgx.Tx, p kernel.Principal) (passkey bool, err error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE`, p.UserID); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.passkeys WHERE user_id = $1)
		FROM auth.sessions WHERE id = $2 AND revoked_at IS NULL`, p.UserID, p.SessionID).Scan(&passkey)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errSignedOut
	}
	return passkey, err
}

// firstFactorAdded turns 2FA on for an account that had no factor and returns its recovery codes.
// The session passed 2FA by adding the factor; every other session never did and is signed out.
func (m *Module) firstFactorAdded(ctx context.Context, tx pgx.Tx, userID, sessionID string) ([]string, error) {
	if _, err := tx.Exec(ctx, `UPDATE auth.sessions SET two_factor = (id = $2),
		revoked_at = CASE WHEN id = $2 THEN revoked_at ELSE now() END
		WHERE user_id = $1 AND revoked_at IS NULL`, userID, sessionID); err != nil {
		return nil, err
	}
	return m.replaceRecoveryCodes(ctx, tx, userID)
}

// deleteSecondFactors removes the authenticator app, recovery codes and all passkeys of userID.
func deleteSecondFactors(ctx context.Context, tx pgx.Tx, userID string) error {
	for _, table := range []string{"totp", "recovery_codes", "passkeys"} {
		if _, err := tx.Exec(ctx, `DELETE FROM auth.`+table+` WHERE user_id = $1`, userID); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	hashes := make([][]byte, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		hashes[i] = hashCode(m.codeKey, normalizeCode(codes[i]))
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth.recovery_codes WHERE user_id = $1`, userID); err != nil {
		return nil, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO auth.recovery_codes (user_id, code_hash) SELECT $1, unnest($2::bytea[])`, userID, hashes)
	return codes, err
}

// verifySecondFactor checks a 6-digit TOTP code (each time step accepted once) or an unused recovery
// code. Every caller goes through here, so the persistent failure count covers sign-in and account
// pages alike: after maxCodeFailures wrong codes it returns errTooManyCodes.
func (m *Module) verifySecondFactor(ctx context.Context, userID, code string) (bool, error) {
	if on, err := m.has2FA(ctx, userID); err != nil || !on {
		return false, err // no 2FA: no code is valid
	}
	var locked bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.totp WHERE user_id = $1 AND failures >= $2
		AND failed_at > now() - make_interval(secs => $3))`, userID, maxCodeFailures, codeFailureWindow.Seconds()).Scan(&locked); err != nil {
		return false, err
	}
	if locked {
		return false, errTooManyCodes
	}
	valid, err := m.checkSecondFactor(ctx, userID, normalizeCode(code))
	if err != nil {
		return false, err
	}
	if valid {
		_, err = m.deps.Pool.Exec(ctx, `UPDATE auth.totp SET failures = 0 WHERE user_id = $1`, userID)
	} else {
		// Without an authenticator app the row has no secret and only counts.
		_, err = m.deps.Pool.Exec(ctx, `INSERT INTO auth.totp (user_id, failures, failed_at) VALUES ($1, 1, now())
			ON CONFLICT (user_id) DO UPDATE SET failed_at = now(),
			failures = CASE WHEN totp.failed_at > now() - make_interval(secs => $2) THEN totp.failures + 1 ELSE 1 END`,
			userID, codeFailureWindow.Seconds())
	}
	return valid, err
}

func (m *Module) checkSecondFactor(ctx context.Context, userID, c string) (bool, error) {
	if len(c) == 6 && strings.Trim(c, "0123456789") == "" {
		var sealed []byte
		err := m.deps.Pool.QueryRow(ctx, `SELECT secret FROM auth.totp WHERE user_id = $1 AND enabled_at IS NOT NULL`, userID).Scan(&sealed)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		secret, err := open(m.totpKey, sealed)
		if err != nil {
			return false, err
		}
		step := matchTOTP(secret, c, time.Now())
		if step == 0 {
			return false, nil
		}
		tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.totp SET last_step = $2 WHERE user_id = $1 AND last_step < $2`, userID, step)
		return err == nil && tag.RowsAffected() == 1, err
	}
	// ponytail: codes from before the HMAC are plain SHA-256 and stay valid until regenerated; drop
	// the second hash once no such rows are left.
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.recovery_codes SET used_at = now()
		WHERE user_id = $1 AND code_hash IN ($2, $3) AND used_at IS NULL`,
		userID, hashCode(m.codeKey, c), hashToken(c))
	return err == nil && tag.RowsAffected() == 1, err
}

func (m *Module) disable2FA(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	// Always a second-factor code, never the password: a password can be set from a hijacked session
	// (see changePassword), so it is no proof that the person can still pass 2FA.
	var in struct {
		Code string `json:"code"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if u, err := m.userByID(ctx, p.UserID); err != nil {
		return err
	} else if !u.TOTPEnabled {
		return errNo2FA
	}
	if !m.allowAccount("2fa-account:user:"+p.UserID, limitPerEmail) {
		return errRateLimited
	}
	if in.Code == "" {
		return kernel.Invalid(map[string]string{"code": "is required"})
	}
	valid, err := m.verifySecondFactor(ctx, p.UserID, in.Code)
	if err != nil {
		return err
	}
	if !valid {
		return errWrongCode
	}
	var passkey bool // left: 2FA stays on, and the recovery codes with it
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
		if passkey, err = m.lockPasskeyOwner(ctx, tx, p); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM auth.totp WHERE user_id = $1`, p.UserID); err != nil || passkey {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM auth.recovery_codes WHERE user_id = $1`, p.UserID)
		return err
	})
	if err != nil {
		return err
	}
	e := kernel.AuditEvent{Action: "auth.two_factor.disabled", TargetType: "user", TargetID: p.UserID}
	subject, what := "Two-factor authentication was turned off", "Two-factor authentication was turned off"
	if passkey {
		e.Meta = map[string]any{"two_factor_on": true}
		subject, what = "The authenticator app of your Pulseward account was removed", "The authenticator app was removed"
	}
	m.audit(ctx, p.UserID, e)
	m.securityMail(ctx, p.UserID, subject, what)
	return ok(w, "ok")
}

func (m *Module) regenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	if on, err := m.has2FA(ctx, p.UserID); err != nil {
		return err
	} else if !on {
		return errNo2FA
	}
	// New codes disable 2FA (disable2FA accepts them): only after a recent 2FA sign-in or a
	// confirmation with a code (reauth asks 2FA users for a code, never only the password).
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	var codes []string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
		codes, err = m.replaceRecoveryCodes(ctx, tx, p.UserID)
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.recovery_codes.regenerated", TargetType: "user", TargetID: p.UserID})
	kernel.WriteJSON(w, http.StatusOK, map[string][]string{"recoveryCodes": codes})
	return nil
}

func (m *Module) listIdentities(w http.ResponseWriter, r *http.Request) error {
	type identity struct {
		ID        string    `json:"id"`
		Provider  string    `json:"provider"`
		Email     string    `json:"email"`
		CreatedAt time.Time `json:"createdAt"`
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, provider, email, created_at FROM auth.identities
		WHERE user_id = $1 ORDER BY created_at`, principal(r).UserID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[identity])
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"identities": list})
	return nil
}

func (m *Module) deleteIdentity(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var provider string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var hasPassword bool
		var count int
		// The lock serialises concurrent unlinks and passkey removals, so the last way in stays.
		passkey, err := m.lockPasskeyOwner(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT password_hash IS NOT NULL FROM auth.users WHERE id = $1`, p.UserID).Scan(&hasPassword); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.identities WHERE user_id = $1`, p.UserID).Scan(&count); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `DELETE FROM auth.identities WHERE id::text = $1 AND user_id = $2 RETURNING provider`,
			r.PathValue("id"), p.UserID).Scan(&provider)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		// A passkey is a way in only while this instance can do WebAuthn.
		if !hasPassword && count <= 1 && (!passkey || m.webauthn == nil) {
			return errLastMethod
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.identity.unlinked", TargetType: "identity", TargetID: r.PathValue("id"),
		Meta: map[string]any{"provider": provider}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) listSessions(w http.ResponseWriter, r *http.Request) error {
	p := principal(r)
	type session struct {
		ID         string    `json:"id"`
		Current    bool      `json:"current"`
		CreatedAt  time.Time `json:"createdAt"`
		LastSeenAt time.Time `json:"lastSeenAt"`
		UserAgent  string    `json:"userAgent"`
		Method     string    `json:"method"`
		Device     string    `json:"device" db:"-"` // "Chrome on Android"
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, id::text = $2, created_at, last_seen_at, user_agent, method
		FROM auth.sessions WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
			AND last_seen_at > now() - make_interval(secs => $3)
		ORDER BY last_seen_at DESC`, p.UserID, p.SessionID, sessionIdle.Seconds())
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[session])
	if err != nil {
		return err
	}
	for i := range list {
		list[i].Device = clientinfo.Lookup(netip.Addr{}, list[i].UserAgent).Device()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"sessions": list})
	return nil
}

func (m *Module) deleteSession(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	id := r.PathValue("id")
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now()
		WHERE id::text = $1 AND user_id = $2 AND revoked_at IS NULL`, id, p.UserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	if id == p.SessionID {
		m.clearCookie(w, sessionCookie)
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.session.revoked", TargetType: "session", TargetID: id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// deleteOtherSessions signs out every session but the caller's, and drops sign-ins waiting for a
// second factor. API tokens stay: they have their own page.
func (m *Module) deleteOtherSessions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var n int64
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now()
			WHERE user_id = $1 AND revoked_at IS NULL AND id::text <> $2`, p.UserID, p.SessionID)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		_, err = tx.Exec(ctx, `DELETE FROM auth.pending_logins WHERE user_id = $1`, p.UserID)
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.session.others_revoked", TargetType: "user", TargetID: p.UserID,
		Meta: map[string]any{"sessions": n}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// adminResetLink creates a single-use password reset link (1 hour) the instance admin passes on
// (users with email configured can also request one themselves: forgotPassword).
func (m *Module) adminResetLink(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	if !p.InstanceAdmin {
		return errNotFound
	}
	// The link sets a password without the current one, also on the admin's own account.
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	target := r.PathValue("id")
	tok, hash := newToken()
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.password_resets WHERE expires_at < now()`); err != nil {
		return err
	}
	tag, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.password_resets (token_hash, user_id, created_by, expires_at)
		SELECT $1, id, $3, now() + make_interval(secs => $4) FROM auth.users WHERE id::text = $2`,
		hash, target, p.UserID, resetTTL.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.password_reset.created", TargetType: "user", TargetID: target})
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"url": m.cfg.BaseURL + "/reset-password/" + tok})
	return nil
}
