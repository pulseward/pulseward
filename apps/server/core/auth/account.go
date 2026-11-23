package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

var (
	errNotFound   = kernel.Errorf(http.StatusNotFound, "not_found", "Not found, or you have no access.")
	errWrongCode  = kernel.Invalid(map[string]string{"code": "is wrong"})
	errNo2FA      = kernel.Errorf(http.StatusConflict, "two_factor_disabled", "Two-factor authentication is not enabled.")
	errHas2FA     = kernel.Errorf(http.StatusConflict, "two_factor_enabled", "Two-factor authentication is already enabled.")
	errLastMethod = kernel.Errorf(http.StatusConflict, "last_sign_in_method", "This is your only way to sign in. Set a password or link another account first.")
)

const recoveryCodeCount = 10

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
	_, err := tx.Exec(ctx, `DELETE FROM auth.pending_logins WHERE user_id = $1`, userID)
	return err
}

func (m *Module) changePassword(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
		// Code (TOTP or recovery code) is required to set a first password on an account with 2FA:
		// otherwise a hijacked session could mint a credential without any proof of identity.
		Code string `json:"code"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowAccount("password:user:"+p.UserID, limitPerEmail) {
		return errRateLimited
	}
	var current *string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT password_hash FROM auth.users WHERE id = $1`, p.UserID).Scan(&current); err != nil {
		return err
	}
	f := map[string]string{}
	if current != nil {
		if in.CurrentPassword == "" {
			f["currentPassword"] = "is required"
		} else if !verifyPassword(*current, truncate(in.CurrentPassword, 1024)) {
			f["currentPassword"] = "is wrong"
		}
	} else if p.TwoFactor {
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
	return ok(w, "ok")
}

func (m *Module) setup2FA(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	if p.TwoFactor {
		return errHas2FA
	}
	u, err := m.userByID(ctx, p.UserID)
	if err != nil {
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
	err := m.deps.Pool.QueryRow(ctx, `SELECT secret FROM auth.totp WHERE user_id = $1 AND enabled_at IS NULL`, p.UserID).Scan(&sealed)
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
	var codes []string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE auth.totp SET enabled_at = now(), last_step = $2 WHERE user_id = $1 AND enabled_at IS NULL`, p.UserID, step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errHas2FA
		}
		codes, err = replaceRecoveryCodes(ctx, tx, p.UserID)
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.two_factor.enabled", TargetType: "user", TargetID: p.UserID})
	kernel.WriteJSON(w, http.StatusOK, map[string][]string{"recoveryCodes": codes})
	return nil
}

func replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	hashes := make([][]byte, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		hashes[i] = hashToken(normalizeCode(codes[i]))
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth.recovery_codes WHERE user_id = $1`, userID); err != nil {
		return nil, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO auth.recovery_codes (user_id, code_hash) SELECT $1, unnest($2::bytea[])`, userID, hashes)
	return codes, err
}

// verifySecondFactor checks a 6-digit TOTP code (each time step accepted once) or an unused recovery code.
func (m *Module) verifySecondFactor(ctx context.Context, userID, code string) (bool, error) {
	c := normalizeCode(code)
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
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.recovery_codes SET used_at = now()
		WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`, userID, hashToken(c))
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
	if !p.TwoFactor {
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
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.totp WHERE user_id = $1`, p.UserID); err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.recovery_codes WHERE user_id = $1`, p.UserID); err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.two_factor.disabled", TargetType: "user", TargetID: p.UserID})
	return ok(w, "ok")
}

func (m *Module) regenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	if !p.TwoFactor {
		return errNo2FA
	}
	var codes []string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
		codes, err = replaceRecoveryCodes(ctx, tx, p.UserID)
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
		// The row lock serialises concurrent unlinks of the same user.
		if err := tx.QueryRow(ctx, `SELECT password_hash IS NOT NULL FROM auth.users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&hasPassword); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.identities WHERE user_id = $1`, p.UserID).Scan(&count); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `DELETE FROM auth.identities WHERE id::text = $1 AND user_id = $2 RETURNING provider`,
			r.PathValue("id"), p.UserID).Scan(&provider)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if !hasPassword && count <= 1 {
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
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, id::text = $2, created_at, last_seen_at, user_agent, method
		FROM auth.sessions WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
			AND last_seen_at > now() - make_interval(secs => $3)
		ORDER BY last_seen_at DESC`, p.UserID, p.SessionID, sessionIdle.Seconds())
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[session])
	if err != nil {
		return err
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

// adminResetLink creates a single-use password reset link (1 hour) the instance admin passes on.
// ponytail: no SMTP yet; send the link by mail once a mailer exists.
func (m *Module) adminResetLink(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	if !p.InstanceAdmin {
		return errNotFound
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
