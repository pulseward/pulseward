// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/pulseward/pulseward/apps/server/internal/db"
)

// The log search language (q of /logs, /logs/histogram, /logs/fields and log alert rules):
//
//	timeout                 body contains "timeout" (case-insensitive)
//	"connection reset"      body contains the phrase
//	a b / a AND b           both
//	a OR b                  either (AND binds tighter); ( ) group, at most maxParenDepth deep
//	-a / NOT a              not
//	key=value, key!=value   record or resource attribute equals / differs or is missing
//	key>N key>=N key<N key<=N  numeric comparison (numbers and numeric strings)
//	key:*                   the attribute exists
//	key="a b"               quoted value
//
// A word is an attribute condition when it starts with a key (letters, digits, _ . - / @) and an
// operator; quote it ("id=1") to search the body instead. Free text matches the body only:
// matching attribute values too would scan every row's attributes (no index serves ILIKE on
// jsonb), while body search has the trigram index. Equality uses jsonb containment (@>) and is
// served by the indexes of logs on attributes and resource_id (compact.go).
//
// attr=<condition> (repeatable, also for spans) takes one condition of the same form with any key.

const (
	maxSearchLen   = 1000
	maxSearchTerms = 20
	maxParenDepth  = 5
)

type token struct {
	s      string
	quoted bool // the whole token was a quoted phrase
	unq    int  // length of the leading unquoted part of s (where an operator may stand)
	neg    bool // a leading "-"
	paren  byte // '(' or ')'
}

func tokenize(q string) ([]token, error) {
	var out []token
	for i := 0; i < len(q); {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case c == '(' || c == ')':
			out = append(out, token{paren: c})
			i++
			continue
		case c == '-' && i+1 < len(q) && !strings.ContainsRune(" \t\n\r)", rune(q[i+1])):
			out = append(out, token{neg: true})
			i++
			continue
		}
		var sb strings.Builder
		t := token{unq: -1}
		start := i
		for i < len(q) && !strings.ContainsRune(" \t\n\r()", rune(q[i])) {
			if q[i] != '"' {
				sb.WriteByte(q[i])
				i++
				continue
			}
			if t.unq < 0 {
				t.unq = sb.Len()
			}
			i++
			closed := false
			for i < len(q) {
				if q[i] == '\\' && i+1 < len(q) && (q[i+1] == '"' || q[i+1] == '\\') {
					sb.WriteByte(q[i+1])
					i += 2
					continue
				}
				if q[i] == '"' {
					closed = true
					i++
					break
				}
				sb.WriteByte(q[i])
				i++
			}
			if !closed {
				return nil, errors.New("has an unclosed quote")
			}
		}
		t.s = sb.String()
		if t.unq < 0 {
			t.unq = len(t.s)
		}
		t.quoted = q[start] == '"' && t.unq == 0
		out = append(out, t)
	}
	return out, nil
}

// node is a parsed search: and/or/not with kids, or a text or attribute term.
type node struct {
	kind         string // and | or | not | text | attr
	kids         []*node
	text         string
	key, op, val string
}

type parser struct {
	toks  []token
	i     int
	terms int
	depth int
}

// parseSearch parses q; errors read after "q " (a 422 field message).
func parseSearch(q string) (*node, error) {
	if len(q) > maxSearchLen {
		return nil, fmt.Errorf("must be at most %d characters", maxSearchLen)
	}
	toks, err := tokenize(q)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.i < len(p.toks) {
		return nil, errors.New("has an unmatched )")
	}
	return n, nil
}

func (p *parser) word(w string) bool {
	if p.i < len(p.toks) {
		t := p.toks[p.i]
		return !t.quoted && t.paren == 0 && !t.neg && t.s == w
	}
	return false
}

func (p *parser) or() (*node, error) {
	n, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.word("OR") {
		p.i++
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		n = &node{kind: "or", kids: []*node{n, r}}
	}
	return n, nil
}

func (p *parser) and() (*node, error) {
	var kids []*node
	for p.i < len(p.toks) && p.toks[p.i].paren != ')' && !p.word("OR") {
		if p.word("AND") {
			p.i++
			continue
		}
		n, err := p.unary()
		if err != nil {
			return nil, err
		}
		kids = append(kids, n)
	}
	switch len(kids) {
	case 0:
		return nil, errors.New("is missing a term (before or after OR, or in parentheses)")
	case 1:
		return kids[0], nil
	}
	return &node{kind: "and", kids: kids}, nil
}

