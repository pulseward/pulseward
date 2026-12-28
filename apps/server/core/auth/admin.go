// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Instance administration: users of the whole instance, for instance admins only (others get 404).

var errDisabled = kernel.Errorf(http.StatusForbidden, "account_disabled", "This account is disabled. Ask an administrator of this Pulseward instance.")

const maxAdminUsers = 1000

func (m *Module) requireInstanceAdmin(r *http.Request) error {
	if !principal(r).InstanceAdmin {
		return errNotFound
	}
	return nil
}

// adminListUsers lists the instance's users, newest first.
// ponytail: capped at maxAdminUsers without paging; add search and keyset paging when instances grow past it.
func (m *Module) adminListUsers(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	type adminUser struct {
		ID            string     `json:"id"`
		Email         string     `json:"email"`
		Name          string     `json:"name"`
		AvatarURL     *string    `json:"avatarUrl"`
		InstanceAdmin bool       `json:"instanceAdmin"`
		TwoFactor     bool       `json:"twoFactorEnabled"`
		HasPassword   bool       `json:"hasPassword"`
		EmailVerified bool       `json:"emailVerified"`
		TOTPEnabled   bool       `json:"totpEnabled"`
		HasPasskey    bool       `json:"hasPasskey"`
		CreatedAt     time.Time  `json:"createdAt"`
		LastSeenAt    *time.Time `json:"lastSeenAt"`
		DisabledAt    *time.Time `json:"disabledAt"`
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+userCols+`, u.created_at,
			(SELECT max(s.last_seen_at) FROM auth.sessions s WHERE s.user_id = u.id), u.disabled_at
		FROM auth.users u ORDER BY u.created_at DESC LIMIT $1`, maxAdminUsers)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[adminUser])
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"users": list, "truncated": len(list) == maxAdminUsers})
	return nil
}

// adminDisableUser blocks sign-in and revokes every session; adminEnableUser undoes the block.
func (m *Module) adminDisableUser(w http.ResponseWriter, r *http.Request) error {
	return m.setDisabled(w, r, true)
}

func (m *Module) adminEnableUser(w http.ResponseWriter, r *http.Request) error {
	return m.setDisabled(w, r, false)
}

func (m *Module) setDisabled(w http.ResponseWriter, r *http.Request, disable bool) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	p := principal(r)
	target := r.PathValue("id")
	if disable && target == p.UserID {
		return kernel.Errorf(http.StatusUnprocessableEntity, "self", "You cannot disable your own account.")
	}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if disable {
			// Same lock order as setInstanceAdmin (every admin row, in ID order), so a concurrent
			// disable or demotion waits and the instance keeps one enabled admin.
			if _, err := tx.Exec(ctx, `SELECT 1 FROM auth.users WHERE instance_admin ORDER BY id FOR UPDATE`); err != nil {
				return err
			}
			var admin, enabled bool
			err := tx.QueryRow(ctx, `SELECT instance_admin, disabled_at IS NULL FROM auth.users WHERE id::text = $1 FOR UPDATE`, target).Scan(&admin, &enabled)
			if errors.Is(err, pgx.ErrNoRows) {
				return errNotFound
			}
			if err != nil {
				return err
			}
			if admin && enabled {
				var others int
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.users
					WHERE instance_admin AND disabled_at IS NULL AND id::text <> $1`, target).Scan(&others); err != nil {
					return err
				}
				if others == 0 {
					return errLastAdmin
				}
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE auth.users SET disabled_at = CASE WHEN $2 THEN coalesce(disabled_at, now()) END, updated_at = now()
			WHERE id::text = $1`, target, disable)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNotFound
		}
		if disable {
			return m.revokeAll(ctx, tx, target, "")
		}
		return nil
	})
	if err != nil {
		return err
	}
	action := "auth.user.enabled"
	if disable {
		action = "auth.user.disabled"
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: action, TargetType: "user", TargetID: target})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// adminGeoIP shows the geolocation databases (downloaded DB-IP Lite, PULSEWARD_GEOIP_DB files, or off).
func (m *Module) adminGeoIP(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, clientinfo.Status())
	return nil
}

// adminGeoIPCheck looks for a new edition right away (download mode; 409 otherwise).
func (m *Module) adminGeoIPCheck(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	if !clientinfo.CheckNow() {
		return kernel.Errorf(http.StatusConflict, "geoip_env", "Geolocation is set by PULSEWARD_GEOIP_DB on this instance.")
	}
	m.audit(r.Context(), principal(r).UserID, kernel.AuditEvent{Action: "auth.geoip.checked", TargetType: "instance"})
	kernel.WriteJSON(w, http.StatusAccepted, clientinfo.Status())
	return nil
}

