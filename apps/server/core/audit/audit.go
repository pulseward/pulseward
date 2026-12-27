// SPDX-License-Identifier: AGPL-3.0-only

// Package audit is the core audit log module. It implements kernel.Auditor and serves the
// org audit log. It knows tenants only by the IDs callers pass; it never reads tenancy tables.
package audit

import (
	"context"
	"embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	deps    kernel.Deps
	users   kernel.Directory
	members func(ctx context.Context, orgID string) (map[string]time.Time, error)
	// retention: days to keep events (default 365); 0 keeps them forever.
	retention *kernel.Setting
}

// SetDirectory wires the user directory (auth); called once at startup.
func (m *Module) SetDirectory(d kernel.Directory) { m.users = d }

// SetMembers wires the org member lookup (tenancy: user ID -> joined at), so the org log can show
// members' account events. Called once at startup; without it the log shows org events only.
func (m *Module) SetMembers(f func(ctx context.Context, orgID string) (map[string]time.Time, error)) {
	m.members = f
}

func New(deps kernel.Deps) *Module {
	return &Module{deps: deps, retention: kernel.NewSetting("audit.retention_days", "Audit log", "PULSEWARD_AUDIT_RETENTION_DAYS", defaultRetention, 0, 3650)}
}

// Settings implements kernel.Configurable.
func (m *Module) Settings() []*kernel.Setting { return []*kernel.Setting{m.retention} }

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
	r.Org("GET", "/audit/export", "audit.log.view", m.export)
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
	if p, _ := kernel.PrincipalFrom(ctx); p.TokenID != "" {
		// Done with a personal API token (e.g. by an AI assistant over MCP): name it. Copy, the caller owns e.Meta.
		meta = maps.Clone(meta)
		meta["token"] = p.TokenID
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
	exportLimit  = 10000
)

// filter is the parsed query of list and export.
type filter struct {
	id, before, actor, action, target *string
	from, to                          *time.Time
	sort                              string // a key of auditSorts
	asc                               bool
}

// auditSorts are the list orders (?sort=): the sort columns before the created_at, id tie-breakers.
var auditSorts = map[string]string{"time": "", "action": "e.action, ", "ip": "e.ip, "}

func parseFilter(q url.Values) (filter, error) {
	var f filter
	fields := map[string]string{}
	opt := func(k string) *string {
		if s := q.Get(k); s != "" {
			return &s
		}
		return nil
	}
	f.id, f.before, f.actor, f.target = opt("id"), opt("before"), opt("actor"), opt("target")
	for k, v := range map[string]*string{"id": f.id, "before": f.before} {
		if v != nil && !uuidRe.MatchString(*v) {
			fields[k] = "must be an event ID"
		}
	}
	f.sort = q.Get("sort")
	if f.sort == "" {
		f.sort = "time"
	}
	if _, ok := auditSorts[f.sort]; !ok {
		fields["sort"] = "must be time, action or ip"
	}
	switch q.Get("order") {
	case "", "desc":
	case "asc":
		f.asc = true
	default:
		fields["order"] = "must be asc or desc"
	}
	if s := q.Get("action"); s != "" {
		// Prefix match; escape LIKE wildcards in the input.
		s = db.EscapeLike(s) + "%"
		f.action = &s
	}
	for k, dst := range map[string]**time.Time{"from": &f.from, "to": &f.to} {
		if s := q.Get(k); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				fields[k] = "must be an RFC 3339 timestamp"
				continue
			}
			*dst = &t
		}
	}
	if len(fields) > 0 {
		return f, kernel.Invalid(fields)
	}
	return f, nil
}

// visible is the SQL predicate for events of alias a the current org may see ($1 org, $9/$10 members and since).
// The cursor row is checked too, so a foreign event ID never reveals its position in the order.
func visible(a string) string {
	return strings.NewReplacer("e.", a+".").Replace(`(e.org_id = $1 OR (e.org_id IS NULL AND e.action LIKE 'auth.%' AND EXISTS (
				SELECT 1 FROM unnest($9::text[], $10::timestamptz[]) AS mb(id, since)
				WHERE e.created_at >= mb.since AND ((e.actor_type = 'user' AND e.actor_id = mb.id)
					OR (e.target_type = 'user' AND e.target_id = mb.id)))))`)
}

