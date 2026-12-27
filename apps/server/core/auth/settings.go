// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The keys of auth.settings. A key is persisted: only ever add, never rename.
const settingInstanceName = "instance_name"

const (
	defaultInstanceName = "Pulseward"
	maxInstanceName     = 40
	instanceNameTTL     = 30 * time.Second // how long other instances serve the old name
)

// setting is one instance setting with who changed it last (nil: never, or the user is deleted).
type setting[T any] struct {
	Value     T          `json:"value"`
	UpdatedAt *time.Time `json:"updatedAt"`
	UpdatedBy *string    `json:"updatedBy"` // name
}

// loadSetting reads a key of auth.settings, def when it was never set.
func loadSetting[T any](ctx context.Context, m *Module, key string, def T) (setting[T], error) {
	s := setting[T]{Value: def}
	var raw []byte
	err := m.deps.Pool.QueryRow(ctx, `SELECT s.value, s.updated_at, u.name FROM auth.settings s LEFT JOIN auth.users u ON u.id = s.updated_by
		WHERE s.key = $1`, key).Scan(&raw, &s.UpdatedAt, &s.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &s.Value)
	}
	if err != nil {
		return setting[T]{Value: def}, fmt.Errorf("load setting %s: %w", key, err)
	}
	return s, nil
}

func (m *Module) saveSetting(ctx context.Context, key string, value any, userID string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("save setting %s: %w", key, err)
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.settings (key, value, updated_by) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now()`, key, raw, userID); err != nil {
		return fmt.Errorf("save setting %s: %w", key, err)
	}
	return nil
}

// instanceName caches the name: every page load reads it.
type instanceName struct {
	mu    sync.Mutex
	value string
	until time.Time
}

// InstanceName is the name of the installed app and the browser tab, set by an instance admin. Without
// the database it stays the last known one.
func (m *Module) InstanceName(ctx context.Context) string {
	m.name.mu.Lock()
	defer m.name.mu.Unlock()
	if m.name.value == "" {
		m.name.value = defaultInstanceName
	}
	if time.Now().Before(m.name.until) {
		return m.name.value
	}
	// Not the request's context: a client that hangs up must not fail the read for everyone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	s, err := loadSetting(ctx, m, settingInstanceName, defaultInstanceName)
	if err != nil {
		m.deps.Log.Error("instance name", "err", err)
	} else {
		m.name.value = s.Value
	}
	m.name.until = time.Now().Add(instanceNameTTL)
	return m.name.value
}

// adminSettings: GET /auth/admin/settings - every instance setting as {value, updatedAt, updatedBy}.
func (m *Module) adminSettings(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	name, err := loadSetting(r.Context(), m, settingInstanceName, defaultInstanceName)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"instanceName": name})
	return nil
}

// adminSaveSettings: PUT /auth/admin/settings {instanceName?} - absent = unchanged, "" = the default.
func (m *Module) adminSaveSettings(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	var in struct {
		InstanceName *string `json:"instanceName"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.InstanceName != nil {
		name := strings.TrimSpace(*in.InstanceName)
		if name == "" {
			name = defaultInstanceName
		}
		if utf8.RuneCountInString(name) > maxInstanceName || strings.ContainsFunc(name, unicode.IsControl) {
			return kernel.Invalid(map[string]string{"instanceName": fmt.Sprintf("must be at most %d characters on one line", maxInstanceName)})
		}
		ctx, userID := r.Context(), principal(r).UserID
		before, err := loadSetting(ctx, m, settingInstanceName, defaultInstanceName)
		if err != nil {
			return err
		}
		if name != before.Value {
			if err := m.saveSetting(ctx, settingInstanceName, name, userID); err != nil {
				return err
			}
			m.name.mu.Lock()
			m.name.until = time.Time{}
			m.name.mu.Unlock()
			m.audit(ctx, userID, kernel.AuditEvent{Action: "auth.settings.updated", TargetType: "instance",
				Meta: map[string]any{"instanceName": name, "previousInstanceName": before.Value}})
		}
	}
	return m.adminSettings(w, r)
}