func (p *parser) unary() (*node, error) {
	t := p.toks[p.i]
	switch {
	case t.neg || p.word("NOT"):
		p.i++
		if p.i >= len(p.toks) {
			return nil, errors.New("ends with a negation")
		}
		n, err := p.unary()
		if err != nil {
			return nil, err
		}
		return &node{kind: "not", kids: []*node{n}}, nil
	case t.paren == '(':
		if p.depth++; p.depth > maxParenDepth {
			return nil, fmt.Errorf("nests parentheses more than %d deep", maxParenDepth)
		}
		p.i++
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.i >= len(p.toks) || p.toks[p.i].paren != ')' {
			return nil, errors.New("has an unclosed (")
		}
		p.i++
		p.depth--
		return n, nil
	}
	p.i++
	if p.terms++; p.terms > maxSearchTerms {
		return nil, fmt.Errorf("has more than %d terms", maxSearchTerms)
	}
	if !t.quoted {
		if k, op, v, ok := splitCond(t.s, t.unq); ok && searchKeyRe.MatchString(k) {
			return &node{kind: "attr", key: k, op: op, val: v}, nil
		}
	}
	return &node{kind: "text", text: t.s}, nil
}

var searchKeyRe = regexp.MustCompile(`^[A-Za-z_@][A-Za-z0-9_.\-/@]*$`)

// splitCond splits "key<op>value" at the first operator within s[:unq] (=, !=, >, >=, <, <=, or a
// final :*). The key must not be empty.
func splitCond(s string, unq int) (key, op, val string, ok bool) {
	for i := 1; i < unq; i++ {
		switch c := s[i]; {
		case c == '!' && i+1 < len(s) && s[i+1] == '=':
			return s[:i], "!=", s[i+2:], true
		case c == '>' || c == '<':
			if i+1 < len(s) && s[i+1] == '=' {
				return s[:i], s[i : i+2], s[i+2:], true
			}
			return s[:i], s[i : i+1], s[i+1:], true
		case c == '=':
			return s[:i], "=", s[i+1:], true
		case c == ':' && s[i:] == ":*" && i+2 == unq:
			return s[:i], ":*", "", true
		}
	}
	return "", "", "", false
}

// sql renders the node as a condition on alias t; invalid values go to bad[field].
func (n *node) sql(a *args, projects []string, t, field string, bad map[string]string) string {
	switch n.kind {
	case "text":
		return t + ".body ILIKE " + a.add(db.Contains(n.text))
	case "attr":
		return condSQL(a, projects, t, n.key, n.op, n.val, field, bad)
	case "not":
		return "NOT (" + n.kids[0].sql(a, projects, t, field, bad) + ")"
	}
	parts := make([]string, len(n.kids))
	for i, k := range n.kids {
		parts[i] = k.sql(a, projects, t, field, bad)
	}
	return "(" + strings.Join(parts, " "+strings.ToUpper(n.kind)+" ") + ")"
}

// jsonNumberRe with at most maxNumberLen characters stays within what jsonb's numeric takes (1e999999 does not).
var jsonNumberRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

const maxNumberLen = 1000

// numericText is the SQL pattern of attribute texts that cast to float8 without error.
const numericText = `'^-?[0-9]{1,250}(\.[0-9]{1,30})?$'`

// condSQL is one attribute condition on the attributes and the resource of log or span t.
func condSQL(a *args, projects []string, t, key, op, val, field string, bad map[string]string) string {
	switch op {
	case "=", "!=":
		// Containment matches the value as string and, when it reads as one, as number or boolean
		// (attributes keep their JSON type); every arm can use the GIN indexes.
		cands := []any{val}
		if len(val) <= maxNumberLen && jsonNumberRe.MatchString(val) {
			cands = append(cands, json.Number(val))
		}
		if val == "true" || val == "false" {
			cands = append(cands, val == "true")
		}
		var arms, has []string
		for _, c := range cands {
			b, _ := json.Marshal(map[string]any{key: c})
			arms = append(arms, t+".attributes @> "+a.add(string(b))+"::jsonb")
			has = append(has, string(b))
		}
		arms = append(arms, resourceIs(a, t, resourceMatch{projects: projects, has: has}))
		eq := "(" + strings.Join(arms, " OR ") + ")"
		if op == "!=" {
			return "NOT " + eq
		}
		return eq
	case ":*":
		return "(" + t + ".attributes ? " + a.add(key) + " OR " + resourceIs(a, t, resourceMatch{projects: projects, key: key}) + ")"
	}
	f, err := strconv.ParseFloat(val, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		bad[field] = fmt.Sprintf("%s%s needs a number", key, op)
		return "false"
	}
	k := a.add(key)
	attr := t + ".attributes->>" + k
	// Neither true nor false (so not matched by NOT either) without a number in the resource.
	not := map[string]string{">": "<=", ">=": "<", "<": ">=", "<=": ">"}[op]
	return "(CASE WHEN " + attr + " ~ " + numericText + " THEN (" + attr + ")::float8 " + op + " " + a.add(f) +
		" WHEN " + resourceIs(a, t, resourceMatch{projects: projects, key: key, op: op, num: f}) + " THEN true" +
		" WHEN " + resourceIs(a, t, resourceMatch{projects: projects, key: key, op: not, num: f}) + " THEN false END)"
}
