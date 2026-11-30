// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Email subscribers of status pages (double opt-in) and the Atom feed of a page's posts. Offered
// while the instance has mail (kernel.Mailer.Enabled), the page allows it and has an absolute URL
// (its domain or PULSEWARD_BASE_URL). Mail links carry HMAC tokens of the subscriber ID
// (confirm, unsubscribe); every mail has an unsubscribe link and a one-click List-Unsubscribe URL
// (RFC 8058). An unconfirmed address gets at most confirmMailsPerDay confirmation mails a day
// across all pages, whatever the source IP. Mails go out after the commit:
// for each post and post update written for the page and each maintenance announcement (together
// at most pageMailsPerHour per page and hour, per instance; beyond it the post is saved unmailed),
// and for page status changes (status round
// in housekeeping: at most one per page per statusMailGap, "operational again" always).
// Emails are never logged and never in audit meta.
//
//	POST   /api/v1/uptime/public/status-pages/{slug}/subscribe {email}  -> 202 (same answer whether known or not)
//	POST   /api/v1/uptime/public/status-subscriptions/confirm {token}   -> 200 {title}
//	POST   /api/v1/uptime/public/status-subscriptions/unsubscribe {token} -> 200 {title}
//	POST   /api/v1/uptime/public/status-subscriptions/one-click/{token}  -> 200  form List-Unsubscribe=One-Click (RFC 8058)
//	GET    /api/v1/uptime/public/status-pages/{slug}/feed.atom           -> Atom feed
//	GET    /status-pages/{id}/subscribers                    -> {subscribers}  uptime.statuspages.manage
//	DELETE /status-pages/{id}/subscribers/{sub}              -> 204            audit uptime.status_subscriber.removed

const (
	maxSubscribers     = 5000 // per page, unconfirmed included
	subscribesPerIP    = 5    // subscribe requests per IP and hour
	subscribesPerPage  = 100  // per page and hour
	confirmMailsPerDay = 3    // confirmation mails per unconfirmed address and 24 hours, all pages
	statusMailGap      = 15 * time.Minute
	pageMailsPerHour   = 10 // post, post update and maintenance mails per page and hour
	unconfirmedTTL     = "7 days"
)

// windowLimit allows max hits per key and fixed window, in memory.
// ponytail: per process; with N instances a key gets N x the limit.
type windowLimit struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	m      map[string]*windowCount
}

type windowCount struct {
	n     int
	start time.Time
}

func newWindowLimit(max int, window time.Duration) *windowLimit {
	return &windowLimit{max: max, window: window, m: map[string]*windowCount{}}
}

func (l *windowLimit) allow(key string, now time.Time) bool { return l.take(key, now) <= l.max }

// take counts a hit and returns the key's hits in the current window.
func (l *windowLimit) take(key string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.m[key]
	if c == nil || now.Sub(c.start) >= l.window {
		if len(l.m) >= hostCacheMax {
			clear(l.m)
		}
		c = &windowCount{start: now}
		l.m[key] = c
	}
	c.n++
	return c.n
}

func (m *Module) mailOn() bool { return m.deps.Mail.Enabled() && m.sealer.key != nil }

// pageURL is the page's public address: its domain, else /status/{slug} under PULSEWARD_BASE_URL.
func (m *Module) pageURL(slug, domain string) string {
	switch {
	case domain != "":
		return "https://" + domain + "/"
	case m.baseURL != "":
		return m.baseURL + "/status/" + slug
	}
	return ""
}

func (m *Module) subToken(kind, id string) string {
	h := hmac.New(sha256.New, m.sealer.key)
	h.Write([]byte("subscriber/" + kind + "/" + id))
	return id + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:18])
}

// subID returns the subscriber ID of a valid token of kind, or "".
func (m *Module) subID(kind, token string) string {
	id, _, _ := strings.Cut(token, ".")
	if m.sealer.key == nil || !uuidRe.MatchString(id) || !hmac.Equal([]byte(token), []byte(m.subToken(kind, id))) {
		return ""
	}
	return id
}

func (m *Module) registerSubscriberAPI(r *kernel.Router) {
	const manage = "uptime.statuspages.manage"
	r.Public("POST", "/public/status-pages/{slug}/subscribe", m.subscribe)
	r.Public("POST", "/public/status-subscriptions/confirm", m.confirmSubscription)
	r.Public("POST", "/public/status-subscriptions/unsubscribe", m.unsubscribe)
	r.Public("POST", "/public/status-subscriptions/one-click/{token}", m.oneClickUnsubscribe)
	r.Public("GET", "/public/status-pages/{slug}/feed.atom", m.feed)
	r.OrgWide("GET", "/status-pages/{id}/subscribers", manage, m.listSubscribers)
	r.OrgWide("DELETE", "/status-pages/{id}/subscribers/{sub}", manage, m.removeSubscriber)
}

