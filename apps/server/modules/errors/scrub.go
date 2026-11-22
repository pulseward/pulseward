package errors

import (
	"regexp"
	"strings"
)

// Server-side scrubbing with Sentry's default rules, applied before anything is stored.

var (
	sensitiveHeaders = map[string]bool{
		"cookie": true, "set-cookie": true, "authorization": true, "proxy-authorization": true,
		"x-api-key": true, "x-auth-token": true,
	}
	sensitiveKey = regexp.MustCompile(`(?i)password|passwd|secret|token|api_key|apikey|auth|credentials|card|cvv|ssn`)
)

func scrub(ev *Event) {
	if r := ev.Request; r != nil {
		for i, h := range r.Headers {
			if sensitiveHeaders[strings.ToLower(h[0])] {
				r.Headers[i][1] = filtered
			}
		}
		r.Data = scrubValue(r.Data)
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
	case map[string]any:
		scrubMap(x)
	case []any:
		for i := range x {
			x[i] = scrubValue(x[i])
		}
	}
	return v
}
