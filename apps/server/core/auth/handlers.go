// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

var (
	errCSRF          = kernel.Errorf(http.StatusForbidden, "csrf", "Missing X-Requested-With header.")
	errBadLogin      = kernel.Errorf(http.StatusUnauthorized, "invalid_credentials", "Email or password is wrong.")
	errPendingGone   = kernel.Errorf(http.StatusUnauthorized, "two_factor_expired", "The sign-in expired. Sign in again.")
	errSignupClosed  = kernel.Errorf(http.StatusForbidden, "signup_closed", "Sign-up needs an invitation.")
	errBadInvitation = kernel.Errorf(http.StatusForbidden, "invalid_invitation", "The invitation is invalid or expired.")
	errEmailTaken    = kernel.Invalid(map[string]string{"email": "is already registered"})
)

// requireXRW is the CSRF check for public unsafe endpoints (the router only checks session routes).
// It stops login CSRF: a cross-site form cannot set the header, and CORS is never enabled.
func requireXRW(r *http.Request) error {
	if r.Header.Get("X-Requested-With") != "pulseward" {
		return errCSRF
	}
	return nil
}

func normEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validName(fields map[string]string, name string) {
	if n := utf8.RuneCountInString(strings.TrimSpace(name)); n == 0 {
		fields["name"] = "is required"
	} else if n > 100 {
		fields["name"] = "must be at most 100 characters"
	}
}

func validEmail(fields map[string]string, email string) {
	email = strings.TrimSpace(email)
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		fields["email"] = "must be a valid email address"
	}
}

func validPassword(fields map[string]string, key, pw string) {
	if n := utf8.RuneCountInString(pw); n < 12 {
		fields[key] = "must be at least 12 characters"
	} else if n > 256 {
		fields[key] = "must be at most 256 characters"
	}
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func ok(w http.ResponseWriter, status string) error {
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"status": status})
	return nil
}

func (m *Module) getSession(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out struct {
		User       *user `json:"user"`
		NeedsSetup bool  `json:"needsSetup"`
	}
	var err error
	if out.NeedsSetup, err = m.needsSetup(ctx); err != nil {
		return err
	}
	p, err := m.authenticateSession(r)
	if err != nil && !errors.Is(err, kernel.ErrUnauthenticated) {
		return err
	}
	if err == nil {
		u, err := m.userByID(ctx, p.UserID)
		if err != nil {
			return err
		}
		out.User = &u
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

type signupInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Invite   string `json:"invite"`
}

func (in signupInput) validate() error {
	f := map[string]string{}
	validName(f, in.Name)
	validEmail(f, in.Email)
	validPassword(f, "password", in.Password)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	return nil
}

// setup creates the first user (the instance admin). Only while no user exists.
func (m *Module) setup(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in signupInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowIP(r, "setup", limitSignup) || !m.allowAccount("setup:email:"+normEmail(in.Email), limitPerEmail) {
		return errRateLimited
	}
	if in.Invite != "" {
		return kernel.Invalid(map[string]string{"invite": "is not allowed here"})
	}
	if err := in.validate(); err != nil {
		return err
	}
	hash := hashPassword(in.Password)
	var id string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// Serialises concurrent setups: the second one sees the first user.
		if _, err := tx.Exec(ctx, `LOCK TABLE auth.users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users)`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return kernel.Errorf(http.StatusConflict, "already_set_up", "Pulseward is already set up.")
		}
		// The first user is verified: whoever runs the instance chose the address.
		return tx.QueryRow(ctx, `INSERT INTO auth.users (email, name, password_hash, instance_admin, email_verified_at)
			VALUES ($1, $2, $3, true, now()) RETURNING id::text`, strings.TrimSpace(in.Email), strings.TrimSpace(in.Name), hash).Scan(&id)
	})
	if err != nil {
		return err
	}
	m.audit(ctx, id, kernel.AuditEvent{Action: "auth.user.created", TargetType: "user", TargetID: id,
		Meta: map[string]any{"method": "setup", "instance_admin": true}})
	if err := m.startSession(w, r, id, "password", false); err != nil {
		return err
	}
	return ok(w, "ok")
}

