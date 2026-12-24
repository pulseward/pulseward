// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Silences (web: the Silences section of core/settings/notifications.tsx). Notify applies them
// (notify.go); this is their API:
//
//	GET    /notify/silences             -> {silences: Silence[]}  active and upcoming, then the 20 last ended  notify.channels.view
//	POST   /notify/silences  Input      -> 201 {silence}          notify.silences.manage, audit notify.silence.created
//	POST   /notify/silences/{id}/end    -> {silence}              manage, active ones only (409), audit notify.silence.ended
//	DELETE /notify/silences/{id}        -> 204                    manage, upcoming ones only (409), audit notify.silence.deleted
//
// Input is {name?, startsAt?, endsAt, sources?, projectIds?}: startsAt defaults to now (earlier
// values count as now), endsAt is at most 30 days ahead; sources are product module IDs and
// projectIds the org's projects, empty = all. Listing needs only notify.channels.view (every member):
// whoever wonders why an alert stayed quiet can see that a silence is on.
const (
	maxSilence         = 30 * 24 * time.Hour
	endedSilencesShown = 20
	maxSilenceProjects = 100
)

type silenceJSON struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	StartsAt   time.Time      `json:"startsAt"`
	EndsAt     time.Time      `json:"endsAt"`
	Sources    []string       `json:"sources"`    // empty = every product
	ProjectIDs []string       `json:"projectIds"` // empty = the whole org
	State      string         `json:"state"`      // active | upcoming | ended
	CreatedBy  *kernel.Person `json:"createdBy"`  // null when the user was deleted
	CreatedAt  time.Time      `json:"createdAt"`
	EndedAt    *time.Time     `json:"endedAt"` // set when ended early
	EndedBy    *kernel.Person `json:"endedBy"`
}

const silenceCols = `id::text, name, starts_at, ends_at, sources, project_ids::text[],
	CASE WHEN ended_at IS NOT NULL OR ends_at <= now() THEN 'ended' WHEN starts_at > now() THEN 'upcoming' ELSE 'active' END,
	created_by::text, created_at, ended_at, ended_by::text`

func scanSilence(row pgx.CollectableRow) (silenceJSON, error) {
	var s silenceJSON
	var by, endedBy *string
	err := row.Scan(&s.ID, &s.Name, &s.StartsAt, &s.EndsAt, &s.Sources, &s.ProjectIDs, &s.State, &by, &s.CreatedAt, &s.EndedAt, &endedBy)
	if by != nil {
		s.CreatedBy = &kernel.Person{ID: *by}
	}
	if endedBy != nil {
		s.EndedBy = &kernel.Person{ID: *endedBy}
	}
	return s, err
}

// people fills in the names of who created and ended the silences.
func (m *Module) people(ctx context.Context, list []silenceJSON) error {
	if m.dir == nil {
		return nil
	}
	var ids []string
	for _, s := range list {
		for _, p := range []*kernel.Person{s.CreatedBy, s.EndedBy} {
			if p != nil {
				ids = append(ids, p.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	users, err := m.dir.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("load users: %w", err)
	}
	var members map[string]time.Time
	if m.orgs != nil {
		if members, err = m.orgs.MembersSince(ctx, kernel.OrgFrom(ctx).ID); err != nil {
			return fmt.Errorf("load members: %w", err)
		}
	}
	for i := range list {
		for _, p := range []*kernel.Person{list[i].CreatedBy, list[i].EndedBy} {
			if p == nil {
				continue
			}
			if _, ok := members[p.ID]; !ok {
				p.Former = true
			} else {
				u := users[p.ID]
				p.Name, p.AvatarURL = cmp.Or(u.Name, "Unnamed member"), u.AvatarURL
			}
		}
	}
	return nil
}

func (m *Module) listSilences(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, _ := m.deps.Pool.Query(ctx, `(SELECT `+silenceCols+` FROM notify.silences WHERE org_id = $1 AND ended_at IS NULL AND ends_at > now() ORDER BY starts_at, id)
		UNION ALL (SELECT `+silenceCols+` FROM notify.silences WHERE org_id = $1 AND (ended_at IS NOT NULL OR ends_at <= now())
			ORDER BY coalesce(ended_at, ends_at) DESC, id DESC LIMIT $2)`, kernel.OrgFrom(ctx).ID, endedSilencesShown)
	list, err := pgx.CollectRows(rows, scanSilence)
	if err != nil {
		return fmt.Errorf("list silences: %w", err)
	}
	if err := m.people(ctx, list); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"silences": list})
	return nil
}

var errSilenceNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Silence not found.")

func (m *Module) loadSilence(ctx context.Context, id string) (silenceJSON, error) {
	if !uuidRe.MatchString(id) {
		return silenceJSON{}, errSilenceNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+silenceCols+` FROM notify.silences WHERE org_id = $1 AND id = $2`, kernel.OrgFrom(ctx).ID, id)
	s, err := pgx.CollectExactlyOneRow(rows, scanSilence)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, errSilenceNotFound
	}
	if err != nil {
		return s, fmt.Errorf("load silence: %w", err)
	}
	return s, m.people(ctx, []silenceJSON{s})
}

