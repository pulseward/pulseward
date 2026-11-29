// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type feedbackPage struct {
	Feedback   []Feedback
	NextCursor *string
}

func (e *apiEnv) raw(method, path, key, contentType string, body []byte) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if key != "" {
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestFeedback(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	viewer, outsider := e.member(o, kernel.RoleViewer), e.user()
	webKey, apiKey := e.ingestKey(o, "web"), e.ingestKey(o, "api")
	errEvent := ev("TypeError", "feedback", nil)
	id := errEvent["event_id"].(string)
	e.ingest(webKey, errEvent)

	// The widget's feedback item, an old user_report item, and feedback without an event.
	env := `{"event_id":"` + newID() + `"}
{"type":"feedback"}
{"type":"feedback","contexts":{"feedback":{"message":"Checkout broke","contact_email":"ann@example.com","name":"Ann","url":"https://shop.example/cart?token=abc","source":"widget","associated_event_id":"` + id + `"}}}
{"type":"user_report"}
{"event_id":"` + id + `","name":"Bob","email":"bob@example.com","comments":"Same here"}
{"type":"feedback"}
{"contexts":{"feedback":{"message":"Love the new design"}},"user":{"email":"cy@example.com"}}
{"type":"feedback"}
{"contexts":{"feedback":{"message":"   "}}}
`
	if code, body := e.raw("POST", envelopePath, webKey, "", []byte(env)); code != 200 {
		t.Fatalf("envelope %d %s", code, body)
	}
	// Another project's key: its feedback stays there.
	if code, _ := e.raw("POST", envelopePath, apiKey, "", []byte("{}\n{\"type\":\"user_report\"}\n{\"event_id\":\""+id+"\",\"comments\":\"other\"}\n")); code != 200 {
		t.Fatal("api envelope")
	}

	b := o.base("web")
	all := apiGet[feedbackPage](e, b+"/feedback", viewer).Feedback
	if len(all) != 3 || all[0].Comments != "Love the new design" || all[0].Email != "cy@example.com" || all[0].EventID != nil || all[0].IssueNumber != nil {
		t.Fatalf("feedback %+v", all)
	}
	w := all[2]
	if w.Comments != "Checkout broke" || w.Name != "Ann" || w.Source != "widget" || w.EventID == nil || *w.EventID != id ||
		w.IssueNumber == nil || *w.IssueNumber != 1 || strings.Contains(w.URL, "abc") {
		t.Fatalf("widget feedback %+v", w)
	}
	issue := apiGet[feedbackPage](e, b+"/issues/1/feedback", viewer).Feedback
	if len(issue) != 2 || issue[0].Comments != "Same here" || issue[0].Source != "user_report" {
		t.Fatalf("issue feedback %+v", issue)
	}
	e.want("GET", b+"/feedback", outsider, nil, 404)
	e.want("GET", b+"/issues/1/feedback", outsider, nil, 404)
	if l := apiGet[feedbackPage](e, o.base("api")+"/feedback", o.owner).Feedback; len(l) != 1 || l[0].Comments != "other" || l[0].IssueNumber != nil {
		t.Fatalf("api project feedback %+v", l)
	}
	if p := apiGet[feedbackPage](e, b+"/feedback?limit=2", viewer); len(p.Feedback) != 2 || p.NextCursor == nil {
		t.Fatalf("page %+v", p)
	} else if p2 := apiGet[feedbackPage](e, b+"/feedback?limit=2&cursor="+*p.NextCursor, viewer); len(p2.Feedback) != 1 || p2.Feedback[0].ID != w.ID {
		t.Fatalf("page 2 %+v", p2)
	}

	// The crash report dialog: the DSN in the query is the key.
	dsn := url.QueryEscape("https://" + webKey + "@pw.example/ingest/errors/1")
	page := "/ingest/errors/api/embed/error-page/?eventId=" + id + "&dsn=" + dsn + "&name=%3C%2Fscript%3E"
	code, js := e.raw("GET", page, "", "", nil)
	if code != 200 || !strings.Contains(js, `"eventId":"`+id+`"`) || strings.Contains(js, "</script>") {
		t.Fatalf("dialog %d %.300s", code, js)
	}
	if code, _ := e.raw("GET", "/ingest/errors/api/embed/error-page/?eventId="+id, "", "", nil); code != 401 {
		t.Fatalf("dialog without dsn: %d", code)
	}
	form := url.Values{"name": {"Dee"}, "email": {"dee@example.com"}, "comments": {"It crashed on save"}}.Encode()
	if code, body := e.raw("POST", page, "", "application/x-www-form-urlencoded", []byte(form)); code != 200 {
		t.Fatalf("dialog post %d %s", code, body)
	}
	if code, _ := e.raw("POST", page, "", "application/x-www-form-urlencoded", []byte("comments=")); code != 422 {
		t.Fatal("empty comments accepted")
	}
	issue = apiGet[feedbackPage](e, b+"/issues/1/feedback", viewer).Feedback
	if len(issue) != 3 || issue[0].Name != "Dee" || issue[0].Source != "crash_report_dialog" {
		t.Fatalf("after dialog %+v", issue)
	}

	// Kept for the retention period.
	e.exec(`UPDATE errors.user_reports SET created_at = now() - interval '100 days' WHERE comments = 'Love the new design'`)
	if _, _, _, err := e.m.retain(t.Context(), time.Now().AddDate(0, 0, -90)); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM errors.user_reports WHERE comments = 'Love the new design'`); n != 0 {
		t.Fatal("old feedback kept")
	}
}
