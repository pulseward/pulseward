// SPDX-License-Identifier: AGPL-3.0-only

package errors

import "testing"

func TestCSPReports(t *testing.T) {
	old := cspReports([]byte(`{"csp-report":{"document-uri":"https://shop.example/cart","blocked-uri":"https://evil.example/x.js","violated-directive":"script-src-elem 'self'"}}`))
	if len(old) != 1 {
		t.Fatalf("report-uri: %v", old)
	}
	ev := cspEvent(old[0])
	if ev["message"] != "Blocked 'script' from 'evil.example'" || ev["tags"].(map[string]any)["csp.directive"] != "script-src-elem" {
		t.Fatalf("event %v", ev)
	}
	api := cspReports([]byte(`[{"type":"csp-violation","body":{"documentURL":"https://shop.example/","blockedURL":"inline","effectiveDirective":"style-src-attr"}},{"type":"deprecation","body":{}}]`))
	if len(api) != 1 || cspEvent(api[0])["message"] != "Blocked inline 'style'" {
		t.Fatalf("reporting api: %v", api)
	}
	if cspReports([]byte(`{"x":1}`)) != nil || cspReports([]byte(`nope`)) != nil {
		t.Fatal("non-reports accepted")
	}
}

func TestIngestCSP(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	body := []byte(`{"csp-report":{"document-uri":"https://shop.example/cart?token=secret","blocked-uri":"https://evil.example/x.js","effective-directive":"script-src-elem"}}`)
	path := "/ingest/errors/api/1/security/?sentry_key=" + webKey
	for range 2 {
		if r := e.send(path, "", body, "Content-Type", "application/csp-report"); r.code != 204 {
			t.Fatalf("%d %s", r.code, r.body)
		}
	}
	if r := e.send("/ingest/errors/api/1/security/", "", body); r.code != 401 {
		t.Fatalf("without key: %d", r.code)
	}
	if r := e.send(path, "", []byte(`{}`)); r.code != 400 {
		t.Fatalf("bad body: %d", r.code)
	}
	if n := e.count(`SELECT event_count FROM errors.issues WHERE project_id = $1 AND title = 'Blocked ''script'' from ''evil.example'''`, webID); n != 2 {
		t.Fatalf("event_count %d", n)
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1 AND data->'request'->>'url' LIKE '%secret%'`, webID); n != 0 {
		t.Fatal("token in document URL not scrubbed")
	}
}
