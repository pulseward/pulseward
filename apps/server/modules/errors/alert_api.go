// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// registerAlertAPI mounts the alert rule API (OrgWide, errors.settings.manage; web: alerts.tsx).
//
//	GET    /alerts/rules[?project=]        -> {rules: AlertRule[]} (rules covering that project)
//	POST   /alerts/rules  RuleInput        -> 201 {rule}                audit errors.alert_rule.created
//	PUT    /alerts/rules/{id} RuleInput    -> {rule}                    audit errors.alert_rule.updated
//	DELETE /alerts/rules/{id}              -> 204                       audit errors.alert_rule.deleted
//	POST   /alerts/rules/{id}/mute {minutes} -> {rule} (0 unmutes)      audit errors.alert_rule.muted / unmuted
//	POST   /alerts/dry-run RuleInput       -> {since, results: DryRunResult[]} (last 24 h, nothing is sent)
//
// Visibility: users holding the permission org-wide (role or org grant) see and edit every rule;
// others only rules whose project filter lists projects they manage. A rule without a project
// filter covers every project, so only the former may create one.
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "errors.settings.manage"
	r.OrgWide("GET", "/alerts/rules", perm, m.listRules)
	r.OrgWide("POST", "/alerts/rules", perm, m.saveRule)
	r.OrgWide("PUT", "/alerts/rules/{id}", perm, m.saveRule)
	r.OrgWide("DELETE", "/alerts/rules/{id}", perm, m.deleteRule)
	r.OrgWide("POST", "/alerts/rules/{id}/mute", perm, m.muteRule)
	r.OrgWide("POST", "/alerts/dry-run", perm, m.dryRunRule)
}

type ruleInput struct {
	Name                 string       `json:"name"`
	Enabled              bool         `json:"enabled"`
	Projects             []string     `json:"projects"` // slugs; empty = every project
	Triggers             []trigger    `json:"triggers"`
	Filters              alertFilters `json:"filters"`
	Channels             []string     `json:"channels"`
	AssignTo             *string      `json:"assignTo"`
	CooldownMinutes      int          `json:"cooldownMinutes"`      // rule: at most once per N minutes, 0 = no limit
	IssueCooldownMinutes int          `json:"issueCooldownMinutes"` // at most once per issue per N minutes, 0 = default (30)
}

type ruleJSON struct {
	ID                   string       `json:"id"`
	Name                 string       `json:"name"`
	Enabled              bool         `json:"enabled"`
	Projects             []string     `json:"projects"`
	Triggers             []trigger    `json:"triggers"`
	Filters              alertFilters `json:"filters"`
	Channels             []string     `json:"channels"`
	AssignTo             *string      `json:"assignTo"`
	CooldownMinutes      int          `json:"cooldownMinutes"`
	IssueCooldownMinutes int          `json:"issueCooldownMinutes"`
	MutedUntil           *time.Time   `json:"mutedUntil"`
	LastFiredAt          *time.Time   `json:"lastFiredAt"`
	LegacyTargets        int          `json:"legacyTargets"` // old webhooks that could not be moved into channels
	CreatedAt            time.Time    `json:"createdAt"`
	UpdatedAt            time.Time    `json:"updatedAt"`
}

// alertScope is who may see which rules (see registerAlertAPI).
type alertScope struct {
	all     bool
	byID    map[string]kernel.Project // projects the user manages alerts for
	bySlug  map[string]kernel.Project
	ordered []kernel.Project
}

func (m *Module) alertScope(ctx context.Context) (*alertScope, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	org := kernel.OrgFrom(ctx)
	const perm = "errors.settings.manage"
	all, err := m.tenancy.Can(ctx, pr, perm, org, nil)
	if err != nil {
		return nil, fmt.Errorf("alert scope: %w", err)
	}
	ps, err := m.tenancy.ProjectsWith(ctx, pr, perm, org)
	if err != nil {
		return nil, fmt.Errorf("alert scope: %w", err)
	}
	s := &alertScope{all: all, byID: map[string]kernel.Project{}, bySlug: map[string]kernel.Project{}, ordered: ps}
	for _, p := range ps {
		s.byID[p.ID], s.bySlug[p.Slug] = p, p
	}
	return s, nil
}

func (s *alertScope) visible(r *alertRule) bool {
	if s.all {
		return true
	}
	if len(r.ProjectIDs) == 0 {
		return false
	}
	for _, id := range r.ProjectIDs {
		if _, ok := s.byID[id]; !ok {
			return false
		}
	}
	return true
}

