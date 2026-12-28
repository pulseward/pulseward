// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Changing the account's email address and deleting the account.
//
//	POST   /api/v1/account/email {email}  -> 200 {status: sent | changed}
//	DELETE /api/v1/account {confirm}      -> 204  confirm = the account's email address
//
// With SMTP the new address counts only once its link is opened (/verify-email/<token>, the page and
// route of sign-up verification): until then nothing changes. Without SMTP it changes at once and is
// unverified. The link is a sealed emailChange, nothing is stored: it stops working when the address,
// its verification or the password changes, so it works once (also after a change back to the old
// address) and whoever gets the notice at the old address can still stop it.

var limitEmailChange = limit{5, time.Hour} // per user

type emailChange struct {
	User     string     `json:"u"`
	Old      string     `json:"o"`
	New      string     `json:"n"`
	Password []byte     `json:"p"` // hash of the password hash at the request
	Verified *time.Time `json:"v"` // when Old was verified: differs once the address was changed back
	Expires  time.Time  `json:"x"`
}

func passwordMark(hash *string) []byte {
	if hash == nil {
		return hashToken("")
	}
	return hashToken(*hash)
}

func (m *Module) openEmailChange(token string) (emailChange, bool) {
	var c emailChange
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return c, false
	}
	plain, err := open(m.emailKey, b)
	return c, err == nil && json.Unmarshal(plain, &c) == nil
}

func (m *Module) changeEmail(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		Email string `json:"email"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Email = strings.TrimSpace(in.Email)
	f := map[string]string{}
	validEmail(f, in.Email)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	c := emailChange{User: p.UserID, New: in.Email, Expires: time.Now().Add(verifyTTL)}
	var name string
	var hash *string
	var taken bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT email, name, password_hash, email_verified_at, EXISTS (SELECT 1 FROM auth.users o WHERE lower(o.email) = lower($2))
		FROM auth.users WHERE id = $1`, p.UserID, in.Email).Scan(&c.Old, &name, &hash, &c.Verified, &taken); err != nil {
		return err
	}
	// The address receives password reset links: a stolen session alone must not move it.
	// After reading the password: a reset in between voids the link or fails this check.
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	if !m.allowAccount("email:user:"+p.UserID, limitEmailChange) {
		return errRateLimited
	}
	if strings.EqualFold(c.Old, in.Email) {
		return kernel.Invalid(map[string]string{"email": "is already your address"})
	}
	if taken {
		return errEmailTaken
	}
	c.Password = passwordMark(hash)
	if !m.deps.Mail.Enabled() {
		if err := m.setEmail(ctx, c, false); err != nil {
			return err
		}
		m.securityMail(ctx, p.UserID, "The email address of your Pulseward account was changed", "The email address was changed")
		return ok(w, "changed")
	}
	plain, _ := json.Marshal(c)
	link := m.cfg.BaseURL + "/verify-email/" + base64.RawURLEncoding.EncodeToString(seal(m.emailKey, plain))
	if err := m.deps.Mail.Send(ctx, kernel.Mail{To: []string{in.Email}, Subject: "Confirm your new email address for Pulseward", Tag: "auth.email_change",
		Text: "Hello " + oneLine(name) + ",\n\n" +
			"please confirm that this is the new email address of your Pulseward account at " + m.cfg.BaseURL + ".\n\n" +
			"Open this link within 24 hours:\n" + link + "\n\n" +
			"Until then your account keeps its current address. If you did not ask for this, ignore this email.\n"}); err != nil {
		return err
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.email.change_requested", TargetType: "user", TargetID: p.UserID})
	m.securityMail(ctx, p.UserID, "A new email address was requested for your Pulseward account",
		"A new email address was requested")
	return ok(w, "sent")
}

var errEmailLink = kernel.Errorf(http.StatusBadRequest, "invalid_token", "The link is invalid or expired. Change the address again on your account page.")

func (m *Module) confirmEmailChange(w http.ResponseWriter, r *http.Request, c emailChange) error {
	if time.Now().After(c.Expires) {
		return errEmailLink
	}
	if err := m.setEmail(r.Context(), c, true); err != nil {
		return err
	}
	return ok(w, "changed")
}

