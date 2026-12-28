// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/netip"
	"strings"
	"unicode/utf8"
	"uuid"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

var (
	errCSRF          = kernel.Errorf(http.StatusForbidden, "csrf", "Missing X-Requested-With header.")
	errBadLogin      = kernel.Errorf(http.StatusUnauthorized, "invalid_credentials", "Email or password is wrong.")
	errPendingGone   = kernel.Errorf(http.StatusUnauthorized, "two_factor_expired", "The sign-in expired. Sign in again.")
	errSignupClosed  = kernel.Errorf(http.StatusForbidden, "signup_closed", "Sign-up needs an invitation.")
	errBadInvitation = kernel.Errorf(http.StatusForbidden, "invalid_invitation", "The invitation is invalid or expired.")
	errAlreadySetUp  = kernel.Errorf(http.StatusConflict, "already_set_up", "Pulseward is already set up.")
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
	// Instead of a password. Raw: see addPasskey.
	Passkey json.RawMessage `json:"passkey"`
}

// validate: a sign-up has either a password or a passkey, its options step neither.
func (in signupInput) validate(options bool) error {
	f := map[string]string{}
	validName(f, in.Name)
	validEmail(f, in.Email)
	passkey := len(in.Passkey) > 0
	switch {
	case options:
		if in.Password != "" {
			f["password"] = "is not allowed here"
		}
		if passkey {
			f["passkey"] = "is not allowed here"
		}
	case !passkey:
		validPassword(f, "password", in.Password)
	case in.Password != "":
		f["password"] = "must be empty with a passkey"
	}
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	return nil
}

// signupRequest reads and checks the body of setup and register (purpose), or of their options step.
func (m *Module) signupRequest(w http.ResponseWriter, r *http.Request, purpose string, options bool) (in signupInput, err error) {
	if err := requireXRW(r); err != nil {
		return in, err
	}
	if options && m.webauthn == nil {
		return in, errPasskeysOff
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return in, err
	}
	if passkey := len(in.Passkey) > 0; passkey && !options {
		if m.webauthn == nil {
			return in, errPasskeysOff
		}
		// The options step has counted this sign-up already, and its challenge works once.
		if !m.allowIP(r, "signup-passkey", limitPerIP) {
			return in, errRateLimited
		}
	} else if !m.allowIP(r, purpose, limitSignup) || !m.allowAccount(purpose+":email:"+normEmail(in.Email), limitPerEmail) {
		return in, errRateLimited
	}
	if purpose == purposeSetup && in.Invite != "" {
		return in, kernel.Invalid(map[string]string{"invite": "is not allowed here"})
	}
	return in, in.validate(options)
}

// newUser is how the account of a sign-up is signed in to: a password hash or a passkey.
type newUser struct {
	id   string
	hash *string
	cred *webauthn.Credential
}

// insertUser stores the account of a sign-up; with a passkey it returns the recovery codes. admin:
// the instance's first user, verified because whoever runs the instance chose the address.
func (m *Module) insertUser(ctx context.Context, tx pgx.Tx, in signupInput, u newUser, admin bool) ([]string, error) {
	_, err := tx.Exec(ctx, `INSERT INTO auth.users (id, email, name, password_hash, instance_admin, email_verified_at)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $5 THEN now() END)`,
		u.id, strings.TrimSpace(in.Email), strings.TrimSpace(in.Name), u.hash, admin)
	if isUniqueViolation(err) {
		return nil, errEmailTaken
	}
	if err != nil || u.cred == nil {
		return nil, err
	}
	device := clientinfo.Lookup(netip.Addr{}, kernel.MetaFrom(ctx).UserAgent).Device()
	if _, err := m.insertPasskey(ctx, tx, u.id, u.cred, cmp.Or(device, "Passkey")); err != nil {
		return nil, err
	}
	return m.replaceRecoveryCodes(ctx, tx, u.id)
}

// signedUp signs the new user in and answers setup and register. codes: signed up with a passkey.
func (m *Module) signedUp(w http.ResponseWriter, r *http.Request, userID string, codes []string) error {
	if codes == nil {
		return m.firstFactorPassed(w, r, userID, "password", false)
	}
	if err := m.startSession(w, r, userID, "passkey", true); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "recoveryCodes": codes})
	return nil
}

