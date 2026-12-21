// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Grouping rules per project (errors.grouping_rules): the first rule whose pattern matches an event
// sets its fingerprint, before the SDK's own (as Sentry's fingerprint rules do). Parts are
// literal text or one of the variables of groupingVars; {{ message }} has IDs and numbers replaced
// (normalizeValue), else every event would become an issue. Only new events are grouped by them:
// stored ones stay in their issue. The event's data keeps the SDK's fingerprint.
//
//	GET /grouping          -> {rules: [{attribute, pattern, fingerprint}]}        errors.settings.manage
//	PUT /grouping {rules}  -> {rules}, audit errors.grouping.updated              errors.settings.manage

const (
	maxGroupingRules    = 50
	maxFingerprintParts = 10
)

var (
	groupingAttributes = []string{"message", "type", "transaction"}
	groupingVars       = []string{"default", "message", "type", "transaction"}

	groupingVarRe = regexp.MustCompile(`^\{\{\s*([a-z]+)\s*\}\}$`)
)

// GroupingRule is one rule as the API takes and returns it (types.ts mirrors it).
type GroupingRule struct {
	Attribute   string   `json:"attribute"`
	Pattern     string   `json:"pattern"` // glob, * matches anything, case-insensitive
	Fingerprint []string `json:"fingerprint"`
}

type compiledGrouping struct {
	rules []GroupingRule
	res   []*regexp.Regexp
	at    time.Time
}

// groupingCache is like filterCache.
// ponytail: one entry per project that sent events, bounded by the project count.
var groupingCache = struct {
	sync.Mutex
	m map[string]*compiledGrouping
}{m: map[string]*compiledGrouping{}}

// groupingVar returns the variable a fingerprint part names, "" for literal text.
func groupingVar(part string) string {
	if v := groupingVarRe.FindStringSubmatch(part); v != nil {
		return v[1]
	}
	return ""
}

// components are the grouping components of the first rule n matches, nil if none.
func (g *compiledGrouping) components(n *normalized) []string {
	for i, r := range g.rules {
		var texts []string
		switch r.Attribute {
		case "message":
			texts = messages(&n.Event)
		case "type":
			for _, e := range n.Exceptions {
				texts = append(texts, e.Type)
			}
		case "transaction":
			texts = []string{n.Transaction}
		}
		if !slices.ContainsFunc(texts, g.res[i].MatchString) {
			continue
		}
		var comps []string
		for _, part := range r.Fingerprint {
			switch groupingVar(part) {
			case "default":
				comps = append(comps, defaultComponents(n)...)
			case "message":
				comps = append(comps, "message:"+normalizeValue(strings.Join(messages(&n.Event), "\n")))
			case "type":
				comps = append(comps, "type:"+issueType(n))
			case "transaction":
				comps = append(comps, "transaction:"+n.Transaction)
			default:
				comps = append(comps, "fp:"+part) // as an SDK's fingerprint, so both can name one issue
			}
		}
		return comps
	}
	return nil
}

func (m *Module) loadGrouping(ctx context.Context, projectID string) ([]GroupingRule, error) {
	rules := []GroupingRule{}
	err := m.deps.Pool.QueryRow(ctx, `SELECT rules FROM errors.grouping_rules WHERE project_id = $1`, projectID).Scan(&rules)
	if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load grouping rules: %w", err)
	}
	return rules, nil
}

func (m *Module) projectGrouping(ctx context.Context, projectID string) (*compiledGrouping, error) {
	groupingCache.Lock()
	g := groupingCache.m[projectID]
	groupingCache.Unlock()
	if g != nil && time.Since(g.at) < filterCacheTTL {
		return g, nil
	}
	rules, err := m.loadGrouping(ctx, projectID)
	if err != nil {
		return nil, err
	}
	g = &compiledGrouping{rules: rules, at: time.Now()}
	for _, r := range rules {
		g.res = append(g.res, glob(r.Pattern))
	}
	groupingCache.Lock()
	groupingCache.m[projectID] = g
	groupingCache.Unlock()
	return g, nil
}

func (m *Module) registerGrouping(r *kernel.Router) {
	r.Project("GET", "/grouping", "errors.settings.manage", m.getGrouping)
	r.Project("PUT", "/grouping", "errors.settings.manage", m.putGrouping)
}

func (m *Module) getGrouping(w http.ResponseWriter, r *http.Request) error {
	rules, err := m.loadGrouping(r.Context(), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": rules})
	return nil
}

// cleanGrouping trims the rules and returns field errors keyed rules.<index>.<field>.
func cleanGrouping(in []GroupingRule) ([]GroupingRule, map[string]string) {
	out, bad := []GroupingRule{}, map[string]string{}
	if len(in) > maxGroupingRules {
		bad["rules"] = fmt.Sprintf("at most %d rules", maxGroupingRules)
		return out, bad
	}
	for i, r := range in {
		at := func(field string) string { return fmt.Sprintf("rules.%d.%s", i, field) }
		if !slices.Contains(groupingAttributes, r.Attribute) {
			bad[at("attribute")] = "must be one of " + strings.Join(groupingAttributes, ", ")
		}
		r.Pattern = strings.TrimSpace(r.Pattern)
		switch {
		case r.Pattern == "":
			bad[at("pattern")] = "is required"
		case utf8.RuneCountInString(r.Pattern) > maxFilterPattern:
			bad[at("pattern")] = fmt.Sprintf("must be at most %d characters", maxFilterPattern)
		case strings.ContainsRune(r.Pattern, 0):
			bad[at("pattern")] = "must not contain a null character"
		}
		parts := []string{}
		for _, p := range r.Fingerprint {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
		r.Fingerprint = parts
		switch {
		case len(parts) == 0:
			bad[at("fingerprint")] = "needs at least one part"
		case len(parts) > maxFingerprintParts:
			bad[at("fingerprint")] = fmt.Sprintf("at most %d parts", maxFingerprintParts)
		case slices.ContainsFunc(parts, func(p string) bool { return utf8.RuneCountInString(p) > maxFilterPattern || strings.ContainsRune(p, 0) }):
			bad[at("fingerprint")] = fmt.Sprintf("each part at most %d characters, without null characters", maxFilterPattern)
		case slices.ContainsFunc(parts, func(p string) bool {
			return strings.HasPrefix(p, "{{") && !slices.Contains(groupingVars, groupingVar(p))
		}):
			bad[at("fingerprint")] = "unknown variable, use {{ " + strings.Join(groupingVars, " }}, {{ ") + " }}"
		}
		out = append(out, r)
	}
	return out, bad
}

func (m *Module) putGrouping(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Rules []GroupingRule `json:"rules"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	rules, bad := cleanGrouping(in.Rules)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.grouping_rules (project_id, rules) VALUES ($1, $2)
		ON CONFLICT (project_id) DO UPDATE SET rules = $2, updated_at = now()`, p.ID, rules); err != nil {
		return fmt.Errorf("save grouping rules: %w", err)
	}
	groupingCache.Lock()
	delete(groupingCache.m, p.ID)
	groupingCache.Unlock()
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.grouping.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"rules": rules}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": rules})
	return nil
}