// query returns up to limit events of the org matching f in f's order (default newest first). Besides the org's
// own events it includes account events (auth.*, no org) of current members since they joined:
// sign-ins, 2FA and password changes, and what an instance admin did to their account.
func (m *Module) query(ctx context.Context, orgID string, f filter, limit int) ([]eventJSON, error) {
	var ids []string
	var since []time.Time
	if m.members != nil {
		ms, err := m.members(ctx, orgID)
		if err != nil {
			return nil, fmt.Errorf("members: %w", err)
		}
		for id, t := range ms {
			ids, since = append(ids, id), append(since, t)
		}
	}
	// Keyset pagination on (<sort column>, created_at, id). The cursor only gives a position; rows are filtered anyway.
	// cols, op and dir come from constants (auditSorts), never from the request.
	cols := auditSorts[f.sort]
	op, dir := "<", "DESC"
	if f.asc {
		op, dir = ">", "ASC"
	}
	keys := cols + "e.created_at, e.id"
	order := strings.ReplaceAll(keys, ",", " "+dir+",") + " " + dir
	rows, _ := m.deps.Pool.Query(ctx, `SELECT e.id::text, e.action, e.actor_type, e.actor_id, e.project_id::text,
			e.target_type, e.target_id, e.meta, e.ip, e.user_agent, e.created_at
		FROM audit.events e
		WHERE `+visible("e")+`
		  AND ($2::text IS NULL OR (`+keys+`) `+op+` (SELECT `+strings.ReplaceAll(keys, "e.", "c.")+` FROM audit.events c WHERE c.id = $2::uuid AND `+visible("c")+`))
		  AND ($3::text IS NULL OR (e.actor_type = 'user' AND e.actor_id = $3))
		  AND ($4::text IS NULL OR e.action LIKE $4)
		  AND ($6::text IS NULL OR e.target_id = $6)
		  AND ($7::timestamptz IS NULL OR e.created_at >= $7)
		  AND ($8::timestamptz IS NULL OR e.created_at < $8)
		  AND ($11::uuid IS NULL OR e.id = $11)
		ORDER BY `+order+`
		LIMIT $5`, orgID, f.before, f.actor, f.action, limit, f.target, f.from, f.to, ids, since, f.id)
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventJSON, error) {
		var e eventJSON
		return e, row.Scan(&e.ID, &e.Action, &e.Actor.Type, &e.Actor.ID, &e.ProjectID,
			&e.TargetType, &e.TargetID, &e.Meta, &e.IP, &e.UserAgent, &e.CreatedAt)
	})
	if err != nil {
		return nil, fmt.Errorf("audit query: %w", err)
	}
	return events, nil
}

// list: GET /api/v1/orgs/{org}/audit?id=&before=<id>&action=<prefix>&actor=<userId>&target=<id>&from=&to=&limit=
// &sort=time|action|ip&order=desc|asc, newest first by default. before is the last ID of the previous page (its
// position in the same order).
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
	f, err := parseFilter(q)
	if err != nil {
		return err
	}
	events, err := m.query(ctx, kernel.OrgFrom(ctx).ID, f, limit+1)
	if err != nil {
		return err
	}
	var next *string
	if len(events) > limit {
		events = events[:limit]
		next = &events[limit-1].ID
	}
	if err := m.enrich(ctx, events); err != nil {
		return fmt.Errorf("audit list: directory: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "next": next})
	return nil
}

// export: GET /api/v1/orgs/{org}/audit/export?format=csv|json&<list filters and order>, newest first by default, at most
// exportLimit events (narrow the time range for more). The export itself is audited.
func (m *Module) export(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	format := q.Get("format")
	if format != "csv" && format != "json" {
		return kernel.Invalid(map[string]string{"format": "must be csv or json"})
	}
	f, err := parseFilter(q)
	if err != nil {
		return err
	}
	events, err := m.query(ctx, kernel.OrgFrom(ctx).ID, f, exportLimit)
	if err != nil {
		return err
	}
	if err := m.enrich(ctx, events); err != nil {
		return fmt.Errorf("audit export: directory: %w", err)
	}
	org := kernel.OrgFrom(ctx)
	m.Record(ctx, kernel.AuditEvent{Action: "audit.log.exported", OrgID: org.ID, TargetType: "org", TargetID: org.ID,
		Meta: map[string]any{"format": format, "count": len(events), "filters": exportFilters(q)}})
	name := fmt.Sprintf("audit-%s-%s.%s", org.Slug, time.Now().UTC().Format("20060102-150405"), format)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if format == "json" {
		kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "truncated": len(events) == exportLimit})
		return nil
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"time", "action", "actor_type", "actor_id", "actor_name", "actor_email", "project_id",
		"target_type", "target_id", "meta", "ip", "user_agent", "id"})
	for _, e := range events {
		_ = cw.Write([]string{e.CreatedAt.UTC().Format(time.RFC3339), e.Action, e.Actor.Type, e.Actor.ID, csvSafe(e.Actor.Name),
			csvSafe(e.Actor.Email), deref(e.ProjectID), e.TargetType, csvSafe(e.TargetID), csvSafe(string(e.Meta)), e.IP,
			csvSafe(e.UserAgent), e.ID})
	}
	cw.Flush()
	return cw.Error()
}

func exportFilters(q url.Values) map[string]string {
	out := map[string]string{}
	for _, k := range []string{"action", "actor", "target", "from", "to"} {
		if v := q.Get(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// csvSafe defuses spreadsheet formulas in user-controlled cells (CSV injection).
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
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