func (s *alertScope) json(r *alertRule) ruleJSON {
	out := ruleJSON{ID: r.ID, Name: r.Name, Enabled: r.Enabled, Projects: []string{}, Triggers: r.Triggers, Filters: r.Filters,
		Channels: r.ChannelIDs, AssignTo: r.AssignTo, CooldownMinutes: r.RuleCooldown, IssueCooldownMinutes: r.IssueCooldown,
		MutedUntil: r.MutedUntil, LastFiredAt: r.LastFiredAt, LegacyTargets: r.Legacy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	for _, id := range r.ProjectIDs {
		if p, ok := s.byID[id]; ok { // deleted projects drop out
			out.Projects = append(out.Projects, p.Slug)
		}
	}
	if out.Filters.Tags == nil {
		out.Filters.Tags = []tagFilter{}
	}
	return out
}

var errRuleNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")

// loadRule returns the org's rule {id} if the scope may see it, or errRuleNotFound.
func (m *Module) loadRule(ctx context.Context, s *alertScope, id string) (alertRule, error) {
	if !uuidExactRe.MatchString(id) {
		return alertRule{}, errRuleNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE org_id = $1 AND id = $2`, kernel.OrgFrom(ctx).ID, id)
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if stderrors.Is(err, pgx.ErrNoRows) || err == nil && !s.visible(&r) {
		return alertRule{}, errRuleNotFound
	}
	if err != nil {
		return alertRule{}, fmt.Errorf("load rule: %w", err)
	}
	return r, nil
}

func (m *Module) listRules(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := m.alertScope(ctx)
	if err != nil {
		return err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE org_id = $1 ORDER BY lower(name), id`, kernel.OrgFrom(ctx).ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	filtered := r.URL.Query().Has("project")
	in := kernel.ProjectIDs(ctx)
	out := []ruleJSON{}
	for i := range rules {
		x := &rules[i]
		if !s.visible(x) {
			continue
		}
		if filtered && len(x.ProjectIDs) > 0 && !slices.ContainsFunc(x.ProjectIDs, func(id string) bool { return slices.Contains(in, id) }) {
			continue
		}
		out = append(out, s.json(x))
	}
	// issueHourlyCap: per-issue triggers count stored events, so the form warns about counts above it.
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out, "issueHourlyCap": issueHourlyCap.Get()})
	return nil
}

const (
	maxTriggers = 10
	maxChannels = 10
	maxTags     = 10
	defCooldown = 30
)

var triggerTypes = triggerOrder