type mailPage struct{ id, title, slug, domain string }

func (p mailPage) url(m *Module) string { return m.pageURL(p.slug, p.domain) }

// oneClickURL is the RFC 8058 unsubscribe URL for a mail's List-Unsubscribe header, on the page's
// domain when it has one (the public API prefix is served there), else under PULSEWARD_BASE_URL.
// "" when that is not https.
func (p mailPage) oneClickURL(m *Module, token string) string {
	origin := m.baseURL
	if p.domain != "" {
		origin = "https://" + p.domain
	}
	if !strings.HasPrefix(origin, "https://") {
		return ""
	}
	return origin + "/api/v1/uptime/public/status-subscriptions/one-click/" + token
}

var errNoSubscriptions = kernel.Errorf(http.StatusNotFound, "not_found", "This page does not offer email updates.")

func (m *Module) subscribe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var p mailPage
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, title, slug, coalesce(domain, '') FROM uptime.status_pages
		WHERE slug = $1 AND published AND subscriptions`, r.PathValue("slug")).Scan(&p.id, &p.title, &p.slug, &p.domain)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!m.mailOn() || p.url(m) == "")) {
		return errNoSubscriptions
	}
	if err != nil {
		return fmt.Errorf("find page: %w", err)
	}
	var in struct {
		Email string `json:"email"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		return kernel.Invalid(map[string]string{"email": "must be an email address"})
	}
	now := time.Now()
	if !m.subIP.allow(kernel.MetaFrom(ctx).IP, now) || !m.subPage.allow(p.id, now) {
		w.Header().Set("Retry-After", "3600")
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many subscription requests. Try again later.")
	}
	// One upsert for new, unconfirmed and confirmed addresses alike, and the mail goes out in the
	// background: the answer and its timing never tell who subscribed. An unconfirmed address gets
	// at most confirmMailsPerDay confirmation mails across all pages, whatever the source IP.
	var recent int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT coalesce(sum(confirm_sent), 0) FROM uptime.status_subscribers
		WHERE email = $1 AND confirmed_at IS NULL AND confirm_window > now() - interval '24 hours'`, email).Scan(&recent); err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	allow := recent < confirmMailsPerDay
	var id string
	var send bool
	err = m.deps.Pool.QueryRow(ctx, `INSERT INTO uptime.status_subscribers AS s (page_id, email, confirm_sent, confirm_window)
		SELECT $1, $2, $4::bool::int, now() WHERE (SELECT count(*) FROM uptime.status_subscribers WHERE page_id = $1) < $3
		ON CONFLICT (page_id, email) DO UPDATE SET
			confirm_sent = CASE WHEN s.confirmed_at IS NOT NULL OR NOT $4 THEN s.confirm_sent
				WHEN s.confirm_window > now() - interval '24 hours' THEN s.confirm_sent + 1 ELSE 1 END,
			confirm_window = CASE WHEN s.confirmed_at IS NOT NULL OR NOT $4 OR s.confirm_window > now() - interval '24 hours' THEN s.confirm_window
				ELSE now() END
		RETURNING id::text, s.confirmed_at IS NULL AND $4`, p.id, email, maxSubscribers, allow).Scan(&id, &send)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusUnprocessableEntity, "subscribers_full", "This page cannot take more subscribers right now.")
	}
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	if send {
		link := p.url(m) + "?confirm=" + m.subToken("confirm", id)
		text := fmt.Sprintf("Someone, hopefully you, asked for email updates from the %s status page.\n\nConfirm your subscription:\n%s\n\n"+
			"If that was not you, ignore this email. Nothing more will be sent.\n", p.title, link)
		bg := context.WithoutCancel(ctx)
		m.wg.Go(func() {
			if err := m.deps.Mail.Send(bg, kernel.Mail{To: []string{email}, Subject: "Confirm your subscription to " + p.title, Text: text, Tag: "uptime.subscription"}); err != nil {
				m.deps.Log.Error("uptime confirmation mail", "page", p.id, "subscriber", id, "err", err)
			}
		})
	}
	kernel.WriteJSON(w, http.StatusAccepted, map[string]string{"message": "Check your inbox to confirm the subscription."})
	return nil
}

func (m *Module) tokenInput(w http.ResponseWriter, r *http.Request, kind string) (string, error) {
	var in struct {
		Token string `json:"token"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return "", err
	}
	id := m.subID(kind, in.Token)
	if id == "" {
		return "", kernel.Errorf(http.StatusNotFound, "not_found", "This link is not valid (any more).")
	}
	return id, nil
}

