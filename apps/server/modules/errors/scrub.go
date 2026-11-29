// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"net/url"
	"regexp"
	"strings"
)

// Server-side scrubbing with Sentry's default rules, applied before anything is stored. The user
// context is deliberately left alone: SDKs send it on purpose and it identifies affected users.

var (
	sensitiveHeaders = map[string]bool{
		"cookie": true, "set-cookie": true, "authorization": true, "proxy-authorization": true,
		"x-api-key": true, "x-auth-token": true,
	}
	sensitiveKey = regexp.MustCompile(`(?i)password|passwd|secret|token|api_key|apikey|auth|credentials|card|cvv|ssn`)
	// Values that are credentials whatever their key: bearer tokens, Pulseward keys, JWTs.
	credentialRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+|\bpwk_[A-Za-z0-9]{32}\b|\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
)

func scrub(ev *Event) {
	if r := ev.Request; r != nil {
		for i, h := range r.Headers {
			if sensitiveHeaders[strings.ToLower(h[0])] || sensitiveKey.MatchString(h[0]) {
				r.Headers[i][1] = filtered
			} else {
				r.Headers[i][1] = scrubString(h[1])
			}
		}
		r.QueryString = scrubQuery(r.QueryString)
		r.URL = scrubURL(r.URL)
		r.Data = scrubValue(r.Data)
	}
	for i, t := range ev.Tags {
		if sensitiveKey.MatchString(t[0]) {
			ev.Tags[i][1] = filtered
		} else {
			ev.Tags[i][1] = scrubString(t[1])
		}
	}
	scrubMap(ev.Extra)
	scrubMap(ev.Contexts)
	for i := range ev.Breadcrumbs {
		scrubMap(ev.Breadcrumbs[i].Data)
	}
	eachFrame(ev, func(f *Frame) { scrubMap(f.Vars) })
}

// scrubMap replaces, in place and recursively, the value of every key that looks sensitive.
func scrubMap(m map[string]any) {
	for k, v := range m {
		if sensitiveKey.MatchString(k) {
			m[k] = filtered
		} else {
			m[k] = scrubValue(v)
		}
	}
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return scrubString(x)
	case map[string]any:
		scrubMap(x)
	case []any:
		for i := range x {
			x[i] = scrubValue(x[i])
		}
	}
	return v
}

func scrubString(s string) string { return credentialRe.ReplaceAllString(s, filtered) }

// scrubQuery filters sensitive parameters of a query string, keeping its order and encoding.
func scrubQuery(q string) string {
	if q == "" {
		return q
	}
	parts := strings.Split(q, "&")
	for i, p := range parts {
		k, v, hasValue := strings.Cut(p, "=")
		name, err := url.QueryUnescape(k)
		if err != nil {
			name = k
		}
		switch {
		case sensitiveKey.MatchString(name):
			parts[i] = k + "=" + filtered
		case hasValue:
			// Check the decoded value too: "Bearer%20abc" must not slip past credentialRe.
			if dec, err := url.QueryUnescape(v); err == nil && credentialRe.MatchString(dec) {
				parts[i] = k + "=" + filtered
			} else {
				parts[i] = k + "=" + scrubString(v)
			}
		}
	}
	return strings.Join(parts, "&")
}

// scrubURL drops userinfo (user:password@) and scrubs the query and a k=v fragment
// (OAuth implicit flows put tokens there).
func scrubURL(u string) string {
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
			u = scheme + "://" + filtered + "@" + rest[at+1:]
		}
	}
	rest, frag, hasFrag := strings.Cut(u, "#")
	base, q, hasQuery := strings.Cut(rest, "?")
	out := base
	if hasQuery {
		out += "?" + scrubQuery(q)
	}
	if hasFrag {
		if strings.Contains(frag, "=") {
			frag = scrubQuery(frag)
		}
		out += "#" + frag
	}
	return scrubString(out)
}