type silenceInput struct {
	Name       string     `json:"name"`
	StartsAt   *time.Time `json:"startsAt"`
	EndsAt     *time.Time `json:"endsAt"`
	Sources    []string   `json:"sources"`
	ProjectIDs []string   `json:"projectIds"`
}

// silenceMeta is the audit meta of a silence.
func silenceMeta(s *silenceJSON) map[string]any {
	return map[string]any{"name": s.Name, "startsAt": s.StartsAt, "endsAt": s.EndsAt, "sources": s.Sources, "projects": len(s.ProjectIDs)}
}

func (m *Module) createSilence(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	var in silenceInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(in.Name) > 100 {
		bad["name"] = "must be at most 100 characters"
	}
	now := time.Now()
	start := now
	if in.StartsAt != nil && in.StartsAt.After(now) {
		start = *in.StartsAt
	}
	switch {
	case in.EndsAt == nil:
		bad["endsAt"] = "is required"
	case !in.EndsAt.After(start):
		bad["endsAt"] = "must be after the start"
	case in.EndsAt.Sub(now) > maxSilence:
		bad["endsAt"] = "must be at most 30 days ahead"
	}
	sources := append([]string{}, slices.Compact(slices.Sorted(slices.Values(in.Sources)))...) // never NULL
	for _, s := range sources {
		if !slices.Contains(m.products, s) {
			bad["sources"] = fmt.Sprintf("%q is not a product (%s)", cut(s, 40), strings.Join(m.products, ", "))
			break
		}
	}
	projects := append([]string{}, slices.Compact(slices.Sorted(slices.Values(in.ProjectIDs)))...)
	if len(projects) > maxSilenceProjects {
		bad["projectIds"] = fmt.Sprintf("at most %d projects", maxSilenceProjects)
	} else if len(projects) > 0 {
		if m.orgs == nil {
			return errors.New("silences: org lookup not wired")
		}
		_, own, err := m.orgs.OrgByID(ctx, org.ID)
		if err != nil {
			return fmt.Errorf("load projects: %w", err)
		}
		for _, id := range projects {
			if !slices.ContainsFunc(own, func(p kernel.Project) bool { return p.ID == id }) {
				bad["projectIds"] = "contains a project that is not in this organization"
				break
			}
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO notify.silences (org_id, name, starts_at, ends_at, sources, project_ids, created_by)
		VALUES ($1, $2, $3, $4, $5, $6::uuid[], NULLIF($7, '')::uuid) RETURNING id::text`,
		org.ID, in.Name, start, *in.EndsAt, sources, projects, pr.UserID).Scan(&id); err != nil {
		return fmt.Errorf("create silence: %w", err)
	}
	s, err := m.loadSilence(ctx, id)
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "notify.silence.created", OrgID: org.ID, TargetType: "notification_silence", TargetID: id, Meta: silenceMeta(&s)})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"silence": s})
	return nil
}

// endSilence ends an active silence now; deleteSilence removes an upcoming one (nothing was
// silenced by it yet). The state checks repeat in the statements, so a silence that started or
// ended meanwhile answers 409.
func (m *Module) endSilence(w http.ResponseWriter, r *http.Request) error {
	return m.changeSilence(w, r, "active", "notify.silence.ended",
		`UPDATE notify.silences SET ended_at = now(), ended_by = NULLIF($3, '')::uuid
		WHERE org_id = $1 AND id = $2 AND ended_at IS NULL AND starts_at <= now() AND ends_at > now()`)
}

func (m *Module) deleteSilence(w http.ResponseWriter, r *http.Request) error {
	return m.changeSilence(w, r, "upcoming", "notify.silence.deleted",
		`DELETE FROM notify.silences WHERE org_id = $1 AND id = $2 AND ended_at IS NULL AND starts_at > now()`)
}

func (m *Module) changeSilence(w http.ResponseWriter, r *http.Request, state, action, sql string) error {
	ctx := r.Context()
	s, err := m.loadSilence(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	conflict := kernel.Errorf(http.StatusConflict, "silence_"+s.State, "This silence is %s: only %s silences can be %s.", s.State, state,
		map[string]string{"active": "ended", "upcoming": "deleted"}[state])
	if s.State != state {
		return conflict
	}
	org := kernel.OrgFrom(ctx)
	args := []any{org.ID, s.ID}
	if state == "active" { // ended_by
		pr, _ := kernel.PrincipalFrom(ctx)
		args = append(args, pr.UserID)
	}
	tag, err := m.deps.Pool.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("change silence: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return conflict
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: org.ID, TargetType: "notification_silence", TargetID: s.ID, Meta: silenceMeta(&s)})
	if state == "upcoming" {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	if s, err = m.loadSilence(ctx, s.ID); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"silence": s})
	return nil
}
