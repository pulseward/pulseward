package auth

import (
	"net/http"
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
