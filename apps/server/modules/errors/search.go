package errors

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Issue search syntax, as in Sentry and GlitchTip. Terms are separated by spaces; values with
// spaces go in double quotes (browser:"Mobile Safari"); a leading ! negates a key:value term.
//
//	is:unresolved|resolved|ignored    status (overrides the status parameter)
//	is:assigned|unassigned            assignment
//	assigned:me|none|<user id>        assignee
//	level:error                       issue level
//	release:1.2.3                     has an event in that release
//	firstRelease:1.2.3                first seen in that release (new in it)
//	age:-24h                          first seen within the last 24 hours (m, h, d, w)
//	environment:production            seen in that environment (alias env:)
//	user.id: user.email: user.username: user.ip:   has an event from that user
//	ip:203.0.113.7                    has an event from that client or user IP
//	<tag>:<value>                     has an event with that tag (browser:Chrome)
//	anything else                     free text: a substring of the title or culprit
//
// Event-level terms (release, user, tags) match when some event of the issue matches.

type term struct {
	key, value string
	neg        bool
}

type search struct {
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
			switch {
			case slices.Contains(statuses, v) && !neg:
				if s.status != "" && s.status != v {
					return s, "can only hold one status (is:" + s.status + " and is:" + v + ")"
				}
				s.status = v
				continue
			case v == "assigned" || v == "unassigned":
			default:
				return s, "is: must be unresolved, resolved, ignored, assigned or unassigned"
			}
		case "level":
			if !slices.Contains(levels, v) {
				return s, "level: must be fatal, error, warning, info or debug"
			}
		case "env":
			k = "environment"
		case "age":
			if !ageRe.MatchString(v) {
				return s, "age: must be like -24h (m, h, d or w)"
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
	case "release":
		return "e.release = " + a.add(t.value)
	case "ip":
		p := a.add(t.value)
		return "(e.data->'client'->>'ip' = " + p + " OR e.data->'user'->>'ip_address' = " + p + ")"
	}
	b, _ := json.Marshal([][2]string{{t.key, t.value}})
	return "e.data->'tags' @> " + a.add(string(b)) + "::jsonb"
}

// issueCond is the SQL condition on issues i for an issue-level term, or "". me is the
// signed-in user, for assigned:me.
func issueCond(a *args, t term, me string) string {
	switch t.key {
	case "is":
		if t.value == "assigned" {
			return "i.assignee_id IS NOT NULL"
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
	case "age":
		m := ageRe.FindStringSubmatch(t.value)
		unit := map[string]string{"m": "minutes", "h": "hours", "d": "days", "w": "weeks"}[m[2]]
		n, _ := strconv.Atoi(m[1])
		return "i.first_seen >= now() - make_interval(" + unit + " => " + a.add(n) + ")"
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
