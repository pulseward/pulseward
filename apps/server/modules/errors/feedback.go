// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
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
// The DSN is public, so anyone can send feedback (acceptFeedback): the project's localhost and
// web crawler inbound filters apply, then feedbackPerIP per client IP (an IPv6 /64) and
// feedbackPerProject per project and hour (own windows: feedback never spends the event rate
// limit), and the same text in the project within an hour is dropped. Stored feedback fires the
// alert rules with the feedback trigger (notifyFeedback).
//
//	GET    /feedback?cursor=&limit=          -> {feedback: Feedback[], nextCursor}   errors.overview.view
//	GET    /issues/{number}/feedback         -> {feedback: Feedback[]} (newest 100)  errors.overview.view
//	GET    /feedback/{id}/screenshot         -> the widget's screenshot (image bytes)  errors.overview.view
//	DELETE /feedback/{id}                    -> 204, audit errors.feedback.deleted    errors.settings.manage
//
// A feedback item's envelope may carry the widget's screenshot as an attachment item: the first
// attachment that sniffs as PNG, JPEG, WebP or GIF and is at most maxScreenshot is stored with the
// report, at most screenshotsPerProject per project and hour (beyond that the report is stored without).

const (
	maxFeedbackName       = 200
	maxFeedbackComments   = 4096
	feedbackPerIP         = 10  // per hour, client IP and project
	feedbackPerProject    = 300 // per hour and project
	maxScreenshot         = 2 << 20
	screenshotsPerProject = 30 // per hour and project: the DSN is public, so this bounds the storage
)

// ponytail: in memory per process, like the event rate limit (internal/ratelimit).
var (
	feedbackByIP      = ratelimit.NewWindow()
	feedbackByProject = ratelimit.NewWindow()
	screenshotsByProj = ratelimit.NewWindow()

	errFeedbackLimited  = kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too much feedback, retry later.")
	errFeedbackNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Feedback not found.")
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
	Screenshot  bool      `json:"hasScreenshot"`
}

type feedbackIn struct {
	eventID, name, email, comments, url, source string
	screenshot                                  []byte
}

var screenshotTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}

// screenshot returns the envelope's first image attachment within maxScreenshot, and its sniffed type.
func screenshot(items []item) ([]byte, string) {
	for _, it := range items {
		if it.typ != "attachment" || len(it.payload) == 0 || len(it.payload) > maxScreenshot {
			continue
		}
		if t := http.DetectContentType(it.payload); slices.Contains(screenshotTypes, t) {
			return it.payload, t
		}
	}
	return nil, ""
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

// acceptFeedback filters, rate-limits, deduplicates and stores one report of the key's project,
// then notifies the feedback alert rules. Empty comments and filtered reports are dropped silently.
func (m *Module) acceptFeedback(r *http.Request, in feedbackIn) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	in.comments = cutRunes(in.comments, maxFeedbackComments)
	if in.comments == "" {
		return nil
	}
	f, err := m.projectFilters(ctx, proj.ID)
	if err != nil {
		return err
	}
	ip := kernel.MetaFrom(ctx).IP
	if name := filterFeedback(f, in.url, ip, r.UserAgent()); name != "" {
		countFiltered(proj.ID, name, time.Now())
		return nil
	}
	if !feedbackByIP.Allow(proj.ID+" "+ipKey(ip), feedbackPerIP, time.Hour) || !feedbackByProject.Allow(proj.ID, feedbackPerProject, time.Hour) {
		return errFeedbackLimited
	}
	s, err := m.projectScrubber(ctx, proj.ID)
	if err != nil {
		return err
	}
	in.comments = s.rules.Mask(in.comments) // name and email are what the user chose to leave
	var ev *string
	if in.eventID != "" {
		ev = &in.eventID
	}
	shot, shotType := []byte(nil), ""
	if len(in.screenshot) > 0 && screenshotsByProj.Allow(proj.ID, screenshotsPerProject, time.Hour) {
		shot, shotType = in.screenshot, http.DetectContentType(in.screenshot)
	}
	var id string
	err = m.deps.Pool.QueryRow(ctx, `INSERT INTO errors.user_reports (project_id, event_id, name, email, comments, url, source, screenshot, screenshot_type)
		SELECT $1, $2::uuid, $3, $4, $5, $6, $7, $8, $9 WHERE NOT EXISTS (SELECT 1 FROM errors.user_reports
			WHERE project_id = $1 AND created_at > now() - interval '1 hour' AND lower(comments) = lower($5))
		RETURNING id::text`, proj.ID, ev, cutRunes(in.name, maxFeedbackName),
		cutRunes(in.email, maxFeedbackName), in.comments, s.url(cutRunes(in.url, 2048)), cutRunes(in.source, 50), shot, shotType).Scan(&id)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil // the same text within the hour
	}
	if err != nil {
		return fmt.Errorf("insert feedback: %w", err)
	}
	m.notifyFeedback(context.WithoutCancel(ctx), id)
	return nil
}

