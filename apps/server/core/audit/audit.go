// Package audit is the core audit log module. It implements kernel.Auditor and serves the
// org audit log. It knows tenants only by the IDs callers pass; it never reads tenancy tables.
package audit

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	deps  kernel.Deps
	users kernel.Directory
}

// SetDirectory wires the user directory (auth); called once at startup.
func (m *Module) SetDirectory(d kernel.Directory) { m.users = d }

func New(deps kernel.Deps) *Module { return &Module{deps: deps} }

func (m *Module) Info() kernel.Info { return kernel.Info{ID: "audit", Label: "Audit log", Core: true} }

func (m *Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (m *Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "audit.log.view", Label: "View the audit log", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Sensitive: "Shows who did what, including IP addresses"},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	r.Org("GET", "/audit", "audit.log.view", m.list)
	return nil
}

// Record implements kernel.Auditor. It never fails the caller: errors are logged.
func (m *Module) Record(ctx context.Context, e kernel.AuditEvent) {
	actorType, actorID := "system", ""
	if p, ok := kernel.PrincipalFrom(ctx); ok {
		actorType = string(p.Kind)
		actorID = p.UserID
		if p.Kind == kernel.PrincipalKey {
			actorID = p.KeyID
		}
	}
	meta := e.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	rm := kernel.MetaFrom(ctx)
	// The change already happened: write even if the request is cancelled now.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO audit.events
		(org_id, project_id, actor_type, actor_id, action, target_type, target_id, meta, ip, user_agent)
		VALUES (nullif($1, '')::uuid, nullif($2, '')::uuid, $3, $4, $5, $6, $7, $8, $9, $10)`,
		e.OrgID, e.ProjectID, actorType, actorID, e.Action, e.TargetType, e.TargetID, meta, rm.IP, rm.UserAgent)
	if err != nil {
		m.deps.Log.Error("audit record", "action", e.Action, "org", e.OrgID, "err", err)
	}
}

type actorJSON struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

type eventJSON struct {
	ID         string          `json:"id"`
	Action     string          `json:"action"`
	Actor      actorJSON       `json:"actor"`
	ProjectID  *string         `json:"projectId"`
	TargetType string          `json:"targetType"`
	TargetID   string          `json:"targetId"`
	Meta       json.RawMessage `json:"meta"`
	IP         string          `json:"ip"`
	UserAgent  string          `json:"userAgent"`
	CreatedAt  time.Time       `json:"createdAt"`
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// list: GET /api/v1/orgs/{org}/audit?before=<id>&action=<prefix>&actor=<userId>&limit=, newest first.
func (m *Module) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	ctx := r.Context()
	limit := defaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return kernel.Invalid(map[string]string{"limit": "must be a positive number"})
		}
		limit = min(n, maxLimit)
	}
	var before, actor, action *string
	if s := q.Get("before"); s != "" {
		if !uuidRe.MatchString(s) {
			return kernel.Invalid(map[string]string{"before": "must be an event ID"})
		}
		before = &s
	}
	if s := q.Get("actor"); s != "" {
		actor = &s
	}
	if s := q.Get("action"); s != "" {
		// Prefix match; escape LIKE wildcards in the input.
		s = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
		action = &s
	}
	// Keyset pagination on (created_at, id); the cursor is an event ID of the same org.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT e.id::text, e.action, e.actor_type, e.actor_id, e.project_id::text,
			e.target_type, e.target_id, e.meta, e.ip, e.user_agent, e.created_at
		FROM audit.events e
		WHERE e.org_id = $1
		  AND ($2::text IS NULL OR (e.created_at, e.id) < (
			SELECT c.created_at, c.id FROM audit.events c WHERE c.org_id = $1 AND c.id = $2::uuid))
		  AND ($3::text IS NULL OR (e.actor_type = 'user' AND e.actor_id = $3))
		  AND ($4::text IS NULL OR e.action LIKE $4)
		ORDER BY e.created_at DESC, e.id DESC
		LIMIT $5`, kernel.OrgFrom(ctx).ID, before, actor, action, limit+1)
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventJSON, error) {
		var e eventJSON
		return e, row.Scan(&e.ID, &e.Action, &e.Actor.Type, &e.Actor.ID, &e.ProjectID,
			&e.TargetType, &e.TargetID, &e.Meta, &e.IP, &e.UserAgent, &e.CreatedAt)
	})
	if err != nil {
		m.deps.Log.Error("audit list", "err", err)
		return fmt.Errorf("audit list: %w", err)
	}
	var next *string
	if len(events) > limit {
		events = events[:limit]
		next = &events[limit-1].ID
	}
	if err := m.enrich(ctx, events); err != nil {
		m.deps.Log.Error("audit list: directory", "err", err)
		return fmt.Errorf("audit list: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "next": next})
	return nil
}

// enrich adds names and emails of user actors.
func (m *Module) enrich(ctx context.Context, events []eventJSON) error {
	var ids []string
	for _, e := range events {
		if e.Actor.Type == "user" && e.Actor.ID != "" {
			ids = append(ids, e.Actor.ID)
		}
	}
	if len(ids) == 0 || m.users == nil {
		return nil
	}
	users, err := m.users.Users(ctx, ids)
	if err != nil {
		return err
	}
	for i := range events {
		if u, ok := users[events[i].Actor.ID]; ok && events[i].Actor.Type == "user" {
			events[i].Actor.Name, events[i].Actor.Email = u.Name, u.Email
		}
	}
	return nil
}
