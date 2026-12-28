// SPDX-License-Identifier: AGPL-3.0-only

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

// Email verification: whether a user proved access to their account's address. Tenancy requires it
// for accepting invitations while email is configured (else open sign-up could claim someone
// else's invitations). Verified by: instance setup, a sign-in provider asserting the same address
// as verified, a self-service reset link (mailed to the address; not while the account has a passkey,
// which whoever signed up keeps), or the verification link mailed at sign-up (resendable from the
// account). An invitation link never verifies: its inviter sees it.

const verifyTTL = 24 * time.Hour

var limitVerifyMail = limit{3, time.Hour} // verification emails per user

// EmailVerified reports whether the user verified their address (tenancy's emailVerifier).
func (m *Module) EmailVerified(ctx context.Context, userID string) (bool, error) {
	var v bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT email_verified_at IS NOT NULL FROM auth.users WHERE id = $1`, userID).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return v, err
}

// markVerified marks userID's address verified (when email is not "", only if it is the account's
// address), drops pending verification links and audits the change once.
func (m *Module) markVerified(ctx context.Context, userID, method, email string) error {
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.users SET email_verified_at = now()
		WHERE id = $1 AND email_verified_at IS NULL AND ($2 = '' OR lower(email) = lower($2))`, userID, email)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.email_verifications WHERE user_id = $1 OR expires_at < now()`, userID); err != nil {
		return err
	}
	m.audit(ctx, userID, kernel.AuditEvent{Action: "auth.email.verified", TargetType: "user", TargetID: userID,
		Meta: map[string]any{"method": method}})
	return nil
}

// verifyByProvider verifies userID when the provider asserts the account's address as verified.
func (m *Module) verifyByProvider(ctx context.Context, userID, method string, ident externalIdentity) error {
	if !ident.EmailVerified || ident.Email == "" {
		return nil
	}
	return m.markVerified(ctx, userID, method, ident.Email)
}

// sendVerification mails userID a new verification link (earlier ones stop working). Nothing
// happens without email or when the address is already verified.
func (m *Module) sendVerification(ctx context.Context, userID string) error {
	if !m.deps.Mail.Enabled() {
		return nil
	}
	var email, name string
	var verified bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT email, name, email_verified_at IS NOT NULL FROM auth.users WHERE id = $1`,
		userID).Scan(&email, &name, &verified); err != nil || verified {
		return err
	}
	tok, hash := newToken()
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM auth.email_verifications WHERE user_id = $1 OR expires_at < now()`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO auth.email_verifications (token_hash, user_id, expires_at)
			VALUES ($1, $2, now() + make_interval(secs => $3))`, hash, userID, verifyTTL.Seconds())
		return err
	})
	if err != nil {
		return err
	}
	return m.deps.Mail.Send(ctx, kernel.Mail{To: []string{email}, Subject: "Verify your email address for Pulseward", Tag: "auth.email_verification",
		Text: "Hello " + oneLine(name) + ",\n\n" +
			"please confirm that this is your email address for your Pulseward account at " + m.cfg.BaseURL + ".\n\n" +
			"Open this link within 24 hours (it works once):\n" +
			m.cfg.BaseURL + "/verify-email/" + tok + "\n\n" +
			"You need a verified address to accept invitations to organizations.\n\n" +
			"If you did not create this account, ignore this email.\n"})
}

var errNoVerifyMail = kernel.Errorf(http.StatusConflict, "mail_disabled",
	"Email is not configured on this instance, so addresses cannot be verified.")

// resendVerification mails the signed-in user a new verification link.
func (m *Module) resendVerification(w http.ResponseWriter, r *http.Request) error {
	if !m.deps.Mail.Enabled() {
		return errNoVerifyMail
	}
	ctx := r.Context()
	uid := principal(r).UserID
	if verified, err := m.EmailVerified(ctx, uid); err != nil {
		return err
	} else if verified {
		return kernel.Errorf(http.StatusConflict, "already_verified", "Your email address is already verified.")
	}
	if !m.allowAccount("verify:user:"+uid, limitVerifyMail) {
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many verification emails: at most 3 per hour. Try again later.")
	}
	if err := m.sendVerification(ctx, uid); err != nil {
		return err
	}
	return ok(w, "ok")
}

// verifyEmail uses a verification link or a link that changes the address (profile.go): POST /auth/verify-email {token}. Public, since the link may
// be opened in another browser; the token is the proof.
func (m *Module) verifyEmail(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if !m.allowIP(r, "verify", limitPerIP) {
		return errRateLimited
	}
	var in struct {
		Token string `json:"token"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if c, ok := m.openEmailChange(in.Token); ok {
		return m.confirmEmailChange(w, r, c)
	}
	var userID string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM auth.email_verifications WHERE token_hash = $1 AND expires_at > now() RETURNING user_id::text`,
		hashToken(strings.TrimSpace(in.Token))).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusBadRequest, "invalid_token", "The verification link is invalid or expired. Send a new one from your account page.")
	}
	if err != nil {
		return err
	}
	if err := m.markVerified(ctx, userID, "link", ""); err != nil {
		return err
	}
	return ok(w, "ok")
}