func (m *Module) confirmSubscription(w http.ResponseWriter, r *http.Request) error {
	id, err := m.tokenInput(w, r, "confirm")
	if err != nil {
		return err
	}
	var title string
	err = m.deps.Pool.QueryRow(r.Context(), `UPDATE uptime.status_subscribers s SET confirmed_at = coalesce(s.confirmed_at, now())
		FROM uptime.status_pages p WHERE s.id = $1 AND p.id = s.page_id RETURNING p.title`, id).Scan(&title)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "This link has expired. Subscribe again.")
	}
	if err != nil {
		return fmt.Errorf("confirm: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"title": title})
	return nil
}

func (m *Module) unsubscribe(w http.ResponseWriter, r *http.Request) error {
	id, err := m.tokenInput(w, r, "unsubscribe")
	if err != nil {
		return err
	}
	title, err := m.deleteSubscriber(r.Context(), id)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"title": title}) // already gone: same answer
	return nil
}

// oneClickUnsubscribe is the List-Unsubscribe-Post target of subscriber mails (RFC 8058): mail
// clients POST "List-Unsubscribe=One-Click" to the URL, without a session or CSRF header; the
// token in the path is the authorization. Idempotent.
func (m *Module) oneClickUnsubscribe(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || r.PostForm.Get("List-Unsubscribe") != "One-Click" {
		return kernel.Errorf(http.StatusBadRequest, "bad_request", "Expected the form body List-Unsubscribe=One-Click.")
	}
	id := m.subID("unsubscribe", r.PathValue("token"))
	if id == "" {
		return kernel.Errorf(http.StatusNotFound, "not_found", "This link is not valid (any more).")
	}
	if _, err := m.deleteSubscriber(r.Context(), id); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"message": "Unsubscribed."})
	return nil
}

// deleteSubscriber removes subscriber id and returns its page's title ("" when already gone).
func (m *Module) deleteSubscriber(ctx context.Context, id string) (string, error) {
	var title string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM uptime.status_subscribers s USING uptime.status_pages p
		WHERE s.id = $1 AND p.id = s.page_id RETURNING p.title`, id).Scan(&title)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("unsubscribe: %w", err)
	}
	return title, nil
}

type subscriberJSON struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Confirmed bool      `json:"confirmed"`
	CreatedAt time.Time `json:"createdAt"`
}

func (m *Module) listSubscribers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, email, confirmed_at IS NOT NULL, created_at FROM uptime.status_subscribers
		WHERE page_id = $1 ORDER BY created_at DESC LIMIT $2`, p.ID, maxSubscribers)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[subscriberJSON])
	if err != nil {
		return fmt.Errorf("list subscribers: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"subscribers": nonNil(list)})
	return nil
}

func (m *Module) removeSubscriber(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	sub := r.PathValue("sub")
	missing := kernel.Errorf(http.StatusNotFound, "not_found", "Subscriber not found.")
	if !uuidRe.MatchString(sub) {
		return missing
	}
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.status_subscribers WHERE id = $1 AND page_id = $2`, sub, p.ID)
	if err != nil {
		return fmt.Errorf("remove subscriber: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return missing
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_subscriber.removed", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_subscriber", TargetID: sub, Meta: map[string]any{"page": p.Slug}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var updateLabels = map[string]string{"investigating": "Investigating", "identified": "Identified", "monitoring": "Monitoring", "resolved": "Resolved", "update": "Update"}

// mailPost tells the page's subscribers about a post or post update (after its commit).
func (m *Module) mailPost(ctx context.Context, p pageJSON, title, status, body string) {
	if !p.Published || !p.Subscribe || !m.mailOn() {
		return
	}
	mp := mailPage{id: p.ID, title: p.Title, slug: p.Slug, domain: p.Domain}
	if !m.pageMailAllowed(p.ID) {
		return
	}
	subject := fmt.Sprintf("[%s] %s: %s", p.Title, cut(title, 120), updateLabels[status])
	text := fmt.Sprintf("%s\nStatus: %s\n\n%s\n", title, updateLabels[status], strings.TrimSpace(body))
	m.mailSubscribers(ctx, mp, subject, text)
}

// mailMaintenance announces a new scheduled maintenance window (its first occurrence) to the
// subscribers of the project's published pages that show an affected monitor (as inMaintenance
// covers them: every monitor, the listed ones, children of a listed group). Only title and times:
// a window's description is internal. A window already over mails nothing.
func (m *Module) mailMaintenance(ctx context.Context, projectID, title string, monitorIDs []string, start, end *time.Time) {
	if start == nil || end == nil || !end.After(time.Now()) || !m.mailOn() {
		return
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT p.id::text, p.title, p.slug, coalesce(p.domain, '') FROM uptime.status_pages p
		WHERE p.project_id = $1 AND p.published AND p.subscriptions AND EXISTS (SELECT 1 FROM uptime.status_page_monitors s
			JOIN uptime.monitors m ON m.id = s.monitor_id
			WHERE s.page_id = p.id AND (cardinality($2::uuid[]) = 0 OR m.id = ANY ($2::uuid[]) OR m.parent_id = ANY ($2::uuid[])))`, projectID, monitorIDs)
	pages, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (mailPage, error) {
		var p mailPage
		return p, r.Scan(&p.id, &p.title, &p.slug, &p.domain)
	})
	if err != nil {
		m.deps.Log.Error("uptime maintenance mail", "project", projectID, "err", err)
		return
	}
	const layout = "Mon, 2 Jan 2006 15:04 UTC"
	ends := "until further notice"
	if end.Year() < 9999 {
		ends = end.UTC().Format(layout)
	}
	text := "Scheduled maintenance: " + title + "\nStarts: " + start.UTC().Format(layout) + "\nEnds: " + ends + "\n"
	for _, p := range pages {
		if !m.pageMailAllowed(p.id) {
			continue
		}
		m.mailSubscribers(ctx, p, fmt.Sprintf("[%s] Scheduled maintenance: %s", p.title, cut(title, 120)), text)
	}
}

