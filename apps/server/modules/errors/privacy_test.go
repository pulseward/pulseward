// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"strings"
	"testing"
)

// A project's privacy rules reach every place of an event that can carry personal data, before it
// is stored, and do not change which issue it belongs to.
func TestRedaction(t *testing.T) {
	a := newAlertEnv(t)
	path := "/api/v1/orgs/" + a.o.slug + "/projects/web/errors/redaction"
	event := func() map[string]any {
		return ev("LoginError", "no account for ann@example.com", map[string]any{
			"transaction": "/reset/ann@example.com",
			"release":     "1.2.3",
			"user":        map[string]any{"id": "42", "email": "ann@example.com", "ip_address": "203.0.113.7", "Phone": "555-0100"},
			"tags":        map[string]any{"contact": "ann@example.com", "host": "203.0.113.7"},
			"extra":       map[string]any{"form": map[string]any{"phoneNumber": "555-0100", "note": "call ann@example.com"}},
			"contexts":    map[string]any{"browser": map[string]any{"name": "Chrome", "version": "120.0.0.0"}, "device": map[string]any{"name": "phone of ann@example.com"}},
			"breadcrumbs": map[string]any{"values": []any{map[string]any{"message": "typed ann@example.com password=hunter2", "data": map[string]any{"phone": "555-0100"}}}},
			"request": map[string]any{"url": "https://shop.example/u/ann%40example.com?mail=ann%40example.com&phone=555-0100",
				"headers": map[string]any{"X-Forwarded-For": "203.0.113.7", "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 (+ann@example.com)"}},
		})
	}
	a.ingest(a.key, event())
	if got := apiGet[Redaction](a.apiEnv, path, a.o.owner); len(got.DropKeys) != 0 || len(got.Mask) != 0 || !got.StoreIP {
		t.Fatalf("defaults %+v", got)
	}

	a.want("PUT", path, a.o.owner, map[string]any{"dropKeys": []string{"*"}}, 422)
	a.want("PUT", path, a.o.owner, map[string]any{"mask": []string{"phone"}}, 422)
	var saved Redaction
	_ = json.Unmarshal(a.want("PUT", path, a.o.owner, map[string]any{"dropKeys": []string{" PHONE* ", "phone*"}, "mask": []string{"ip", "email", "token"}}, 200), &saved)
	if strings.Join(saved.DropKeys, ",") != "PHONE*,phone*" || strings.Join(saved.Mask, ",") != "email,ip,token" {
		t.Fatalf("saved %+v", saved)
	}
	if !strings.Contains(a.aud.json(), "errors.redaction.updated") {
		t.Fatal("not audited")
	}
	a.ingest(a.key, event())
	if got := a.raw(t, `SELECT count(*) FROM errors.issues WHERE project_id = $1`); got != 1 {
		t.Fatalf("the rules split the issue: %d issues", got)
	}
	var data, title string
	if err := a.pool.QueryRow(t.Context(), `SELECT e.data::text, i.title FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
		WHERE e.project_id = $1 ORDER BY e.received_at DESC, e.id DESC LIMIT 1`, a.webID).Scan(&data, &title); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"ann@example.com", "ann%40", "203.0.113.7", "555-0100", "hunter2"} {
		if strings.Contains(data, secret) {
			t.Errorf("%s stored: %s", secret, data)
		}
	}
	for _, kept := range []string{"no account for [email]", "120.0.0.0", "1.2.3"} {
		if !strings.Contains(data, kept) {
			t.Errorf("%q missing: %s", kept, data)
		}
	}
	var e Event
	if err := json.Unmarshal([]byte(data), &e); err != nil || len(e.User) != 1 || e.User["id"] != "42" {
		t.Errorf("user %v, %v", e.User, err)
	}

	// Feedback comments are masked too; the contact the user left stays.
	env := `{"event_id":"` + newID() + `"}
{"type":"feedback"}
{"contexts":{"feedback":{"message":"write to bob@example.com","contact_email":"bob@example.com"}}}
`
	if code, body := a.apiEnv.raw("POST", envelopePath, a.key, "", []byte(env)); code != 200 {
		t.Fatalf("feedback %d %s", code, body)
	}
	if got := a.raw(t, `SELECT count(*) FROM errors.user_reports WHERE project_id = $1 AND comments = 'write to [email]' AND email = 'bob@example.com'`); got != 1 {
		t.Errorf("feedback not masked")
	}

	// Viewers cannot, other orgs see and change only their own.
	viewer := a.member(a.o, "viewer")
	a.want("GET", path, viewer, nil, 404)
	a.want("PUT", path, viewer, map[string]any{}, 404)
	other := a.org("web")
	a.want("PUT", path, other.owner, map[string]any{}, 404)
	if got := apiGet[Redaction](a.apiEnv, "/api/v1/orgs/"+other.slug+"/projects/web/errors/redaction", other.owner); len(got.DropKeys) != 0 {
		t.Fatalf("other org %+v", got)
	}
}
