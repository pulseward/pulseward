// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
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

// sendFeedback posts one widget feedback item with key and user agent.
func (e *apiEnv) sendFeedback(key, ua, message string) {
	e.t.Helper()
	env := "{}\n{\"type\":\"feedback\"}\n{\"contexts\":{\"feedback\":{\"message\":" + strconv.Quote(message) +
		",\"name\":\"Ann\",\"contact_email\":\"ann@example.com\",\"url\":\"https://shop.example/cart\",\"source\":\"widget\"}}}\n"
	req := httptest.NewRequest("POST", envelopePath, strings.NewReader(env))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
	req.Header.Set("User-Agent", ua)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		e.t.Fatalf("feedback: %d %s", rec.Code, rec.Body)
	}
}

func TestFeedbackSpamAlertsAndDelete(t *testing.T) {
	a := newAlertEnv(t)
	const browser = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36"
	rows := func() int { return a.count(`SELECT count(*) FROM errors.user_reports WHERE project_id = $1`, a.webID) }

	// The feedback trigger stands alone: no other triggers, filters or assignee.
	a.want("POST", alertsBase(a.o)+"/rules", a.o.owner, rule("Mixed", a.ch, trig("feedback"), trig("new_issue")), 422)
	withEnv := rule("Env", a.ch, trig("feedback"))
	withEnv["filters"] = map[string]any{"environment": "production"}
	a.want("POST", alertsBase(a.o)+"/rules", a.o.owner, withEnv, 422)
	a.createRule(a.o, rule("Feedback", a.ch, trig("feedback")))

	a.sendFeedback(a.key, browser, "Checkout broke\nsecond line")
	a.expect(t, "feedback", "feedback.received")
	n := a.ntf.last().n
	fb := n.Data["feedback"].(map[string]any)
	if n.Title != "User feedback from Ann: Checkout broke" || n.Severity != kernel.SeverityInfo || n.Project.Slug != "web" ||
		!strings.HasPrefix(n.URL, "https://pw.example/"+a.o.slug+"/errors/feedback?project=web&feedback=") || fb["email"] != "ann@example.com" {
		t.Fatalf("notification %+v", n)
	}

	// The same text within the hour, and crawlers (filter on by default), are dropped without alert.
	a.sendFeedback(a.key, browser, "  CHECKOUT broke\nsecond line ")
	a.sendFeedback(a.key, "Googlebot/2.1 (+http://www.google.com/bot.html)", "Buy cheap pills")
	a.expect(t, "duplicate and crawler")
	if rows() != 1 {
		t.Fatalf("stored %d", rows())
	}

	// At most feedbackPerIP per client IP and hour (the duplicate counted, the crawler not).
	for i := range feedbackPerIP + 5 {
		a.sendFeedback(a.key, browser, "spam "+strconv.Itoa(i))
	}
	if got := rows(); got != feedbackPerIP-1 {
		t.Fatalf("stored %d after the flood, want %d", got, feedbackPerIP-1)
	}
	// The flood did not spend the project's event rate limit.
	a.ingest(a.key, ev("TypeError", "still accepted", nil))

	// The dry run counts the reports.
	a.seen = len(a.ntf.events(a.o.id))
	var res struct{ Results []dryRunResult }
	_ = json.Unmarshal(a.want("POST", alertsBase(a.o)+"/dry-run", a.o.owner, map[string]any{"triggers": []any{trig("feedback")}}, 200), &res)
	if len(res.Results) != 1 || res.Results[0].Fires != int64(feedbackPerIP-1) {
		t.Fatalf("dry run %+v", res.Results)
	}

	// Delete: errors.settings.manage only, audited, never another org's feedback.
	var id string
	_ = a.pool.QueryRow(t.Context(), `SELECT id::text FROM errors.user_reports WHERE project_id = $1 LIMIT 1`, a.webID).Scan(&id)
	viewer, other := a.member(a.o, kernel.RoleViewer), a.org("web")
	a.want("DELETE", "/api/v1/orgs/"+a.o.slug+"/errors/feedback/"+id, viewer, nil, 404)
	a.want("DELETE", "/api/v1/orgs/"+other.slug+"/errors/feedback/"+id, other.owner, nil, 404)
	a.want("DELETE", "/api/v1/orgs/"+a.o.slug+"/errors/feedback/not-a-uuid", a.o.owner, nil, 404)
	a.want("DELETE", "/api/v1/orgs/"+a.o.slug+"/errors/feedback/"+id, a.o.owner, nil, 204)
	if rows() != feedbackPerIP-2 || !strings.Contains(a.aud.json(), "errors.feedback.deleted") {
		t.Fatal("not deleted or not audited")
	}
}

// The widget's screenshot arrives as an attachment item next to the feedback item and is served
// only to members who may see the project, with its sniffed image type.
func TestFeedbackScreenshot(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	viewer, outsider := e.member(o, kernel.RoleViewer), e.user()
	key := e.ingestKey(o, "web")
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	envelope := func(msg string, att []byte) string {
		return `{"event_id":"` + newID() + `"}
{"type":"feedback"}
{"contexts":{"feedback":{"message":"` + msg + `","source":"widget"}}}
{"type":"attachment","length":` + strconv.Itoa(len(att)) + `,"filename":"screenshot.png","content_type":"application/png"}
` + string(att) + "\n"
	}
	for _, env := range []string{envelope("With screenshot", png), envelope("Not an image", []byte("<svg onload=alert(1)>"))} {
		if code, body := e.raw("POST", envelopePath, key, "", []byte(env)); code != 200 {
			t.Fatalf("envelope %d %s", code, body)
		}
	}
	b := o.base("web")
	list := apiGet[feedbackPage](e, b+"/feedback", viewer).Feedback
	if len(list) != 2 || list[0].Screenshot || !list[1].Screenshot {
		t.Fatalf("feedback %+v", list)
	}
	req := httptest.NewRequest("GET", orgWide(b+"/feedback/"+list[1].ID+"/screenshot"), nil)
	req.Header.Set("X-Test-User", viewer)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("screenshot %d %v", rec.Code, rec.Header())
	}
	e.want("GET", b+"/feedback/"+list[1].ID+"/screenshot", outsider, nil, 404)
	e.want("GET", b+"/feedback/"+list[0].ID+"/screenshot", viewer, nil, 404)
}