// validateRule checks in, resolves its projects and fills bad with per-field messages.
func (m *Module) validateRule(ctx context.Context, s *alertScope, in *ruleInput, bad map[string]string, channels bool) (alertRule, error) {
	r := alertRule{Name: strings.TrimSpace(in.Name), Enabled: in.Enabled, Triggers: in.Triggers, Filters: in.Filters,
		ChannelIDs: in.Channels, AssignTo: in.AssignTo, RuleCooldown: in.CooldownMinutes, IssueCooldown: in.IssueCooldownMinutes, ProjectIDs: []string{}}
	if r.Name == "" {
		bad["name"] = "is required"
	} else if utf8.RuneCountInString(r.Name) > 100 {
		bad["name"] = "must be at most 100 characters"
	}
	for _, slug := range in.Projects {
		p, ok := s.bySlug[slug]
		if !ok {
			bad["projects"] = "includes a project you cannot manage alerts for: " + slug
			continue
		}
		if !slices.Contains(r.ProjectIDs, p.ID) {
			r.ProjectIDs = append(r.ProjectIDs, p.ID)
		}
	}
	if len(in.Projects) == 0 && !s.all {
		bad["projects"] = "choose projects: you manage alerts only for some projects"
	}

	if len(r.Triggers) == 0 {
		bad["triggers"] = "choose at least one trigger"
	} else if len(r.Triggers) > maxTriggers {
		bad["triggers"] = fmt.Sprintf("at most %d triggers", maxTriggers)
	}
	between := func(f string, v, lo, hi int) {
		if v < lo || v > hi {
			bad[f] = fmt.Sprintf("must be between %d and %d", lo, hi)
		}
	}
	seen := map[string]bool{}
	for i := range r.Triggers {
		t := &r.Triggers[i]
		f := "triggers." + strconv.Itoa(i) + "."
		if !slices.Contains(triggerTypes, t.Type) {
			bad[f+"type"] = "is not a trigger type"
			continue
		}
		if seen[t.Type] {
			bad[f+"type"] = "is used twice"
		}
		seen[t.Type] = true
		c, mi, fa, h := t.Count, t.Minutes, t.Factor, t.Hours
		*t = trigger{Type: t.Type} // keep only the fields the type uses
		switch t.Type {
		case trigEscalating, trigFrequency, trigUsers, trigVolume:
			between(f+"count", c, 1, maxCount)
			between(f+"minutes", mi, 1, 1440)
			t.Count, t.Minutes = c, mi
		case trigSpike:
			between(f+"count", c, 1, maxCount)
			between(f+"minutes", mi, 5, 1440)
			if fa < 1.1 || fa > 100 {
				bad[f+"factor"] = "must be between 1.1 and 100"
			}
			t.Count, t.Minutes, t.Factor = c, mi, fa
		case trigReminder:
			between(f+"hours", h, 1, 720)
			t.Hours = h
		}
	}

	if seen[trigFeedback] {
		if len(r.Triggers) > 1 {
			bad["triggers"] = "user feedback cannot be combined with other triggers: create a separate rule for it"
		}
		if f := in.Filters; f.Environment != "" || f.MinLevel != "" || f.Release != "" || len(f.Tags) > 0 || f.Contains != "" || f.IssueType != "" || f.Assigned != "" {
			bad["filters"] = "filters do not apply to user feedback: clear them"
		}
		if in.AssignTo != nil && *in.AssignTo != "" {
			bad["assignTo"] = "applies to issue triggers only"
		}
	}

	fl := &r.Filters
	fl.Environment, fl.Release, fl.Contains, fl.IssueType = strings.TrimSpace(fl.Environment), strings.TrimSpace(fl.Release),
		strings.TrimSpace(fl.Contains), strings.TrimSpace(fl.IssueType)
	for name, v := range map[string]string{"environment": fl.Environment, "release": fl.Release, "contains": fl.Contains, "issueType": fl.IssueType} {
		if len(v) > 200 {
			bad["filters."+name] = "must be at most 200 characters"
		}
	}
	if fl.MinLevel != "" && !slices.Contains(levels, fl.MinLevel) {
		bad["filters.minLevel"] = "must be fatal, error, warning, info or debug"
	}
	if fl.Assigned != "" && fl.Assigned != "assigned" && fl.Assigned != "unassigned" {
		bad["filters.assigned"] = "must be assigned or unassigned"
	}
	if len(fl.Tags) > maxTags {
		bad["filters.tags"] = fmt.Sprintf("at most %d tags", maxTags)
	}
	for i := range fl.Tags {
		t := &fl.Tags[i]
		t.Key, t.Value = strings.TrimSpace(t.Key), strings.TrimSpace(t.Value)
		if t.Key == "" || len(t.Key) > 200 {
			bad["filters.tags."+strconv.Itoa(i)+".key"] = "is required (at most 200 characters)"
		}
		if len(t.Value) > 200 {
			bad["filters.tags."+strconv.Itoa(i)+".value"] = "must be at most 200 characters"
		}
	}
	if fl.Tags == nil {
		fl.Tags = []tagFilter{}
	}

	if r.IssueCooldown == 0 {
		r.IssueCooldown = defCooldown
	}
	between("issueCooldownMinutes", r.IssueCooldown, 1, 10080)
	between("cooldownMinutes", r.RuleCooldown, 0, 10080)

	if !channels {
		return r, nil
	}
	if len(r.ChannelIDs) == 0 {
		bad["channels"] = "choose at least one notification channel"
	} else if len(r.ChannelIDs) > maxChannels {
		bad["channels"] = fmt.Sprintf("at most %d channels", maxChannels)
	} else {
		r.ChannelIDs = slices.Compact(slices.Sorted(slices.Values(r.ChannelIDs)))
		unknown, err := m.deps.Notify.ValidChannels(ctx, kernel.OrgFrom(ctx), r.ChannelIDs)
		if err != nil {
			return r, err
		}
		if len(unknown) > 0 {
			bad["channels"] = "includes channels that do not exist (deleted?)"
		}
	}
	if a := r.AssignTo; a != nil && *a == "" {
		r.AssignTo = nil
	} else if a != nil {
		ok := true
		ps := r.ProjectIDs
		if len(ps) == 0 {
			ps = ids(s.ordered)
		}
		for _, id := range ps {
			if see, err := m.canSee(ctx, s.byID[id], *a); err != nil {
				return r, err
			} else if !see {
				ok = false
			}
		}
		if !ok {
			bad["assignTo"] = "must be a member who can see the rule's projects"
		}
	}
	return r, nil
}

