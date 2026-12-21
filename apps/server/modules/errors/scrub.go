// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/pulseward/pulseward/apps/server/internal/redact"
)

// Server-side scrubbing with Sentry's default rules plus the project's own (privacy.go), applied
// before anything is stored. The default rules deliberately leave the user context alone: SDKs
// send it on purpose and it identifies affected users.

// scrubber applies the default rules and rules (never nil; its keys are lowercase).
type scrubber struct{ rules *redact.Rules }

func (s scrubber) sensitive(key string) bool {
	return sensitiveKey.MatchString(key) || s.drops(key)
}

func (s scrubber) drops(key string) bool { return s.rules.Drops(strings.ToLower(key)) }

func (s scrubber) text(v string) string {
	return s.rules.Mask(credentialRe.ReplaceAllString(v, filtered))
}

// versionContexts hold version numbers the IP mask would take for addresses (Chrome 120.0.0.0).
var versionContexts = map[string]bool{"browser": true, "os": true, "client_os": true, "runtime": true, "device": true}

var (
	sensitiveHeaders = map[string]bool{
		"cookie": true, "set-cookie": true, "authorization": true, "proxy-authorization": true,
		"x-api-key": true, "x-auth-token": true,
	}
	sensitiveKey = regexp.MustCompile(`(?i)password|passwd|secret|token|api_key|apikey|auth|credentials|card|cvv|ssn`)
	// Values that are credentials whatever their key: bearer tokens, Pulseward keys, JWTs.
	credentialRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+|\bpwk_[A-Za-z0-9]{32}\b|\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
)

func (s scrubber) event(ev *Event) {
	// Only the project's masks: the default rules never touched free text.
	ev.Message, ev.Transaction = s.rules.Mask(ev.Message), s.rules.Mask(ev.Transaction)
	for i := range ev.Exceptions {
		ev.Exceptions[i].Value = s.rules.Mask(ev.Exceptions[i].Value)
	}
	for i := range ev.Fingerprint {
		ev.Fingerprint[i] = s.rules.Mask(ev.Fingerprint[i])
	}
	s.user(ev.User)
	if r := ev.Request; r != nil {
		for i, h := range r.Headers {
			switch name := strings.ToLower(h[0]); {
			case sensitiveHeaders[name] || s.sensitive(name):
				r.Headers[i][1] = filtered
			case name == "user-agent": // versions look like IP addresses; enrich reads it
				r.Headers[i][1] = credentialRe.ReplaceAllString(h[1], filtered)
			default:
				r.Headers[i][1] = s.text(h[1])
			}
		}
		r.QueryString = s.query(r.QueryString)
		r.URL = s.url(r.URL)
		r.Data = s.value(r.Data)
	}
	for i, t := range ev.Tags {
		if s.sensitive(t[0]) {
			ev.Tags[i][1] = filtered
		} else {
			ev.Tags[i][1] = s.text(t[1])
		}
	}
	s.fields(ev.Extra)
	for k, v := range ev.Contexts {
		switch {
		case s.sensitive(k):
			ev.Contexts[k] = filtered
		case versionContexts[k]:
			ev.Contexts[k] = scrubber{s.rules.KeysOnly()}.value(v)
		default:
			ev.Contexts[k] = s.value(v)
		}
	}
	for i := range ev.Breadcrumbs {
		ev.Breadcrumbs[i].Message = s.rules.Mask(ev.Breadcrumbs[i].Message)
		s.fields(ev.Breadcrumbs[i].Data)
	}
	eachFrame(ev, func(f *Frame) { s.fields(f.Vars) })
}

// user applies only the project's rules to the user context, and removes what they match instead
// of replacing it: a placeholder would count every affected user as the same one. ip_address stays
// for enrich, which locates the client and then drops it (hideIP).
func (s scrubber) user(u map[string]any) {
	for k, v := range u {
		if k == "ip_address" {
			continue
		}
		str, isText := v.(string)
		switch {
		case s.drops(k), isText && s.rules.Mask(str) != str:
			delete(u, k)
		case !isText && (s.rules.HasKeys() || s.rules.HasMasks()):
			u[k] = s.value(v)
		}
	}
}

// fields replaces, in place and recursively, the value of every key that looks sensitive.
func (s scrubber) fields(m map[string]any) {
	for k, v := range m {
		if s.sensitive(k) {
			m[k] = filtered
		} else {
			m[k] = s.value(v)
		}
	}
}

func (s scrubber) value(v any) any {
	switch x := v.(type) {
	case string:
		return s.text(x)
	case map[string]any:
		s.fields(x)
	case []any:
		for i := range x {
			x[i] = s.value(x[i])
		}
	}
	return v
}

// query filters sensitive parameters of a query string, keeping its order and encoding.
func (s scrubber) query(q string) string {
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
		case s.sensitive(name):
			parts[i] = k + "=" + filtered
		case hasValue:
			// Check the decoded value too: "Bearer%20abc" and "a%40b.io" must not slip through.
			if dec, err := url.QueryUnescape(v); err == nil && s.text(dec) != dec {
				parts[i] = k + "=" + filtered
			} else {
				parts[i] = k + "=" + s.text(v)
			}
		}
	}
	return strings.Join(parts, "&")
}

// url drops userinfo (user:password@) and scrubs the query and a k=v fragment
// (OAuth implicit flows put tokens there).
func (s scrubber) url(u string) string {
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
	if dec, err := url.PathUnescape(base); err == nil && s.text(dec) != dec {
		base = s.text(dec)
	}
	out := s.text(base)
	if hasQuery {
		out += "?" + s.query(q)
	}
	if hasFrag {
		if strings.Contains(frag, "=") {
			frag = s.query(frag)
		} else {
			frag = s.text(frag)
		}
		out += "#" + frag
	}
	return out
}
