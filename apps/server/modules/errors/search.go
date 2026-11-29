// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pulseward/pulseward/apps/server/internal/db"
)

// Issue search syntax, as in Sentry and GlitchTip. Terms are separated by spaces; values with
// spaces go in double quotes (browser:"Mobile Safari"); a leading ! negates a key:value term.
//
//	is:unresolved|resolved|ignored    status (overrides the status parameter; is:archived = is:ignored)
//	is:regressed                      unresolved, came back by itself (a regression or a met ignore condition)
//	is:resolved_in_release            resolved in the next or a given release
//	is:archived_forever|archived_until_condition_met|archived_until_escalating   ignored, by condition
//	is:assigned|unassigned            assignment
//	trace:<32 hex>                    has an event of that trace (contexts.trace.trace_id); without
//	                                  is: and status parameter, issues of every status match
//	assigned:me|none|<user id>        assignee
//	level:error                       issue level
//	release:1.2.3                     has an event in that release
//	firstRelease:1.2.3                first seen in that release (new in it)
//	age:-24h                          first seen within the last 24 hours (m, h, d, w)
//	lastSeen:-24h                     last seen within the last 24 hours (m, h, d, w)
//	environment:production            seen in that environment (alias env:)
//	user.id: user.email: user.username: user.ip:   has an event from that user
//	ip:203.0.113.7                    has an event from that client or user IP
//	filename:checkout.js              has an event with a stack frame whose filename or path contains it
//	function:handleSubmit             ... whose function name contains it
//	module:app.billing                ... whose module contains it (all three case-insensitive)
//	<tag>:<value>                     has an event with that tag (browser:Chrome)
//	anything else                     free text: a substring of the title or culprit
//
// Event-level terms (release, user, tags) match when some event of the issue matches.

type term struct {
	key, value string
	neg        bool
}

type search struct {
	trace  bool   // has a trace: term
	status string // "" = not given
	terms  []term // key:value terms other than is:<status>
	text   string // free text, joined with spaces
}