// saveRule creates a rule (POST) or replaces rule {id} (PUT).
func (m *Module) saveRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := m.alertScope(ctx)
	if err != nil {
		return err
	}
	var cur alertRule
	if id := r.PathValue("id"); id != "" {
		if cur, err = m.loadRule(ctx, s, id); err != nil {
			return err
		}
	}
	var in ruleInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	rule, err := m.validateRule(ctx, s, &in, bad, true)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	org := kernel.OrgFrom(ctx)
	var rows pgx.Rows
	args := []any{org.ID, rule.Name, rule.Enabled, rule.ProjectIDs, rule.Triggers, rule.Filters, rule.ChannelIDs, rule.AssignTo,
		rule.IssueCooldown, rule.RuleCooldown}
	action, status := "errors.alert_rule.created", http.StatusCreated
	if cur.ID == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO errors.alert_rules (org_id, name, enabled, project_ids, triggers, filters, channel_ids,
			assign_to, cooldown_minutes, rule_cooldown_minutes) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+ruleCols, args...)
	} else {
		action, status = "errors.alert_rule.updated", http.StatusOK
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE errors.alert_rules SET name = $2, enabled = $3, project_ids = $4, triggers = $5, filters = $6,
			channel_ids = $7, assign_to = $8, cooldown_minutes = $9, rule_cooldown_minutes = $10, updated_at = now()
			WHERE org_id = $1 AND id = $11 RETURNING `+ruleCols, append(args, cur.ID)...)
	}
	saved, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errRuleNotFound // deleted meanwhile
	}
	if err != nil {
		return fmt.Errorf("save rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: org.ID, TargetType: "alert_rule", TargetID: saved.ID, Meta: ruleMeta(s, &saved)})
	kernel.WriteJSON(w, status, map[string]any{"rule": s.json(&saved)})
	return nil
}

// ruleMeta is the audit meta of a rule: names, types and IDs only (channel secrets live in core/notify).
func ruleMeta(s *alertScope, r *alertRule) map[string]any {
	types := make([]string, len(r.Triggers))
	for i, t := range r.Triggers {
		types[i] = t.Type
	}
	j := s.json(r)
	return map[string]any{"name": r.Name, "enabled": r.Enabled, "projects": j.Projects, "triggers": types, "channels": r.ChannelIDs}
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := m.alertScope(ctx)
	if err != nil {
		return err
	}
	rule, err := m.loadRule(ctx, s, r.PathValue("id"))
	if err != nil {
		return err
	}
	org := kernel.OrgFrom(ctx)
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM errors.alert_rules WHERE org_id = $1 AND id = $2`, org.ID, rule.ID)
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRuleNotFound
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.alert_rule.deleted", OrgID: org.ID, TargetType: "alert_rule", TargetID: rule.ID,
		Meta: ruleMeta(s, &rule)})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// muteRule snoozes a rule for minutes (at most 30 days); 0 unmutes.
func (m *Module) muteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := m.alertScope(ctx)
	if err != nil {
		return err
	}
	rule, err := m.loadRule(ctx, s, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in struct {
		Minutes int `json:"minutes"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Minutes < 0 || in.Minutes > 30*24*60 {
		return kernel.Invalid(map[string]string{"minutes": "must be between 0 and 43200"})
	}
	var until *time.Time
	action := "errors.alert_rule.unmuted"
	if in.Minutes > 0 {
		t := time.Now().Add(time.Duration(in.Minutes) * time.Minute)
		until, action = &t, "errors.alert_rule.muted"
	}
	org := kernel.OrgFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE errors.alert_rules SET muted_until = $3 WHERE org_id = $1 AND id = $2 RETURNING `+ruleCols, org.ID, rule.ID, until)
	saved, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errRuleNotFound
	}
	if err != nil {
		return fmt.Errorf("mute rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: org.ID, TargetType: "alert_rule", TargetID: rule.ID,
		Meta: map[string]any{"name": rule.Name, "minutes": in.Minutes}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rule": s.json(&saved)})
	return nil
}

// dryRunRule estimates how often an (unsaved) rule would have fired in the last 24 hours.
func (m *Module) dryRunRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := m.alertScope(ctx)
	if err != nil {
		return err
	}
	var in ruleInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = "dry run" // a name is not needed to simulate
	rule, err := m.validateRule(ctx, s, &in, bad, false)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	projs := rule.ProjectIDs
	if len(projs) == 0 {
		projs = ids(s.ordered)
	}
	results, err := m.dryRun(ctx, &rule, projs)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"since": time.Now().Add(-24 * time.Hour).UTC(), "results": results})
	return nil
}