// signupAllowed: open sign-up, or a pending invitation for exactly this email.
func (m *Module) signupAllowed(ctx context.Context, invite, email string) error {
	if invite != "" {
		invited, err := m.tenancy.InvitationEmail(ctx, invite)
		if errors.Is(err, kernel.ErrNotFound) {
			return errBadInvitation
		}
		if err != nil {
			return fmt.Errorf("invitation: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(invited), strings.TrimSpace(email)) {
			return kernel.Invalid(map[string]string{"email": "must be the invited address"})
		}
		return nil
	}
	if m.cfg.OpenSignup {
		return nil
	}
	return errSignupClosed
}

func (m *Module) needsSetup(ctx context.Context) (bool, error) {
	var empty bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM auth.users)`).Scan(&empty)
	return empty, err
}

func (m *Module) register(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in signupInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowIP(r, "register", limitSignup) || !m.allowAccount("register:email:"+normEmail(in.Email), limitPerEmail) {
		return errRateLimited
	}
	if err := in.validate(); err != nil {
		return err
	}
	if empty, err := m.needsSetup(ctx); err != nil {
		return err
	} else if empty {
		return kernel.Errorf(http.StatusConflict, "needs_setup", "Set up Pulseward first.")
	}
	if err := m.signupAllowed(ctx, in.Invite, in.Email); err != nil {
		return err
	}
	var id string
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO auth.users (email, name, password_hash) VALUES ($1, $2, $3) RETURNING id::text`,
		strings.TrimSpace(in.Email), strings.TrimSpace(in.Name), hashPassword(in.Password)).Scan(&id)
	if isUniqueViolation(err) {
		return errEmailTaken
	}
	if err != nil {
		return err
	}
	m.audit(ctx, id, kernel.AuditEvent{Action: "auth.user.created", TargetType: "user", TargetID: id,
		Meta: map[string]any{"method": "password", "invited": in.Invite != ""}})
	// The address is unverified (an invitation link does not prove it: the inviter sees the link
	// too); with email on, a verification link goes out. A failure only means using "send again".
	if err := m.sendVerification(ctx, id); err != nil {
		m.deps.Log.Error("verification email", "user_id", id, "err", err)
	}
	if err := m.startSession(w, r, id, "password", false); err != nil {
		return err
	}
	return ok(w, "ok")
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	email := normEmail(in.Email)
	// Only failures count per account, and mostly per (account, source): someone else's wrong
	// passwords cannot lock the owner out, while the account-wide cap still bounds guessing.
	pair, account := "login:email-ip:"+email+"|"+ipKey(kernel.MetaFrom(ctx).IP), "login:email:"+email
	if !m.allowIP(r, "login", limitPerIP) {
		return errRateLimited
	}
	if blocked, err := m.loginBlocked(ctx, pair, account); err != nil || blocked {
		if err == nil {
			err = errRateLimited
		}
		return err
	}
	var id string
	var hash *string
	var twoFactor bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT u.id::text, u.password_hash,
			EXISTS (SELECT 1 FROM auth.totp t WHERE t.user_id = u.id AND t.enabled_at IS NOT NULL)
		FROM auth.users u WHERE lower(u.email) = $1`, email).Scan(&id, &hash, &twoFactor)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// Unknown email and password-less accounts verify a dummy hash: same response, similar timing.
	stored, known := dummyHash, err == nil && hash != nil
	if known {
		stored = *hash
	}
	if !verifyPassword(stored, truncate(in.Password, 1024)) || !known {
		reason := "wrong_password"
		if !known {
			reason = "unknown_account"
		}
		m.deps.Log.Warn("sign-in failed", "method", "password", "reason", reason, "user_id", id)
		if known {
			m.auditFailed(ctx, id, "password", reason)
		}
		if err := m.loginFailed(ctx, pair, account); err != nil {
			return err
		}
		return errBadLogin
	}
	return m.firstFactorPassed(w, r, id, "password", twoFactor)
}

// firstFactorPassed starts the session, or a pending 2FA login when the user has 2FA enabled.
func (m *Module) firstFactorPassed(w http.ResponseWriter, r *http.Request, userID, method string, twoFactor bool) error {
	if !twoFactor {
		if err := m.startSession(w, r, userID, method, false); err != nil {
			return err
		}
		return ok(w, "ok")
	}
	if err := m.startPending(w, r.Context(), userID, method); err != nil {
		return err
	}
	return ok(w, "two_factor_required")
}

func (m *Module) startPending(w http.ResponseWriter, ctx context.Context, userID, method string) error {
	tok, hash := newToken()
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.pending_logins WHERE expires_at < now()`); err != nil {
		return err
	}
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.pending_logins (token_hash, user_id, method, expires_at) VALUES ($1, $2, $3, now() + make_interval(secs => $4))`,
		hash, userID, method, pendingTTL.Seconds())
	if err != nil {
		return fmt.Errorf("pending login: %w", err)
	}
	m.setCookie(w, twoFactorCookie, tok, pendingTTL)
	return nil
}

func (m *Module) login2FA(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in struct {
		Code string `json:"code"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowIP(r, "2fa", limitPerIP) {
		return errRateLimited
	}
	c, err := r.Cookie(twoFactorCookie)
	if err != nil {
		return errPendingGone
	}
	hash := hashToken(c.Value)
	var userID, method string
	err = m.deps.Pool.QueryRow(ctx, `SELECT user_id::text, method FROM auth.pending_logins WHERE token_hash = $1 AND expires_at > now()`,
		hash).Scan(&userID, &method)
	if errors.Is(err, pgx.ErrNoRows) {
		m.clearCookie(w, twoFactorCookie)
		return errPendingGone
	}
	if err != nil {
		return err
	}
	if !m.allowAccount("2fa:user:"+userID, limitPerEmail) {
		return errRateLimited
	}
	valid, err := m.verifySecondFactor(ctx, userID, in.Code)
	if err != nil {
		return err
	}
	if !valid {
		m.deps.Log.Warn("sign-in failed", "method", method, "reason", "wrong_second_factor", "user_id", userID)
		m.auditFailed(ctx, userID, method, "wrong_second_factor")
		return errWrongCode
	}
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.pending_logins WHERE token_hash = $1`, hash)
	if err != nil {
		return err
	}
	m.clearCookie(w, twoFactorCookie)
	if tag.RowsAffected() == 0 { // used concurrently
		return errPendingGone
	}
	if err := m.startSession(w, r, userID, method, true); err != nil {
		return err
	}
	return ok(w, "ok")
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, err := m.deps.Pool.Exec(r.Context(), `UPDATE auth.sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`,
			hashToken(c.Value)); err != nil {
			return err
		}
	}
	m.clearCookie(w, sessionCookie)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) resetPassword(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	if !m.allowIP(r, "reset", limitPerIP) {
		return errRateLimited
	}
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	f := map[string]string{}
	validPassword(f, "password", in.Password)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	hash := hashPassword(in.Password)
	var userID string
	var unlinked int64
	var emailed bool // a self-service link (created_by NULL) was mailed to the account's address
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE auth.password_resets SET used_at = now()
			WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() RETURNING user_id::text, created_by IS NULL`,
			hashToken(in.Token)).Scan(&userID, &emailed)
		if errors.Is(err, pgx.ErrNoRows) {
			return kernel.Errorf(http.StatusBadRequest, "invalid_token", "The reset link is invalid or expired.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth.users SET password_hash = $2, updated_at = now() WHERE id = $1`, userID, hash); err != nil {
			return err
		}
		// A reset recovers the account: linked sign-ins go too, since whoever had access may have
		// linked their own. The user links their accounts again after signing in.
		tag, err := tx.Exec(ctx, `DELETE FROM auth.identities WHERE user_id = $1`, userID)
		if err != nil {
			return err
		}
		unlinked = tag.RowsAffected()
		return m.revokeAll(ctx, tx, userID, "")
	})
	if err != nil {
		return err
	}
	m.securityMail(ctx, userID, "Your Pulseward password was changed", "Your password was changed with a reset link")
	m.audit(ctx, userID, kernel.AuditEvent{Action: "auth.password.changed", TargetType: "user", TargetID: userID,
		Meta: map[string]any{"method": "reset_link", "identitiesUnlinked": unlinked}})
	if emailed {
		if err := m.markVerified(ctx, userID, "reset_link", ""); err != nil {
			return err
		}
	}
	return ok(w, "ok")
}
