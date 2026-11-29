// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// Mail: the instance sends email through one SMTP server configured by the operator (any provider
// with SMTP: Resend, Brevo, Postmark, SES, an own server). core/mail owns the configuration, the
// outbox and the delivery; modules and core packages only call Mailer.Send. Without SMTP
// configured, Enabled is false and Send drops the message, so callers hide email-only features
// (e.g. "forgot password", status page subscriptions) behind Enabled.

// Mail is one message. Text is required; HTML is optional (sent as multipart/alternative).
// Message bodies may carry secrets (reset links), so implementations encrypt them at rest and
// never log them.
type Mail struct {
	To      []string // one or more recipient addresses, already validated
	Subject string   // one line
	Text    string
	HTML    string
	// Tag names the kind of mail for logs and the outbox ("auth.password_reset",
	// "tenancy.invitation", "uptime.subscription"); never personal data.
	Tag string
	// Unsubscribe is an optional absolute https URL for one-click unsubscribe (RFC 8058): sent as
	// List-Unsubscribe with List-Unsubscribe-Post, so the URL must accept
	// POST "List-Unsubscribe=One-Click" without a session. Set it on bulk mail (subscriptions).
	Unsubscribe string
}

// Mailer is implemented by core/mail.
type Mailer interface {
	// Enabled reports whether SMTP is configured on this instance.
	Enabled() bool
	// Send enqueues m for background delivery with retries. It never blocks on SMTP.
	Send(ctx context.Context, m Mail) error
}

// NopMailer drops everything; the default until core/mail is wired, and for tests.
type NopMailer struct{}

func (NopMailer) Enabled() bool                    { return false }
func (NopMailer) Send(context.Context, Mail) error { return nil }