// pageMailAllowed counts one post, post update or maintenance mail round of a page; beyond
// pageMailsPerHour it refuses and logs once per window.
func (m *Module) pageMailAllowed(pageID string) bool {
	n := m.pageMails.take(pageID, time.Now())
	if n == pageMailsPerHour+1 {
		m.deps.Log.Warn("uptime subscriber mails rate limited", "page", pageID, "perHour", pageMailsPerHour)
	}
	return n <= pageMailsPerHour
}

// mailSubscribers sends one mail per confirmed subscriber in the background (enqueue only), each
// with its own unsubscribe link.
func (m *Module) mailSubscribers(ctx context.Context, p mailPage, subject, text string) {
	url := p.url(m)
	if url == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	m.wg.Go(func() {
		rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, email FROM uptime.status_subscribers WHERE page_id = $1 AND confirmed_at IS NOT NULL`, p.id)
		type sub struct{ id, email string }
		subs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (sub, error) {
			var s sub
			return s, r.Scan(&s.id, &s.email)
		})
		if err != nil {
			m.deps.Log.Error("uptime subscribers", "page", p.id, "err", err)
			return
		}
		for _, s := range subs {
			body := text + "\nStatus page: " + url + "\n\n--\nYou receive this because you subscribed to updates from " + p.title +
				".\nUnsubscribe: " + url + "?unsubscribe=" + m.subToken("unsubscribe", s.id) + "\n"
			if err := m.deps.Mail.Send(ctx, kernel.Mail{To: []string{s.email}, Subject: subject, Text: body, Tag: "uptime.status_update",
				Unsubscribe: p.oneClickURL(m, m.subToken("unsubscribe", s.id))}); err != nil {
				m.deps.Log.Error("uptime subscriber mail", "page", p.id, "subscriber", s.id, "err", err)
			}
		}
	})
}

var statusMailText = map[string]string{
	"operational":    "All systems operational",
	"degraded":       "Degraded performance",
	"partial_outage": "Partial outage",
	"major_outage":   "Major outage",
}

// statusMails mails page status changes to subscribers: the first round only records the
// status; then a change is mailed at most once per statusMailGap (a return to operational
// always). A throttled change is mailed later if it still holds. Maintenance is not mailed. The
// conditional update lets only one instance send. mail_status is kept current for every page,
// also without mail, subscribers or publication, so a page's first subscriber never gets a mail
// about an old change.
func (m *Module) statusMails(ctx context.Context) error {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT p.id::text, p.title, p.slug, coalesce(p.domain, ''), p.mail_status, p.mail_status_at,
			p.published AND p.subscriptions AND EXISTS (SELECT 1 FROM uptime.status_subscribers u WHERE u.page_id = p.id AND u.confirmed_at IS NOT NULL),
			count(*) FILTER (WHERE x.st = 'down'), count(*) FILTER (WHERE x.st = 'degraded'), count(*) FILTER (WHERE x.st = 'maintenance'), count(m.id)
		FROM uptime.status_pages p
		LEFT JOIN uptime.status_page_monitors s ON s.page_id = p.id
		LEFT JOIN uptime.monitors m ON m.id = s.monitor_id
		LEFT JOIN LATERAL (SELECT CASE WHEN m.paused THEN 'paused' WHEN `+inMaintenance+` THEN 'maintenance' ELSE m.status END AS st) x ON true
		GROUP BY p.id`)
	type pageState struct {
		p                     mailPage
		last                  *string
		mail                  bool
		lastAt                *time.Time
		down, degr, mt, total int
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pageState, error) {
		var s pageState
		return s, r.Scan(&s.p.id, &s.p.title, &s.p.slug, &s.p.domain, &s.last, &s.lastAt, &s.mail, &s.down, &s.degr, &s.mt, &s.total)
	})
	if err != nil {
		return fmt.Errorf("page statuses: %w", err)
	}
	for _, s := range list {
		st := overallStatus(s.down, s.degr, s.mt, s.total)
		if st == "maintenance" || (s.last != nil && *s.last == st) {
			continue
		}
		if s.mail && s.last != nil && st != "operational" && s.lastAt != nil && time.Since(*s.lastAt) < statusMailGap {
			continue
		}
		tag, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.status_pages SET mail_status = $2, mail_status_at = CASE WHEN $3 THEN now() END
			WHERE id = $1 AND mail_status IS NOT DISTINCT FROM $4`, s.p.id, st, s.last != nil, s.last)
		if err != nil {
			return fmt.Errorf("claim status mail: %w", err)
		}
		if tag.RowsAffected() == 0 || s.last == nil || !s.mail || !m.mailOn() {
			continue // another instance sent it, the baseline, or nobody to mail
		}
		text := statusMailText[st] + ".\n"
		if st != "operational" {
			text = statusMailText[st] + ": some services on this page are affected. Updates follow on the status page.\n"
		}
		m.mailSubscribers(ctx, s.p, fmt.Sprintf("[%s] %s", s.p.title, statusMailText[st]), text)
	}
	return nil
}

// Atom feed.

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
}

type atomText struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

type atomEntry struct {
	Title   string    `xml:"title"`
	ID      string    `xml:"id"`
	Updated string    `xml:"updated"`
	Link    *atomLink `xml:"link,omitempty"`
	Content atomText  `xml:"content"`
}

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Link    *atomLink   `xml:"link,omitempty"`
	Entries []atomEntry `xml:"entry"`
}

func (m *Module) feed(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var p mailPage
	var updated time.Time
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, title, slug, coalesce(domain, ''), updated_at FROM uptime.status_pages WHERE slug = $1 AND published`,
		r.PathValue("slug")).Scan(&p.id, &p.title, &p.slug, &p.domain, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return errPageMissing
	}
	if err != nil {
		return fmt.Errorf("find page: %w", err)
	}
	posts, err := m.posts(ctx, p.id, maxPagePosts, "")
	if err != nil {
		return err
	}
	f := atomFeed{Title: p.title, ID: "urn:uuid:" + p.id}
	var link *atomLink
	if u := p.url(m); u != "" {
		link = &atomLink{Href: u, Rel: "alternate"}
		f.Link = link
	}
	for _, post := range posts {
		var b strings.Builder
		last := post.CreatedAt
		for i := len(post.Updates) - 1; i >= 0; i-- { // newest first
			u := post.Updates[i]
			fmt.Fprintf(&b, "%s (%s): %s\n\n", updateLabels[u.Status], u.CreatedAt.UTC().Format(time.RFC1123), u.Body)
			if u.CreatedAt.After(last) {
				last = u.CreatedAt
			}
		}
		if last.After(updated) {
			updated = last
		}
		f.Entries = append(f.Entries, atomEntry{Title: post.Title, ID: "urn:uuid:" + post.ID, Updated: last.UTC().Format(time.RFC3339), Link: link,
			Content: atomText{Type: "text", Body: strings.TrimSpace(b.String())}})
	}
	f.Updated = updated.UTC().Format(time.RFC3339)
	out, err := xml.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("feed: %w", err)
	}
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(out)
	return nil
}