// setup creates the first user (the instance admin). Only while no user exists.
func (m *Module) setup(w http.ResponseWriter, r *http.Request) error {
	in, err := m.signupRequest(w, r, purposeSetup, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var u newUser
	if len(in.Passkey) > 0 {
		u, err = m.signupPasskey(w, r, purposeSetup, in.Passkey)
		if err != nil {
			return err
		}
	} else {
		u = newUser{id: uuid.NewV7().String(), hash: new(hashPassword(in.Password))}
	}
	var codes []string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// Serialises concurrent setups: the second one sees the first user.
		if _, err := tx.Exec(ctx, `LOCK TABLE auth.users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users)`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errAlreadySetUp
		}
		codes, err = m.insertUser(ctx, tx, in, u, true)
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, u.id, kernel.AuditEvent{Action: "auth.user.created", TargetType: "user", TargetID: u.id,
		Meta: map[string]any{"method": "setup", "instance_admin": true}})
	return m.signedUp(w, r, u.id, codes)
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

// registerAllowed: the instance is set up and this person may sign up.
func (m *Module) registerAllowed(ctx context.Context, in signupInput) error {
	if empty, err := m.needsSetup(ctx); err != nil {
		return err
	} else if empty {
		return kernel.Errorf(http.StatusConflict, "needs_setup", "Set up Pulseward first.")
	}
	return m.signupAllowed(ctx, in.Invite, in.Email)
}

func (m *Module) register(w http.ResponseWriter, r *http.Request) error {
	in, err := m.signupRequest(w, r, purposeRegister, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	method := "password"
	var u newUser
	if len(in.Passkey) > 0 {
		method = "passkey"
		// Before anything about the address or the invitation is answered: guessing costs a challenge.
		if u, err = m.signupPasskey(w, r, purposeRegister, in.Passkey); err != nil {
			return err
		}
	}
	if err := m.registerAllowed(ctx, in); err != nil {
		return err
	}
	if u.cred == nil {
		u = newUser{id: uuid.NewV7().String(), hash: new(hashPassword(in.Password))}
	}
	var codes []string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		codes, err = m.insertUser(ctx, tx, in, u, false)
		return err
	})
	if err != nil {
		return err
	}
	m.audit(ctx, u.id, kernel.AuditEvent{Action: "auth.user.created", TargetType: "user", TargetID: u.id,
		Meta: map[string]any{"method": method, "invited": in.Invite != ""}})
	// The address is unverified (an invitation link does not prove it: the inviter sees the link
	// too); with email on, a verification link goes out. A failure only means using "send again".
	if err := m.sendVerification(ctx, u.id); err != nil {
		m.deps.Log.Error("verification email", "user_id", u.id, "err", err)
	}
	return m.signedUp(w, r, u.id, codes)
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
	err := m.deps.Pool.QueryRow(ctx, `SELECT u.id::text, u.password_hash, `+twoFactorOn+`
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

// pendingLogin returns the sign-in that waits for its second factor in this browser: the hash that
// identifies it, the user and the method of the first step.
func (m *Module) pendingLogin(w http.ResponseWriter, r *http.Request) (hash []byte, userID, method string, err error) {
	c, err := r.Cookie(twoFactorCookie)
	if err != nil {
		return nil, "", "", errPendingGone
	}
	hash = hashToken(c.Value)
	err = m.deps.Pool.QueryRow(r.Context(), `SELECT user_id::text, method FROM auth.pending_logins WHERE token_hash = $1 AND expires_at > now()`,
		hash).Scan(&userID, &method)
	if errors.Is(err, pgx.ErrNoRows) {
		m.clearCookie(w, twoFactorCookie)
		err = errPendingGone
	}
	return hash, userID, method, err
}

// secondFactors tells the sign-in page what the pending sign-in can be finished with, next to a
// recovery code.
func (m *Module) secondFactors(w http.ResponseWriter, r *http.Request) error {
	if !m.allowIP(r, "2fa-factors", limitPerIP) {
		return errRateLimited
	}
	_, userID, _, err := m.pendingLogin(w, r)
	if err != nil {
		return err
	}
	u, err := m.userByID(r.Context(), userID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]bool{"totp": u.TOTPEnabled, "passkey": u.HasPasskey && m.webauthn != nil})
	return nil
}

func (m *Module) login2FAOptions(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if m.webauthn == nil {
		return errPasskeysOff
	}
	if !m.allowIP(r, "2fa-options", limitPerIP) {
		return errRateLimited
	}
	_, userID, _, err := m.pendingLogin(w, r)
	if err != nil {
		return err
	}
	return m.passkeyOptions(w, r, purposeSecondFactor, "", userID)
}

func (m *Module) login2FA(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in struct {
		Code    string          `json:"code"`
		Passkey json.RawMessage `json:"passkey"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	passkey := len(in.Passkey) > 0
	if passkey && m.webauthn == nil {
		return errPasskeysOff
	}
	if !m.allowIP(r, "2fa", limitPerIP) {
		return errRateLimited
	}
	hash, userID, method, err := m.pendingLogin(w, r)
	if err != nil {
		return err
	}
	if passkey {
		err = m.confirmPasskey(w, r, purposeSecondFactor, "", userID, in.Passkey)
	} else {
		if !m.allowAccount("2fa:user:"+userID, limitPerEmail) {
			return errRateLimited
		}
		var valid bool
		if valid, err = m.verifySecondFactor(ctx, userID, in.Code); err == nil && !valid {
			err = errWrongCode
		}
	}
	if errors.Is(err, errWrongCode) || errors.Is(err, errPasskeyRejected) || errors.Is(err, errPasskeyUnknown) {
		m.deps.Log.Warn("sign-in failed", "method", method, "reason", "wrong_second_factor", "user_id", userID)
		m.auditFailed(ctx, userID, method, "wrong_second_factor")
	}
	if err != nil {
		return err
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
	var passkey bool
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
		if err := tx.QueryRow(ctx, `SELECT `+hasPasskey+` FROM auth.users u WHERE u.id = $1`, userID).Scan(&passkey); err != nil {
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
	// A passkey stays and still signs in. If someone else signed up with this address and added it, the
	// address must not count as proved for them. The owner can verify it after signing in.
	if emailed && !passkey {
		if err := m.markVerified(ctx, userID, "reset_link", ""); err != nil {
			return err
		}
	}
	return ok(w, "ok")
}
