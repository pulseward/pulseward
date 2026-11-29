// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// User feedback, as the Sentry SDKs send it:
//   - envelope item "feedback": the feedback widget and Sentry.captureFeedback (SDK 8+), an event
//     with contexts.feedback {message, contact_email, name, url, associated_event_id};
//   - envelope item "user_report": the older Sentry.captureUserFeedback {event_id, name, email, comments};
//   - the crash report dialog (Sentry.showReportDialog): GET /api/embed/error-page/ serves the
//     dialog script, its form POSTs back to the same URL. The DSN (query dsn) is the key.
//
// Feedback linked to an event shows on that event's issue (found through the event, so merges and
// late events are fine); feedback without an event only in the Feedback list. Feedback is kept for
// the event retention period.
//
//	GET /feedback?cursor=&limit=          -> {feedback: Feedback[], nextCursor}   errors.overview.view
//	GET /issues/{number}/feedback         -> {feedback: Feedback[]} (newest 100)  errors.overview.view

const (
	maxFeedbackName     = 200
	maxFeedbackComments = 4096
)

type Feedback struct {
	ID          string    `json:"id"`
	EventID     *string   `json:"eventId"` // 32 hex, null when not linked to an event
	Name        string    `json:"name"`
	Email       string    `json:"email"`
	Comments    string    `json:"comments"`
	URL         string    `json:"url"`
	Source      string    `json:"source"` // widget, api, user_report, crash_report_dialog, ...
	CreatedAt   time.Time `json:"createdAt"`
	IssueNumber *int64    `json:"issueNumber"` // the linked event's issue, if it was received
	IssueTitle  *string   `json:"issueTitle"`
	Project     string    `json:"project"` // slug (scanned as the project ID)
}

type feedbackIn struct {
	eventID, name, email, comments, url, source string
}

func cutRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// userReport reads an envelope user_report item.
func userReport(payload []byte) (feedbackIn, bool) {
	var raw map[string]any
	if json.Unmarshal(payload, &raw) != nil || raw == nil {
		return feedbackIn{}, false
	}
	return feedbackIn{eventID: eventID(raw["event_id"]), name: str(raw["name"]), email: str(raw["email"]),
		comments: str(raw["comments"]), source: "user_report"}, true
}

// feedbackEvent reads an envelope feedback item.
func feedbackEvent(payload []byte) (feedbackIn, bool) {
	var raw map[string]any
	if json.Unmarshal(payload, &raw) != nil || raw == nil {
		return feedbackIn{}, false
	}
	f := obj(obj(raw["contexts"])["feedback"])
	in := feedbackIn{eventID: eventID(f["associated_event_id"]), name: str(f["name"]), email: str(f["contact_email"]),
		comments: str(f["message"]), url: str(f["url"]), source: cmp.Or(str(f["source"]), "api")}
	if u := obj(raw["user"]); in.email == "" || in.name == "" {
		in.email, in.name = cmp.Or(in.email, str(u["email"])), cmp.Or(in.name, str(u["username"]), str(u["name"]))
	}
	return in, true
}

