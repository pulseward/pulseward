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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The keys of auth.settings. A key is persisted: only ever add, never rename.
// The modules name theirs in kernel.Setting ("errors.retention_days").
const settingInstanceName = "instance_name"

const (
	defaultInstanceName = "Pulseward"
	maxInstanceName     = 40
	settingsEvery       = 30 * time.Second // how long other instances keep an old setting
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

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func saveSetting(ctx context.Context, db execer, key string, value any, userID string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("save setting %s: %w", key, err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO auth.settings (key, value, updated_by) VALUES ($1, $2, $3)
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
	m.name.until = time.Now().Add(settingsEvery)
	return m.name.value
}

// adminSettings: GET /auth/admin/settings {instanceName: {value, updatedAt, updatedBy}, settings: [...]},
// settings = what the modules let an instance admin change (kernel.Setting).
func (m *Module) adminSettings(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	name, err := loadSetting(r.Context(), m, settingInstanceName, defaultInstanceName)
	if err != nil {
		return err
	}
	saved, err := m.savedSettings(r.Context())
	if err != nil {
		return err
	}
	type settingJSON struct {
		Key       string     `json:"key"`
		Label     string     `json:"label"`
		Value     any        `json:"value"` // in effect: a number or a boolean
		Default   any        `json:"default"`
		Min       int        `json:"min"`
		Max       int        `json:"max"`
		Env       string     `json:"env,omitempty"` // the variable that sets it: read-only here
		UpdatedAt *time.Time `json:"updatedAt"`
		UpdatedBy *string    `json:"updatedBy"`
	}
	list := []settingJSON{}
	for _, s := range m.settings() {
		j := settingJSON{Key: s.Key, Label: s.Label, Value: s.JSON(s.Get()), Default: s.JSON(s.Default), Min: s.Min, Max: s.Max,
			UpdatedAt: saved[s.Key].UpdatedAt, UpdatedBy: saved[s.Key].UpdatedBy}
		if s.Locked {
			j.Env = s.Env
		}
		list = append(list, j)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"instanceName": name, "settings": list})
	return nil
}

// savedSetting is a row of auth.settings for a module's setting.
type savedSetting struct {
	Key       string
	Value     json.RawMessage
	UpdatedAt *time.Time
	UpdatedBy *string
}

// settings are the modules' settings (kernel.Configurable).
func (m *Module) settings() []*kernel.Setting {
	var out []*kernel.Setting
	for _, mod := range m.modules {
		if c, ok := mod.(kernel.Configurable); ok {
			out = append(out, c.Settings()...)
		}
	}
	return out
}

func (m *Module) savedSettings(ctx context.Context) (map[string]savedSetting, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT s.key, s.value, s.updated_at, u.name FROM auth.settings s LEFT JOIN auth.users u ON u.id = s.updated_by`)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[savedSetting])
	if err != nil {
		return nil, fmt.Errorf("load settings: %w", err)
	}
	out := make(map[string]savedSetting, len(list))
	for _, s := range list {
		out[s.Key] = s
	}
	return out, nil
}

// LoadSettings applies the saved values to the modules. It must succeed before they run: with the
// defaults they could delete data that was to be kept, or store IPs that were not to be stored.
func (m *Module) LoadSettings(ctx context.Context) error {
	saved, err := m.savedSettings(ctx)
	if err != nil {
		return err
	}
	for _, s := range m.settings() {
		v := s.Default
		if row, ok := saved[s.Key]; ok && !s.Locked {
			if v, err = s.Parse(row.Value); err != nil {
				return fmt.Errorf("setting %s: %w", s.Key, err)
			}
		}
		s.Set(v)
	}
	return nil
}

// Run implements kernel.Runner: it picks up what was saved on another instance. When the database
// fails, the last known values stay.
func (m *Module) Run(ctx context.Context) error {
	t := time.NewTicker(settingsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := m.LoadSettings(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("instance settings", "err", err)
		}
	}
}

// saveSettings saves modules' settings (null = the default), all or none. A shorter retention
// deletes data for good, the audit log's included, so a stolen session alone must not be enough.
func (m *Module) saveSettings(ctx context.Context, p kernel.Principal, in map[string]json.RawMessage) error {
	known := map[string]*kernel.Setting{}
	for _, s := range m.settings() {
		known[s.Key] = s
	}
	values, fields := map[string]int{}, map[string]string{}
	for key, raw := range in {
		s := known[key]
		if s == nil {
			fields[key] = "is not a setting"
			continue
		}
		if s.Locked {
			fields[key] = "is set by " + s.Env
			continue
		}
		if string(raw) == "null" {
			values[key] = s.Default
			continue
		}
		v, err := s.Parse(raw)
		if err != nil {
			fields[key] = err.Error()
		}
		values[key] = v
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	saved, err := m.savedSettings(ctx)
	if err != nil {
		return err
	}
	before, after := map[string]any{}, map[string]any{}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		for key, v := range values {
			s, old := known[key], known[key].Default
			if row, ok := saved[key]; ok {
				old, _ = s.Parse(row.Value)
			}
			if v == old {
				continue
			}
			before[key], after[key] = s.JSON(old), s.JSON(v)
			if err := saveSetting(ctx, tx, key, after[key], p.UserID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || len(after) == 0 {
		return err
	}
	for key := range after {
		known[key].Set(values[key])
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.settings.updated", TargetType: "instance", Meta: map[string]any{"old": before, "new": after}})
	return nil
}

// adminSaveSettings: PUT /auth/admin/settings {instanceName?, settings?: {<key>: number, boolean or null}} -
// absent = unchanged, "" and null = the default. settings need a recent sign-in.
func (m *Module) adminSaveSettings(w http.ResponseWriter, r *http.Request) error {
	if err := m.requireInstanceAdmin(r); err != nil {
		return err
	}
	var in struct {
		InstanceName *string                    `json:"instanceName"`
		Settings     map[string]json.RawMessage `json:"settings"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Settings) > 0 {
		if err := m.saveSettings(r.Context(), principal(r), in.Settings); err != nil {
			return err
		}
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
			if err := saveSetting(ctx, m.deps.Pool, settingInstanceName, name, userID); err != nil {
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