// setEmail makes c.New the user's address if the account is still as it was when c was made.
func (m *Module) setEmail(ctx context.Context, c emailChange, verified bool) error {
	var name string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var hash *string
		err := tx.QueryRow(ctx, `SELECT name, password_hash FROM auth.users WHERE id = $1 AND email = $2 AND email_verified_at IS NOT DISTINCT FROM $3
			AND disabled_at IS NULL FOR UPDATE`, c.User, c.Old, c.Verified).Scan(&name, &hash)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && subtle.ConstantTimeCompare(passwordMark(hash), c.Password) != 1) {
			return errEmailLink
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth.users SET email = $2, email_verified_at = CASE WHEN $3 THEN now() END, updated_at = now() WHERE id = $1`,
			c.User, c.New, verified); err != nil {
			return err
		}
		// Links mailed to the old address end with it.
		if _, err := tx.Exec(ctx, `DELETE FROM auth.email_verifications WHERE user_id = $1`, c.User); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE auth.password_resets SET used_at = now() WHERE user_id = $1 AND used_at IS NULL`, c.User)
		return err
	})
	if isUniqueViolation(err) {
		return errEmailTaken
	}
	if err != nil {
		return err
	}
	m.audit(ctx, c.User, kernel.AuditEvent{Action: "auth.email.changed", TargetType: "user", TargetID: c.User, Meta: map[string]any{"verified": verified}})
	if m.deps.Mail.Enabled() {
		if err := m.deps.Mail.Send(ctx, kernel.Mail{To: []string{c.Old}, Subject: "The email address of your Pulseward account was changed", Tag: "auth.security_notice",
			Text: "Hello " + oneLine(name) + ",\n\n" +
				"your Pulseward account at " + m.cfg.BaseURL + " now has another email address. This address no longer receives its mail.\n\n" +
				"If this was not you, tell an administrator of this Pulseward instance right away.\n"}); err != nil {
			m.deps.Log.Error("email change notice", "user_id", c.User, "err", err)
		}
	}
	return nil
}

// userRemover is core/tenancy's part of deleting an account (tenancy.Module.RemoveUser).
type userRemover interface {
	RemoveUser(ctx context.Context, tx pgx.Tx, userID, email string) (audit func(), err error)
}

// deleteAccount deletes the caller's account for good: sessions, tokens, sign-in methods,
// memberships and notifications go with it, what they wrote stays without a name (foreign keys ON
// DELETE SET NULL). Refused for the last enabled instance admin and the only owner of an organization.
// ponytail: an organization created by the same user in the same instant could end up without an
// owner; lock the user row in createOrg if that ever happens.
func (m *Module) deleteAccount(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	var in struct {
		Confirm string `json:"confirm"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	u, err := m.userByID(ctx, p.UserID)
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(in.Confirm), u.Email) {
		return kernel.Invalid(map[string]string{"confirm": "must be your email address"})
	}
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	orgs, wired := m.tenancy.(userRemover)
	if !wired {
		return errors.New("delete account: tenancy cannot remove users")
	}
	var audit func()
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		// Organizations first: accepting an invitation locks in this order too (org, then user).
		if audit, err = orgs.RemoveUser(ctx, tx, p.UserID, u.Email); err != nil {
			return err
		}
		// Every admin row, in ID order, as setInstanceAdmin and setDisabled do.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM auth.users WHERE instance_admin ORDER BY id FOR UPDATE`); err != nil {
			return err
		}
		var last bool
		if err := tx.QueryRow(ctx, `SELECT instance_admin AND NOT EXISTS (SELECT 1 FROM auth.users o
			WHERE o.instance_admin AND o.disabled_at IS NULL AND o.id <> u.id) FROM auth.users u WHERE id = $1`, p.UserID).Scan(&last); err != nil {
			return err
		}
		if last {
			return errLastAdmin
		}
		_, err = tx.Exec(ctx, `DELETE FROM auth.users WHERE id = $1`, p.UserID)
		return err
	})
	if err != nil {
		return err
	}
	audit()
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.user.deleted", TargetType: "user", TargetID: p.UserID})
	m.clearCookie(w, sessionCookie)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
