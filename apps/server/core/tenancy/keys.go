// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	keyPrefix   = "pwk_"
	keyRandLen  = 32
	base62      = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	lastUsedLag = time.Minute // last_used_at is written at most this often per key
)

// newKey returns "pwk_" + 32 random base62 characters.
func newKey() string {
	b := make([]byte, 0, len(keyPrefix)+keyRandLen)
	b = append(b, keyPrefix...)
	buf := make([]byte, 64)
	for len(b) < cap(b) {
		_, _ = rand.Read(buf) // never fails (crypto/rand panics on failure)
		for _, c := range buf {
			if c < 248 && len(b) < cap(b) { // 248 = 4*62: rejection sampling keeps it uniform
				b = append(b, base62[c%62])
			}
		}
	}
	return string(b)
}

type keyJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Module     string     `json:"module"`
	Kind       string     `json:"kind"`
	Prefix     string     `json:"prefix"`
	CreatedBy  *string    `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	RevokedAt  *time.Time `json:"revokedAt"`
}

// IngestKeyUsed implements kernel.KeyActivity (last_used_at is written on every authenticated
// ingest request, at most once a minute per key; revoked keys keep their history).
func (m *Module) IngestKeyUsed(ctx context.Context, projectIDs []string, module string) (bool, error) {
	var used bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenancy.api_keys WHERE project_id = ANY($1::uuid[])
		AND module = $2 AND kind = 'ingest' AND last_used_at IS NOT NULL)`, projectIDs, module).Scan(&used)
	if err != nil {
		return false, fmt.Errorf("ingest key used: %w", err)
	}
	return used, nil
}

const keyColumns = `id::text, name, module, kind, prefix, created_by::text, created_at, last_used_at, revoked_at`

func (m *Module) listKeys(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+keyColumns+` FROM tenancy.api_keys
		WHERE project_id = $1 ORDER BY revoked_at IS NOT NULL, created_at DESC`, kernel.ProjectFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyJSON])
	if err != nil {
		return fmt.Errorf("list keys: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"keys": list})
	return nil
}

func (m *Module) createKey(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name, Module, Kind string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	fields := map[string]string{}
	if e := nameError(in.Name); e != "" {
		fields["name"] = e
	}
	if !m.isProduct(in.Module) {
		fields["module"] = "Choose the product this key is for."
	}
	if in.Kind == "" {
		in.Kind = string(kernel.KeyIngest)
	}
	if in.Kind != string(kernel.KeyIngest) && in.Kind != string(kernel.KeyUpload) {
		fields["kind"] = "Choose ingest or upload."
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	raw := newKey()
	prefix := raw[:len(keyPrefix)+6]
	rows, _ := m.deps.Pool.Query(ctx, `INSERT INTO tenancy.api_keys (project_id, name, module, kind, prefix, key_hash, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+keyColumns, proj.ID, in.Name, in.Module, in.Kind, prefix, hash(raw), principal(r).UserID)
	k, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[keyJSON])
	if err != nil {
		return fmt.Errorf("create key: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.key.created", OrgID: proj.OrgID, ProjectID: proj.ID,
		TargetType: "key", TargetID: k.ID, Meta: map[string]any{"prefix": prefix, "name": in.Name, "module": in.Module, "kind": in.Kind}})
	// The raw key is returned this once and never stored.
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": raw})
	return nil
}

// isProduct reports whether id names an added product module (not a core module).
func (m *Module) isProduct(id string) bool {
	for _, mod := range m.modules {
		if i := mod.Info(); i.ID == id && !i.Core {
			return true
		}
	}
	return false
}

func (m *Module) revokeKey(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	id := r.PathValue("key")
	if !isUUID(id) {
		return errNotFound
	}
	var prefix string
	err := m.deps.Pool.QueryRow(ctx, `UPDATE tenancy.api_keys SET revoked_at = now()
		WHERE id = $1 AND project_id = $2 AND revoked_at IS NULL RETURNING prefix`, id, proj.ID).Scan(&prefix)
	if err != nil {
		return notFound(err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.key.revoked", OrgID: proj.OrgID, ProjectID: proj.ID,
		TargetType: "key", TargetID: id, Meta: map[string]any{"prefix": prefix}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ResolveKey implements kernel.KeyAuthenticator.
func (m *Module) ResolveKey(ctx context.Context, module string, kind kernel.KeyKind, raw string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	var (
		keyID    string
		revoked  bool
		lastUsed *time.Time
		o        kernel.Org
		p        kernel.Project
	)
	if !strings.HasPrefix(raw, keyPrefix) || len(raw) != len(keyPrefix)+keyRandLen {
		return kernel.Principal{}, o, p, kernel.ErrUnauthenticated
	}
	err := m.deps.Pool.QueryRow(ctx, `SELECT k.id::text, k.revoked_at IS NOT NULL, k.last_used_at,
			o.id::text, o.slug, o.name, p.id::text, p.slug, p.name
		FROM tenancy.api_keys k
		JOIN tenancy.projects p ON p.id = k.project_id
		JOIN tenancy.organizations o ON o.id = p.org_id
		WHERE k.key_hash = $1 AND k.module = $2 AND k.kind = $3`, hash(raw), module, string(kind)).Scan(&keyID, &revoked, &lastUsed, &o.ID, &o.Slug, &o.Name, &p.ID, &p.Slug, &p.Name)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && revoked) {
		return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
	}
	if err != nil {
		return kernel.Principal{}, kernel.Org{}, kernel.Project{}, fmt.Errorf("resolve key: %w", err)
	}
	p.OrgID = o.ID
	if lastUsed == nil || time.Since(*lastUsed) > lastUsedLag {
		// One of the concurrent requests of a busy key writes it; the others neither wait nor write.
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE tenancy.api_keys SET last_used_at = now() WHERE id = (SELECT id FROM tenancy.api_keys
			WHERE id = $1 AND last_used_at IS NOT DISTINCT FROM $2 FOR UPDATE SKIP LOCKED)`, keyID, lastUsed); err != nil {
			m.deps.Log.Error("api key last_used_at", "key", keyID, "err", err) // bookkeeping only, never fails the request
		}
	}
	return kernel.Principal{Kind: kernel.PrincipalKey, KeyID: keyID}, o, p, nil
}