// filterFeedback returns the project's enabled inbound filter the report matches ("" = none):
// localhost (the request IP or the page's host) and web crawlers (the request's user agent).
func filterFeedback(f *compiledFilters, pageURL, ip, ua string) string {
	if f.Localhost {
		if a, err := netip.ParseAddr(ip); err == nil && a.IsLoopback() {
			return filterLocalhost
		}
		if u, err := url.Parse(pageURL); err == nil {
			h := strings.ToLower(u.Hostname())
			if a, err := netip.ParseAddr(h); h == "localhost" || strings.HasSuffix(h, ".localhost") || (err == nil && a.IsLoopback()) {
				return filterLocalhost
			}
		}
	}
	if f.WebCrawlers && ua != "" && (clientinfo.Lookup(netip.Addr{}, ua).DeviceType == "bot" || crawlerRe.MatchString(ua)) {
		return filterCrawlers
	}
	return ""
}

// ipKey groups IPv6 addresses by /64 (one host usually holds the whole prefix).
func ipKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.Prefix(64)
	return p.String()
}

func (m *Module) registerFeedback(r *kernel.Router) {
	r.OrgWide("GET", "/feedback", "errors.overview.view", m.listFeedback)
	r.OrgWide("GET", "/issues/{issue}/feedback", "errors.overview.view", inIssue(m.issueFeedback))
	r.OrgWide("GET", "/feedback/{id}/screenshot", "errors.overview.view", m.feedbackScreenshot)
	r.OrgWide("DELETE", "/feedback/{id}", "errors.settings.manage", m.deleteFeedback)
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
	i.number, i.title, f.project_id::text, f.screenshot IS NOT NULL FROM errors.user_reports f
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

// feedbackScreenshot serves a report's screenshot. The type was sniffed at ingest and is one of
// screenshotTypes; nosniff and a sandboxing CSP keep the bytes an image.
func (m *Module) feedbackScreenshot(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if !uuidExactRe.MatchString(id) {
		return errFeedbackNotFound
	}
	var a args
	var img []byte
	var typ string
	err := m.deps.Pool.QueryRow(ctx, `SELECT f.screenshot, f.screenshot_type FROM errors.user_reports f WHERE f.id = `+a.add(id)+
		` AND f.screenshot IS NOT NULL AND `+inScope(ctx, &a, "f.project_id"), a...).Scan(&img, &typ)
	if stderrors.Is(err, pgx.ErrNoRows) || !slices.Contains(screenshotTypes, typ) {
		return errFeedbackNotFound
	}
	if err != nil {
		return fmt.Errorf("feedback screenshot: %w", err)
	}
	h := w.Header()
	h.Set("Content-Type", typ)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(img)
	return nil
}

// deleteFeedback deletes one report (spam) of a project the user may manage.
func (m *Module) deleteFeedback(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if !uuidExactRe.MatchString(id) {
		return errFeedbackNotFound
	}
	var a args
	var projectID string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM errors.user_reports f WHERE f.id = `+a.add(id)+` AND `+inScope(ctx, &a, "f.project_id")+
		` RETURNING f.project_id::text`, a...).Scan(&projectID)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errFeedbackNotFound
	}
	if err != nil {
		return fmt.Errorf("delete feedback: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.feedback.deleted", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID,
		TargetType: "feedback", TargetID: id})
	w.WriteHeader(http.StatusNoContent)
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
	read := kernel.BodyTimeout(w, r)
	err := r.ParseForm()
	read()
	if err != nil {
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
	if err := m.acceptFeedback(r, in); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{})
	return nil
}