// adminSetAdmin grants or revokes instance admin ({admin: bool}). It needs a recent sign-in, and the
// instance always keeps one enabled admin. Takes effect on the user's next request.
func (m *Module) adminSetAdmin(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	var in struct {
		Admin *bool `json:"admin"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Admin == nil {
		return kernel.Invalid(map[string]string{"admin": "is required (true or false)"})
	}
	ctx := r.Context()
	p := principal(r)
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	target := r.PathValue("id")
	changed, err := m.setInstanceAdmin(ctx, "id::text = $1", target, *in.Admin)
	if err != nil {
		return err
	}
	if changed != "" {
		m.audit(ctx, p.UserID, kernel.AuditEvent{Action: adminAction(*in.Admin), TargetType: "user", TargetID: changed})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func adminAction(admin bool) string {
	if admin {
		return "auth.user.admin_granted"
	}
	return "auth.user.admin_revoked"
}

var errLastAdmin = kernel.Errorf(http.StatusConflict, "last_admin", "This is the only enabled instance admin. Make another user an admin first.")

// setInstanceAdmin sets the flag on the user matching where ($1 = arg) and returns its ID when the
// flag changed ("" when it already had that value). Revoking the last enabled admin fails with
// errLastAdmin; every admin row is locked first, in ID order, so concurrent changes run one after
// the other (two revocations can neither both pass nor deadlock).
func (m *Module) setInstanceAdmin(ctx context.Context, where, arg string, admin bool) (string, error) {
	var id string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM auth.users WHERE instance_admin ORDER BY id FOR UPDATE`); err != nil {
			return err
		}
		var was bool
		err := tx.QueryRow(ctx, `SELECT id::text, instance_admin FROM auth.users WHERE `+where+` FOR UPDATE`, arg).Scan(&id, &was)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if was == admin {
			id = ""
			return nil
		}
		if !admin {
			var others int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.users
				WHERE instance_admin AND disabled_at IS NULL AND id::text <> $1`, id).Scan(&others); err != nil {
				return err
			}
			if others == 0 {
				return errLastAdmin
			}
		}
		_, err = tx.Exec(ctx, `UPDATE auth.users SET instance_admin = $2, updated_at = now() WHERE id::text = $1`, id, admin)
		return err
	})
	return id, err
}

// CLIPromote makes the user with this email an instance admin (pulseward admin promote).
func (m *Module) CLIPromote(ctx context.Context, email string) error {
	id, err := m.setInstanceAdmin(ctx, "lower(email) = lower($1)", strings.TrimSpace(email), true)
	if errors.Is(err, errNotFound) {
		return fmt.Errorf("no user with the email %s", email)
	}
	if err != nil {
		return err
	}
	if id != "" {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "auth.user.admin_granted", TargetType: "user", TargetID: id, Meta: map[string]any{"via": "cli"}})
	}
	return nil
}

// CLIResetLink recovers an account from the server's shell (pulseward admin reset): a one-time reset
// link (resetTTL); every session and API token is revoked at once, as using a reset link does.
// Two-factor authentication stays on unless disable2FA (pulseward admin reset --disable-2fa: the user
// lost the second factor and has no recovery codes; whoever runs it controls the server anyway), which
// removes the authenticator app, the recovery codes and all passkeys.
// created_by is the user itself, not NULL: the link was not mailed, so using it verifies no email
// address.
func (m *Module) CLIResetLink(ctx context.Context, email string, disable2FA bool) (url string, twoFactorOff bool, err error) {
	tok, hash := newToken()
	var id string
	var twoFactor bool
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT u.id::text, `+twoFactorOn+` FROM auth.users u WHERE lower(u.email) = lower($1) FOR UPDATE`,
			strings.TrimSpace(email)).Scan(&id, &twoFactor)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no user with the email %s", email)
		}
		if err != nil {
			return err
		}
		// A recovery: whoever still holds a session, token or older reset link is out.
		if err := m.revokeAll(ctx, tx, id, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO auth.password_resets (token_hash, user_id, created_by, expires_at)
			VALUES ($1, $2, $2, now() + make_interval(secs => $3))`, hash, id, resetTTL.Seconds()); err != nil {
			return err
		}
		if !disable2FA {
			return nil
		}
		twoFactorOff = twoFactor
		return deleteSecondFactors(ctx, tx, id)
	})
	if err != nil {
		return "", false, err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "auth.password_reset.created", TargetType: "user", TargetID: id,
		Meta: map[string]any{"via": "cli", "twoFactorDisabled": twoFactorOff}})
	return m.cfg.BaseURL + "/reset-password/" + tok, twoFactorOff, nil
}