// tokens splits q on spaces outside double quotes. Quotes stay in the tokens.
func tokens(q string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for _, r := range q {
		if (r == ' ' || r == '\t' || r == '\n') && !quoted {
			if b.Len() > 0 {
				out = append(out, b.String())
			}
			b.Reset()
			continue
		}
		if r == '"' {
			quoted = !quoted
		}
		b.WriteRune(r)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

var (
	keyRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
	ageRe = regexp.MustCompile(`^-([1-9][0-9]{0,4})([mhdw])$`)
)

// subStatus maps is: values beyond the statuses to the status they imply (Sentry's substatus names).
var subStatus = map[string]string{
	"archived": "ignored", "regressed": "unresolved", "resolved_in_release": "resolved",
	"archived_forever": "ignored", "archived_until_condition_met": "ignored", "archived_until_escalating": "ignored",
}

var userKeys = map[string]string{"user.id": "id", "user.email": "email", "user.username": "username", "user.ip": "ip_address"}

// parseSearch parses q; the error is a message for the q field.
func parseSearch(q string) (search, string) {
	var s search
	var text []string
	for _, tok := range tokens(q) {
		neg := strings.HasPrefix(tok, "!")
		k, v, ok := strings.Cut(strings.TrimPrefix(tok, "!"), ":")
		v = strings.ReplaceAll(v, `"`, "")
		// Quoted text, a URL or a colon with nothing after it ("Error:") is free text.
		if !ok || !keyRe.MatchString(k) || v == "" || strings.HasPrefix(v, "//") {
			text = append(text, strings.ReplaceAll(tok, `"`, ""))
			continue
		}
		k = strings.ToLower(k)
		switch k {
		case "is":
			st, sub := subStatus[v]
			switch {
			case (slices.Contains(statuses, v) || sub) && !neg:
				if !sub {
					st = v
				}
				if s.status != "" && s.status != st {
					return s, "can only hold one status (is:" + s.status + " and is:" + v + ")"
				}
				s.status = st
				if !sub || v == "archived" {
					continue
				}
			case v == "assigned" || v == "unassigned":
			default:
				return s, "is: must be unresolved, resolved, ignored, regressed, resolved_in_release, archived_forever, " +
					"archived_until_condition_met, archived_until_escalating, assigned or unassigned"
			}
		case "trace":
			if !hex32Re.MatchString(v) {
				return s, "trace: must be a 32 hex character trace ID"
			}
			v = strings.ToLower(v)
			s.trace = true
		case "level":
			if !slices.Contains(levels, v) {
				return s, "level: must be fatal, error, warning, info or debug"
			}
		case "env":
			k = "environment"
		case "age", "lastseen":
			if !ageRe.MatchString(v) {
				return s, map[string]string{"age": "age", "lastseen": "lastSeen"}[k] + ": must be like -24h (m, h, d or w)"
			}
		case "assigned":
			if v != "me" && v != "none" && !uuidExactRe.MatchString(v) {
				return s, "assigned: must be me, none or a user ID"
			}
		}
		s.terms = append(s.terms, term{key: k, value: v, neg: neg})
	}
	s.text = strings.Join(text, " ")
	return s, ""
}

// eventCond is the SQL condition on events e for an event-level term, or "".
func eventCond(a *args, t term) string {
	if f, ok := userKeys[t.key]; ok {
		b, _ := json.Marshal(map[string]string{f: t.value})
		return "e.data->'user' @> " + a.add(string(b)) + "::jsonb"
	}
	switch t.key {
	case "is", "assigned", "level", "environment":
		return ""
	case "trace":
		return "e.data->'contexts'->'trace'->>'trace_id' = " + a.add(t.value) // events_trace_idx
	case "release":
		return "e.release = " + a.add(t.value)
	case "ip":
		p := a.add(t.value)
		return "(e.data->'client'->>'ip' = " + p + " OR e.data->'user'->>'ip_address' = " + p + ")"
	case "filename", "function", "module":
		// ponytail: unindexed walk over the frames of every event in scope, bounded by listTimeout;
		// a frames index (or a stored list of in-app functions) if this gets slow on large projects.
		p := a.add(db.Contains(t.value))
		c := "f->>'" + t.key + "' ILIKE " + p // t.key is one of the three constants
		if t.key == "filename" {
			c += " OR f->>'absPath' ILIKE " + p
		}
		return "EXISTS (SELECT 1 FROM jsonb_array_elements(COALESCE(e.data->'exceptions', '[]') || COALESCE(e.data->'threads', '[]')) x," +
			" jsonb_array_elements(COALESCE(x->'stacktrace'->'frames', '[]')) f WHERE " + c + ")"
	}
	b, _ := json.Marshal([][2]string{{t.key, t.value}})
	return "e.data->'tags' @> " + a.add(string(b)) + "::jsonb"
}

// issueCond is the SQL condition on issues i for an issue-level term, or "". me is the
// signed-in user, for assigned:me.
func issueCond(a *args, t term, me string) string {
	switch t.key {
	case "is":
		switch t.value {
		case "assigned":
			return "i.assignee_id IS NOT NULL"
		case "regressed":
			return "i.auto_reopened"
		case "resolved_in_release":
			return "i.resolution <> ''"
		case "archived_forever":
			return "num_nonnulls(i.ignore_until, i.ignore_events, i.ignore_users, i.ignore_rate) = 0"
		case "archived_until_condition_met":
			return "num_nonnulls(i.ignore_until, i.ignore_events, i.ignore_users) > 0"
		case "archived_until_escalating":
			return "i.ignore_rate IS NOT NULL"
		}
		return "i.assignee_id IS NULL"
	case "assigned":
		switch t.value {
		case "none":
			return "i.assignee_id IS NULL"
		case "me":
			return "i.assignee_id = " + a.add(me) + "::uuid"
		}
		return "i.assignee_id = " + a.add(t.value) + "::uuid"
	case "level":
		return "i.level = " + a.add(t.value)
	case "firstrelease":
		return "i.first_release = " + a.add(t.value)
	case "age", "lastseen":
		m := ageRe.FindStringSubmatch(t.value)
		unit := map[string]string{"m": "minutes", "h": "hours", "d": "days", "w": "weeks"}[m[2]]
		n, _ := strconv.Atoi(m[1])
		col := map[string]string{"age": "i.first_seen", "lastseen": "i.last_seen"}[t.key]
		return col + " >= now() - make_interval(" + unit + " => " + a.add(n) + ")"
	case "environment":
		return "EXISTS (SELECT 1 FROM errors.issue_environments x WHERE x.issue_id = i.id AND x.environment = " + a.add(t.value) + ")"
	}
	return ""
}

// where returns the AND-ed conditions of s's terms for the issue list (event terms become
// subqueries over the events of the projects in projectsArg (a uuid array), restricted to env if set).
func (s search) where(a *args, projectsArg, env, me string) string {
	var sql string
	for _, t := range s.terms {
		c := issueCond(a, t, me)
		if c == "" {
			c = eventCond(a, t)
			if env != "" {
				c += " AND e.environment = " + a.add(env)
			}
			c = "i.id IN (SELECT e.issue_id FROM errors.events e WHERE e.project_id = ANY(" + projectsArg + ") AND " + c + ")"
		}
		if t.neg {
			c = "NOT (" + c + ")"
		}
		sql += " AND " + c
	}
	return sql
}
