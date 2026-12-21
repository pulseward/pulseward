// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Content Security Policy violation reports, as GlitchTip and Sentry take them. Point the policy at
//
//	report-uri https://host/ingest/errors/api/<id>/security/?sentry_key=<key>
//
// (or a Reporting-Endpoints entry for report-to). Both bodies are accepted: the report-uri form
// {"csp-report": {...}} and the Reporting API array [{type: "csp-violation", body: {...}}]. Each
// violation becomes an event "Blocked 'script' from 'cdn.example'" grouped by directive and blocked
// host, with the report in extra and tags csp.directive and csp.blocked.

func (m *Module) registerSecurity(r *kernel.Router) {
	for _, p := range []string{"/api/{projectId}/security", "/api/{projectId}/security/"} {
		r.IngestWith("POST", p, sentryKey, m.security)
	}
}

// cspReports returns the violations of a report body, as report-uri field names.
func cspReports(b []byte) []map[string]any {
	var one struct {
		Report map[string]any `json:"csp-report"`
	}
	if json.Unmarshal(b, &one) == nil && one.Report != nil {
		return []map[string]any{one.Report}
	}
	var list []struct {
		Type string         `json:"type"`
		Body map[string]any `json:"body"`
	}
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	// Reporting API names (camelCase) to report-uri names.
	names := map[string]string{"documentURL": "document-uri", "blockedURL": "blocked-uri", "effectiveDirective": "effective-directive",
		"originalPolicy": "original-policy", "referrer": "referrer", "disposition": "disposition", "sourceFile": "source-file",
		"lineNumber": "line-number", "columnNumber": "column-number", "statusCode": "status-code", "sample": "script-sample"}
	var out []map[string]any
	for _, r := range list {
		if r.Type != "csp-violation" || r.Body == nil {
			continue
		}
		rep := map[string]any{}
		for k, v := range r.Body {
			if n, ok := names[k]; ok {
				rep[n] = v
			}
		}
		out = append(out, rep)
	}
	return out
}

// cspEvent turns one violation into a Sentry event payload.
func cspEvent(rep map[string]any) map[string]any {
	directive := str(rep["effective-directive"])
	if directive == "" {
		directive, _, _ = strings.Cut(str(rep["violated-directive"]), " ")
	}
	kind := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(directive, "-attr"), "-elem"), "-src")
	blocked := str(rep["blocked-uri"])
	var msg, what string
	switch blocked {
	case "inline", "eval", "wasm-eval", "trusted-types-policy", "trusted-types-sink":
		what = blocked
		msg = "Blocked " + blocked + " '" + kind + "'"
	default:
		what = blocked
		if u, err := url.Parse(blocked); err == nil && u.Host != "" {
			what = u.Host
		}
		if what == "" {
			what = "self"
		}
		msg = "Blocked '" + kind + "' from '" + what + "'"
	}
	return map[string]any{
		"message":     msg,
		"level":       "error",
		"logger":      "csp",
		"platform":    "javascript",
		"request":     map[string]any{"url": str(rep["document-uri"])},
		"tags":        map[string]any{"csp.directive": directive, "csp.blocked": what},
		"extra":       map[string]any{"csp": rep},
		"fingerprint": []string{"csp", directive, what},
	}
}

func (m *Module) security(w http.ResponseWriter, r *http.Request) error {
	if !validProjectID(r) {
		return errNoProject
	}
	mem := m.charge(r.Context(), w, kernel.ProjectFrom(r.Context()).ID)
	defer mem.release()
	body, err := mem.readBody(r, maxEventItem)
	if err != nil {
		return err
	}
	if _, err := mem.decode(body); err != nil { // held until the request is done
		return err
	}
	reports := cspReports(body)
	if len(reports) == 0 {
		return kernel.Errorf(http.StatusBadRequest, "bad_report", "Not a CSP violation report.")
	}
	for _, rep := range reports {
		payload, _ := json.Marshal(cspEvent(rep))
		if _, err := m.ingestEvent(w, r, payload, ""); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
