// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/core/mail"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Email: self-service password reset ("forgot password") and the instance admin's SMTP status and
// test email. Mail goes out through deps.Mail (core/mail's outbox); the admin page also needs the
// SMTP status and an immediate send, from core/mail via SetMail.

// selfResetTTL is the lifetime of a reset link requested by email (admin links: resetTTL).
const selfResetTTL = 30 * time.Minute

var (
	limitForgotIP    = limit{10, time.Hour} // reset requests per source IP
	limitForgotEmail = limit{3, time.Hour}  // reset requests per address
	limitMailTest    = limit{10, time.Hour} // admin test emails per admin
)

// mailAdmin is what the instance admin page needs of core/mail.
type mailAdmin interface {
	Status() (host, from string)
	SendNow(ctx context.Context, m kernel.Mail) error
	Settings() mail.Settings
	Save(ctx context.Context, in mail.SettingsInput) (mail.Settings, error)
}

// SetMail wires core/mail for the admin page; called once at startup.
func (m *Module) SetMail(ml mailAdmin) { m.mail = ml }

var errNoMail = kernel.Errorf(http.StatusNotFound, "mail_disabled",
	"Password reset by email is not available on this instance. Ask an administrator for a reset link.")

// forgotPassword emails a reset link to the account with this address. The response is the same
// whether or not the account exists, and the lookup and sending happen after responding, so the
// timing does not tell either. Requesting a link changes nothing else: sessions, tokens and linked
// identities go only when the link is used (resetPassword).
func (m *Module) forgotPassword(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if !m.deps.Mail.Enabled() {
		return errNoMail
	}
	var in struct {
		Email string `json:"email"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	f := map[string]string{}
	validEmail(f, in.Email)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	email := normEmail(in.Email)
	if !m.allowIP(r, "forgot", limitForgotIP) || !m.allowAccount("forgot:email:"+email, limitForgotEmail) {
		return errRateLimited
	}
	ctx := context.WithoutCancel(r.Context())
	select {
	case m.resetSlots <- struct{}{}:
		go func() {
			defer func() { <-m.resetSlots }()
			if err := m.sendReset(ctx, email); err != nil {
				m.deps.Log.Error("password reset email", "err", err)
			}
		}()
	default: // a flood beyond the rate limits: drop rather than pile up goroutines
		m.deps.Log.Warn("password reset email dropped", "reason", "busy")
	}
	return ok(w, "ok")
}

// sendReset sends the reset mail for email, if such an account exists and is not disabled. An
// account without a password but with linked providers gets a hint instead of a link: using a link
// would unlink its providers. A passkey-only account has nothing to unlink and gets the link; its
// passkey stays the second factor. While the address is not verified, an account with a passkey gets
// the link too: whoever signed up with someone else's address may have linked the provider.
func (m *Module) sendReset(ctx context.Context, email string) error {
	var id, addr, name string
	var hasPassword, disabled, passkey, unverified bool
	var providers []string
	err := m.deps.Pool.QueryRow(ctx, `SELECT u.id::text, u.email, u.name, u.password_hash IS NOT NULL, u.disabled_at IS NOT NULL, `+hasPasskey+`,
			u.email_verified_at IS NULL,
			ARRAY(SELECT DISTINCT i.provider FROM auth.identities i WHERE i.user_id = u.id)
		FROM auth.users u WHERE lower(u.email) = $1`, email).Scan(&id, &addr, &name, &hasPassword, &disabled, &passkey, &unverified, &providers)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if disabled {
		m.deps.Log.Info("password reset not sent", "reason", "disabled", "user_id", id)
		return nil
	}
	msg := kernel.Mail{To: []string{addr}, Subject: "Reset your Pulseward password", Tag: "auth.password_reset"}
	sent := "link"
	if hasPassword || len(providers) == 0 || passkey && unverified {
		tok, hash := newToken()
		// One self-service link at a time: a new request replaces the previous one.
		err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM auth.password_resets WHERE expires_at < now()
				OR (user_id = $1 AND created_by IS NULL AND used_at IS NULL)`, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO auth.password_resets (token_hash, user_id, expires_at)
				VALUES ($1, $2, now() + make_interval(secs => $3))`, hash, id, selfResetTTL.Seconds())
			return err
		})
		if err != nil {
			return err
		}
		msg.Text = "Hello " + oneLine(name) + ",\n\n" +
			"someone, hopefully you, asked to reset the password of your Pulseward account at " + m.cfg.BaseURL + ".\n\n" +
			"Choose a new password within 30 minutes with this link (it works once):\n" +
			m.cfg.BaseURL + "/reset-password/" + tok + "\n\n" +
			"Setting a new password signs out all your sessions, revokes your API tokens and unlinks the sign-in providers " +
			"(such as Google or GitHub) connected to your account; you can link them again afterwards.\n\n"
		if passkey && unverified {
			msg.Text += "This account has a passkey, which stays: signing in with the new password also asks for it or for a recovery code. " +
				"If you did not add it, someone else may have signed up with your address: ask an administrator of this Pulseward instance to remove it.\n\n"
		}
		msg.Text += "If you did not ask for this, ignore this email: your account stays as it is.\n"
	} else {
		sent = "sign_in_hint"
		labels := make([]string, 0, len(providers))
		for _, p := range m.providers {
			if slices.Contains(providers, p.ID) {
				labels = append(labels, p.Label)
			}
		}
		how := "with a sign-in provider"
		if len(labels) > 0 {
			how = "with " + strings.Join(labels, " or ")
		}
		if passkey && m.webauthn != nil {
			how += " or with your passkey"
		}
		msg.Text = "Hello " + oneLine(name) + ",\n\n" +
			"someone, hopefully you, asked to reset the password of your Pulseward account at " + m.cfg.BaseURL + ".\n\n" +
			"Your account has no password: you sign in " + how + ". Use that button on the sign-in page:\n" +
			m.cfg.BaseURL + "/login\n\n" +
			"If you cannot sign in that way any more, ask an administrator of this Pulseward instance for a reset link.\n"
	}
	if err := m.deps.Mail.Send(ctx, msg); err != nil {
		return err
	}
	// The requester is unknown (as for failed sign-ins), so no actor.
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "auth.password_reset.requested", TargetType: "user", TargetID: id,
		Meta: map[string]any{"method": "email", "sent": sent}})
	return nil
}

// oneLine keeps a user-chosen name on one line in mail text.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// adminMail is the instance's SMTP configuration for the admin page (mail.Settings, never the
// password) plus openSignup.
func (m *Module) adminMail(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	var s mail.Settings
	if m.mail != nil {
		s = m.mail.Settings()
	}
	// openSignup: without email, open sign-up cannot verify addresses (the page warns).
	kernel.WriteJSON(w, http.StatusOK, struct {
		mail.Settings
		OpenSignup bool `json:"openSignup"`
	}{s, m.cfg.OpenSignup})
	return nil
}

// adminMailSave sets the SMTP server (409 mail_env while PULSEWARD_SMTP_* sets it). Whoever controls
// it reads every reset link, so a stale session confirms first.
func (m *Module) adminMailSave(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	p := principal(r)
	if err := m.requireRecentAuth(r.Context(), p.SessionID); err != nil {
		return err
	}
	var in mail.SettingsInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if m.mail == nil {
		return kernel.Errorf(http.StatusConflict, "mail_unavailable", "Email is not available on this instance.")
	}
	before := m.mail.Settings()
	s, err := m.mail.Save(r.Context(), in)
	if err != nil {
		return err
	}
	meta := map[string]any{"enabled": s.Enabled, "host": s.Host}
	if before.Host != s.Host {
		meta["previousHost"] = before.Host
	}
	m.audit(r.Context(), p.UserID, kernel.AuditEvent{Action: "auth.mail.updated", TargetType: "instance", Meta: meta})
	kernel.WriteJSON(w, http.StatusOK, s)
	return nil
}

// adminMailTest sends a test email to the admin's own address right away: {ok, error?}.
func (m *Module) adminMailTest(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	p := principal(r)
	if m.mail == nil || !m.deps.Mail.Enabled() {
		return kernel.Errorf(http.StatusConflict, "mail_disabled", "Email is not configured: save an SMTP server first.")
	}
	if !m.allowAccount("mailtest:user:"+p.UserID, limitMailTest) {
		return errRateLimited
	}
	u, err := m.userByID(ctx, p.UserID)
	if err != nil {
		return err
	}
	host, _ := m.mail.Status()
	sendErr := m.mail.SendNow(ctx, kernel.Mail{To: []string{u.Email}, Subject: "Test email from Pulseward", Tag: "auth.mail_test",
		Text: "This is a test email from your Pulseward instance at " + m.cfg.BaseURL + ".\n\nIt was sent through " + host +
			" because you clicked \"Send test email\" on the instance admin page. Email works.\n"})
	out := map[string]any{"ok": sendErr == nil}
	if sendErr != nil {
		out["error"] = sendErr.Error()
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.mail.tested", TargetType: "user", TargetID: p.UserID,
		Meta: map[string]any{"ok": sendErr == nil}})
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// securityMail tells the account owner about a security change of their account (password changed,
// two-factor authentication turned off, a passkey added or removed, a new API token) in their in-app inbox and, when SMTP is
// configured, by email, so a change made with a stolen session does not go unnoticed. The advice names passkeys because they
// survive a password reset. A failure is logged, never returned: the change is done.
func (m *Module) securityMail(ctx context.Context, userID, subject, what string) {
	if m.deps.UserNotify != nil { // the in-app inbox too, also without SMTP
		if err := m.deps.UserNotify.NotifyUsers(ctx, nil, []string{userID}, kernel.CategoryAccount, kernel.Notification{Source: "auth",
			Event: "account.security", Severity: kernel.SeverityWarning, Title: subject, URL: "/account/security",
			Body: what + ". If this was not you, reset your password and check your passkeys, sessions and API tokens."}); err != nil {
			m.deps.Log.Error("security notification", "user_id", userID, "err", err)
		}
	}
	if m.deps.Mail == nil || !m.deps.Mail.Enabled() {
		return
	}
	var addr, name string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT email, name FROM auth.users WHERE id = $1`, userID).Scan(&addr, &name); err != nil {
		m.deps.Log.Error("security mail", "user_id", userID, "err", err)
		return
	}
	err := m.deps.Mail.Send(ctx, kernel.Mail{To: []string{addr}, Subject: subject, Tag: "auth.security_notice",
		Text: "Hello " + oneLine(name) + ",\n\n" + what + " on your Pulseward account at " + m.cfg.BaseURL + ".\n\n" +
			"If this was you, nothing to do. If not, reset your password now (" + m.cfg.BaseURL + "/forgot-password), " +
			"then check your passkeys, sessions and API tokens under Account and tell an administrator of this Pulseward instance.\n"})
	if err != nil {
		m.deps.Log.Error("security mail", "user_id", userID, "err", err)
	}
}