// saveFeedback stores one report of the key's project; empty comments are dropped.
func (m *Module) saveFeedback(ctx context.Context, in feedbackIn) error {
	in.comments = cutRunes(in.comments, maxFeedbackComments)
	if in.comments == "" {
		return nil
	}
	var ev *string
	if in.eventID != "" {
		ev = &in.eventID
	}
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.user_reports (project_id, event_id, name, email, comments, url, source)
		VALUES ($1, $2::uuid, $3, $4, $5, $6, $7)`, kernel.ProjectFrom(ctx).ID, ev, cutRunes(in.name, maxFeedbackName),
		cutRunes(in.email, maxFeedbackName), in.comments, scrubURL(cutRunes(in.url, 2048)), cutRunes(in.source, 50))
	if err != nil {
		return fmt.Errorf("insert feedback: %w", err)
	}
	return nil
}

// limitFeedback applies the project's event rate limit to a feedback submission.
func limitFeedback(w http.ResponseWriter, projectID string) error {
	if ok, wait := limits.Allow(projectID, 1, time.Now()); !ok {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		return errRateLimited
	}
	return nil
}

func (m *Module) registerFeedback(r *kernel.Router) {
	r.OrgWide("GET", "/feedback", "errors.overview.view", m.listFeedback)
	r.OrgWide("GET", "/issues/{issue}/feedback", "errors.overview.view", inIssue(m.issueFeedback))
	for _, p := range []string{"/api/embed/error-page", "/api/embed/error-page/"} {
		r.IngestWith("GET", p, dsnKey, m.errorPage)
		r.IngestWith("POST", p, dsnKey, m.errorPagePost)
	}
}

// dsnKey takes the key from the dsn query parameter (the crash report dialog), else like sentryKey.
func dsnKey(r *http.Request) string {
	if u, err := url.Parse(r.URL.Query().Get("dsn")); err == nil && u.User != nil {
		return u.User.Username()
	}
	return sentryKey(r)
}

func (m *Module) feedbackRows(ctx context.Context, sql string, a args) ([]Feedback, error) {
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Feedback])
	if err != nil {
		return nil, fmt.Errorf("query feedback: %w", err)
	}
	for i := range out {
		out[i].Project = projectByID(ctx, out[i].Project).Slug
	}
	return out, nil
}

const feedbackSQL = `SELECT f.id::text, replace(f.event_id::text, '-', ''), f.name, f.email, f.comments, f.url, f.source, f.created_at,
	i.number, i.title, f.project_id::text FROM errors.user_reports f
	LEFT JOIN errors.events e ON e.project_id = f.project_id AND e.event_id = f.event_id
	LEFT JOIN errors.issues i ON i.id = e.issue_id `

func (m *Module) listFeedback(w http.ResponseWriter, r *http.Request) error {
	bad := map[string]string{}
	limit, after := page(r.URL.Query(), true, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var a args
	sql := feedbackSQL + "WHERE " + inScope(r.Context(), &a, "f.project_id") +
		keyset(&a, "f.created_at", "f.id", after) + fmt.Sprintf(" ORDER BY f.created_at DESC, f.id DESC LIMIT %d", limit+1)
	list, err := m.feedbackRows(r.Context(), sql, a)
	if err != nil {
		return err
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		next = cursor(list[limit-1].CreatedAt, list[limit-1].ID)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"feedback": list, "nextCursor": next})
	return nil
}

func (m *Module) issueFeedback(w http.ResponseWriter, r *http.Request) error {
	id, err := m.issueID(r)
	if err != nil {
		return err
	}
	var a args
	sql := feedbackSQL + "WHERE " + inScope(r.Context(), &a, "f.project_id") + " AND e.issue_id = " + a.add(id) +
		" ORDER BY f.created_at DESC, f.id DESC LIMIT 100"
	list, err := m.feedbackRows(r.Context(), sql, a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"feedback": list})
	return nil
}

//go:embed feedback_dialog.js
var dialogJS string

// errorPage serves the crash report dialog script. The dialog posts its form to the script's own
// URL (document.currentScript.src), so the DSN in the query authenticates the post too.
func (m *Module) errorPage(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	opts, _ := json.Marshal(map[string]string{ // json.Marshal escapes <, > and &: safe inside a script
		"eventId": eventID(q.Get("eventId")), "name": cutRunes(q.Get("name"), maxFeedbackName),
		"email": cutRunes(q.Get("email"), maxFeedbackName), "title": cutRunes(q.Get("title"), maxFeedbackName),
		"subtitle": cutRunes(q.Get("subtitle"), maxFeedbackName),
	})
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("(function(o){" + dialogJS + "})(" + string(opts) + ");\n"))
	return nil
}

// errorPagePost receives the dialog's form (name, email, comments) for eventId.
func (m *Module) errorPagePost(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		return kernel.Errorf(http.StatusBadRequest, "bad_form", "Could not read the form.")
	}
	in := feedbackIn{eventID: eventID(r.URL.Query().Get("eventId")), name: r.PostForm.Get("name"), email: r.PostForm.Get("email"),
		comments: r.PostForm.Get("comments"), source: "crash_report_dialog"}
	if in.eventID == "" {
		return kernel.Invalid(map[string]string{"eventId": "is required"})
	}
	if strings.TrimSpace(in.comments) == "" {
		return kernel.Invalid(map[string]string{"comments": "is required"})
	}
	if err := limitFeedback(w, kernel.ProjectFrom(r.Context()).ID); err != nil {
		return err
	}
	if err := m.saveFeedback(r.Context(), in); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{})
	return nil
}
