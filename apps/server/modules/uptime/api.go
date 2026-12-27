// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Monitor API, org-wide (/api/v1/orgs/{org}/uptime/..., narrowed by ?project=). types.ts mirrors it.
//
//	GET    /monitors?type=&status=&q=&tag=   -> {monitors: Monitor[], counts}       uptime.monitors.view
//	POST   /monitors          MonitorInput    -> 201 {monitor}                       uptime.monitors.manage, audit uptime.monitor.created
//	       (MonitorInput.cloneFrom = a monitor ID: empty secrets and header values are taken from it)
//	POST   /monitors/test     MonitorInput+id -> {result}  (dry run, nothing stored)  uptime.monitors.manage
//	GET    /monitors/{id}                     -> {monitor, stats}                    uptime.monitors.view
//	PUT    /monitors/{id}     MonitorInput    -> {monitor}                           audit uptime.monitor.updated
//	DELETE /monitors/{id}                     -> 204                                 audit uptime.monitor.deleted
//	POST   /monitors/{id}/pause|resume        -> {monitor}                           audit uptime.monitor.paused|resumed
//	POST   /monitors/{id}/check               -> 202 (the scheduler runs it within a second)
//	GET    /monitors/{id}/results?status=&before=&from=&to= -> {results, nextCursor}  (keyset pagination, newest first)
//	GET    /monitors/{id}/chart?range=|from=&to=&max= -> {from, to, bucketSeconds, points}  (single checks or downsampled; see chart)
//	POST   /monitors/{id}/badge {enabled}     -> {monitor}                           audit uptime.monitor.badge_enabled|badge_disabled
//	GET    /monitors/{id}/pings?before=       -> {pings, nextCursor}  (heartbeats)
//	GET    /monitors/{id}/changes             -> {changes}  (content change monitors, newest first, see change.go)
//	GET    /cron/next?cron=&timezone=         -> {next}  (the next 3 times; the heartbeat form's preview)
//	more in api_org.go (bulk, import/export, tags)
//
// Writes need uptime.monitors.manage on the monitor's project; MonitorInput.project names it on create.
func (m *Module) registerAPI(r *kernel.Router) {
	const view, manage = "uptime.monitors.view", "uptime.monitors.manage"
	r.OrgWide("GET", "/monitors", view, m.listMonitors)
	r.OrgWide("POST", "/monitors", manage, m.createMonitor)
	r.OrgWide("POST", "/monitors/test", manage, m.testMonitor)
	r.OrgWide("GET", "/monitors/{id}", view, m.getMonitor)
	r.OrgWide("PUT", "/monitors/{id}", manage, m.updateMonitor)
	r.OrgWide("DELETE", "/monitors/{id}", manage, m.deleteMonitor)
	r.OrgWide("POST", "/monitors/{id}/pause", manage, m.pauseMonitor)
	r.OrgWide("POST", "/monitors/{id}/resume", manage, m.pauseMonitor)
	r.OrgWide("POST", "/monitors/{id}/check", manage, m.checkNow)
	r.OrgWide("GET", "/monitors/{id}/results", view, m.listResults)
	r.OrgWide("GET", "/monitors/{id}/chart", view, m.chart)
	r.OrgWide("POST", "/monitors/{id}/badge", manage, m.setBadge)
	r.OrgWide("GET", "/monitors/{id}/pings", view, m.listPings)
	r.OrgWide("GET", "/monitors/{id}/changes", view, m.listChanges)
	r.OrgWide("GET", "/cron/next", view, m.cronNext)
}

// cronNext answers GET /cron/next?cron=&timezone= with the next 3 times of a cron schedule
// (the heartbeat form's preview); 422 on cron or timezone like saving would.
func (m *Module) cronNext(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	tz, spec := cmp(q.Get("timezone"), "UTC"), q.Get("cron")
	if len(spec) > 200 {
		return kernel.Invalid(map[string]string{"cron": "must be at most 200 characters"})
	}
	c, err := parseCron(spec)
	if err != nil {
		return kernel.Invalid(map[string]string{"cron": err.Error()})
	}
	if len(tz) > 64 {
		return kernel.Invalid(map[string]string{"timezone": "must be an IANA time zone such as Europe/Vienna"})
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return kernel.Invalid(map[string]string{"timezone": "must be an IANA time zone such as Europe/Vienna"})
	}
	next := []time.Time{}
	for t := time.Now().In(loc); len(next) < 3; {
		if t = c.next(t); t.IsZero() {
			break
		}
		next = append(next, t)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"next": next})
	return nil
}

var (
	uuidRe            = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	errMonitorMissing = kernel.Errorf(http.StatusNotFound, "not_found", "Monitor not found.")
)

// pickProject resolves MonitorInput.project (a slug) among the projects the route allows.
func pickProject(ctx context.Context, slug string, bad map[string]string) kernel.Project {
	ps := kernel.ProjectsFrom(ctx)
	if slug == "" && len(ps) == 1 {
		return ps[0]
	}
	for _, p := range ps {
		if p.Slug == slug {
			return p
		}
	}
	if slug == "" {
		bad["project"] = "choose a project"
	} else {
		bad["project"] = "is not a project you can manage monitors in"
	}
	return kernel.Project{}
}

type dayJSON struct {
	Day      string   `json:"day"` // YYYY-MM-DD (UTC)
	Up       int      `json:"up"`
	Down     int      `json:"down"`
	Degraded int      `json:"degraded"`
	Uptime   *float64 `json:"uptime"` // percent; null without checks
}

type headerJSON struct {
	Name string `json:"name"`
	Set  bool   `json:"set"` // values are write-only
}

type tagJSON struct {
	Name  string `json:"name"`
	Color string `json:"color"` // #rrggbb
}

// beatJSON is one recent check for the list's heartbeat bar.
type beatJSON struct {
	T   time.Time `json:"t"`
	S   string    `json:"s"` // up | down | degraded
	Ms  *int      `json:"ms"`
	Msg string    `json:"msg,omitempty"`
}

type monitorJSON struct {
	ID             string          `json:"id"`
	Project        string          `json:"project"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Type           string          `json:"type"`
	Target         string          `json:"target"`
	Config         config          `json:"config"` // secrets and header values blanked
	Headers        []headerJSON    `json:"headers"`
	Secrets        map[string]bool `json:"secrets"` // which secret config fields are stored
	ParentID       *string         `json:"parentId"`
	Tags           []tagJSON       `json:"tags"`
	Interval       int             `json:"interval"`
	Timeout        int             `json:"timeout"`
	Retries        int             `json:"retries"`
	RetryInterval  int             `json:"retryInterval"`
	ResendEvery    int             `json:"resendEvery"`
	UpsideDown     bool            `json:"upsideDown"`
	NotifyMode     string          `json:"notifyMode"`                  // default | add | only | none
	ChannelIDs     []string        `json:"channelIds"`                  // the monitor's own channels (add, only)
	Effective      *effectiveJSON  `json:"effectiveChannels,omitempty"` // detail: who gets the alerts
	Paused         bool            `json:"paused"`
	Status         string          `json:"status"` // pending | up | down | degraded
	StatusSince    time.Time       `json:"statusSince"`
	InMaintenance  bool            `json:"inMaintenance"`
	LastCheckAt    *time.Time      `json:"lastCheckAt"`
	LastResponseMs *int            `json:"lastResponseMs"`
	LastMessage    string          `json:"lastMessage"`
	TLSExpiresAt   *time.Time      `json:"tlsExpiresAt"`
	TLS            *tlsInfo        `json:"tlsInfo"`
	TLSFindings    []tlsFinding    `json:"tlsFindings,omitempty"` // tlsfindings.go, judged at read time
	PushPath       string          `json:"pushPath,omitempty"`    // heartbeat: path of the push URL
	PushToken      string          `json:"pushToken,omitempty"`
	KumaPushPath   string          `json:"kumaPushPath,omitempty"` // heartbeat imported from Uptime Kuma with its token: /api/push/{token}
	BadgeToken     string          `json:"badgeToken,omitempty"`   // public badges at /api/v1/uptime/badge/{token}/...
	LastPingAt     *time.Time      `json:"lastPingAt"`
	NextCheckAt    time.Time       `json:"nextCheckAt"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	// List and detail extras.
	Uptime24h *float64   `json:"uptime24h"`
	Beats     []beatJSON `json:"beats,omitempty"` // list: the last 50 checks, oldest first
	Days      []dayJSON  `json:"days,omitempty"`  // detail: 90 days, oldest first
}

const monitorJSONCols = monitorCols + `, m.paused, m.status, m.status_since, m.last_check_at, m.last_response_ms, m.last_message,
	m.tls_expires_at, m.heartbeat_token, m.last_ping_at, m.next_check_at, m.created_at, m.updated_at, m.description, m.tags,
	coalesce(m.badge_token, ''), m.tls_info, ` + inMaintenance

func scanMonitor(row pgx.CollectableRow) (monitorJSON, error) {
	var mon monitor
	var j monitorJSON
	var token *string
	var tags []string
	err := row.Scan(append(monitorPtrs(&mon), &j.Paused, &j.Status, &j.StatusSince, &j.LastCheckAt, &j.LastResponseMs, &j.LastMessage,
		&j.TLSExpiresAt, &token, &j.LastPingAt, &j.NextCheckAt, &j.CreatedAt, &j.UpdatedAt, &j.Description, &tags, &j.BadgeToken, &j.TLS, &j.InMaintenance)...)
	j.ID, j.Project, j.Name, j.Type, j.Interval, j.Timeout, j.Retries = mon.ID, mon.ProjectID, mon.Name, mon.Type, mon.Interval, mon.Timeout, mon.Retries
	j.RetryInterval, j.ResendEvery, j.UpsideDown, j.ParentID, j.ChannelIDs, j.NotifyMode = mon.RetryInterval, mon.ResendEvery, mon.UpsideDown, mon.ParentID, nonNil(mon.ChannelIDs), mon.NotifyMode
	j.Target = target(mon)
	j.Headers = []headerJSON{}
	for _, h := range mon.Config.Headers {
		j.Headers = append(j.Headers, headerJSON{Name: h.Name, Set: true})
	}
	mon.Config.Headers = nil
	j.Secrets = map[string]bool{}
	for name, v := range secretFields(&mon.Config) {
		if *v != "" {
			j.Secrets[name] = true
		}
		*v = ""
	}
	j.Config = mon.Config
	j.TLSFindings = tlsFindings(j.TLS, mon.Config.WarnDays, time.Now())
	j.Tags = make([]tagJSON, len(tags))
	for i, t := range tags {
		j.Tags[i] = tagJSON{Name: t}
	}
	if token != nil {
		j.PushPath, j.PushToken = "/api/v1/uptime/heartbeat/"+*token, *token
		if !ownTokenRe.MatchString(*token) {
			j.KumaPushPath = "/api/push/" + *token
		}
	}
	return j, err
}

// loadMonitors returns the monitors matching where (with args from $2 on) in the route's projects.
func (m *Module) loadMonitors(ctx context.Context, where string, args ...any) ([]monitorJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+monitorJSONCols+` FROM uptime.monitors m WHERE m.project_id = ANY($1)`+where+` ORDER BY lower(m.name), m.id`,
		append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, scanMonitor)
	if err != nil {
		return nil, fmt.Errorf("load monitors: %w", err)
	}
	colors, err := m.tagColors(ctx)
	if err != nil {
		return nil, err
	}
	// The push URL is a write credential (it can report the job up or down, without signing in):
	// only for those who manage the monitor.
	manage := map[string]bool{}
	if pr, ok := kernel.PrincipalFrom(ctx); ok && m.tenancy != nil && slices.ContainsFunc(list, func(j monitorJSON) bool { return j.PushToken != "" }) {
		projects, err := m.tenancy.ProjectsWith(ctx, pr, "uptime.monitors.manage", kernel.OrgFrom(ctx))
		if err != nil {
			return nil, fmt.Errorf("managed projects: %w", err)
		}
		for _, p := range projects {
			manage[p.ID] = true
		}
	}
	slugs := kernel.ProjectSlugs(ctx)
	for i := range list {
		if !manage[list[i].Project] {
			list[i].PushPath, list[i].PushToken, list[i].KumaPushPath = "", "", ""
		}
		list[i].Project = slugs[list[i].Project]
		for j := range list[i].Tags {
			list[i].Tags[j].Color = colorOf(colors, list[i].Tags[j].Name)
		}
	}
	return list, nil
}

func (m *Module) loadMonitor(ctx context.Context, id string) (monitorJSON, error) {
	if !uuidRe.MatchString(id) {
		return monitorJSON{}, errMonitorMissing
	}
	list, err := m.loadMonitors(ctx, ` AND m.id = $2`, id)
	if err != nil {
		return monitorJSON{}, err
	}
	if len(list) == 0 {
		return monitorJSON{}, errMonitorMissing
	}
	return list[0], nil
}

// days returns per-monitor daily rows for the last n UTC days (oldest first, gaps filled).
func (m *Module) days(ctx context.Context, ids []string, n int) (map[string][]dayJSON, error) {
	from := day(time.Now()).AddDate(0, 0, -(n - 1))
	rows, _ := m.deps.Pool.Query(ctx, `SELECT monitor_id::text, day, up, down, degraded FROM uptime.daily_stats
		WHERE monitor_id = ANY($1) AND day >= $2`, ids, from)
	type rec struct {
		id                 string
		d                  time.Time
		up, down, degraded int
	}
	got := map[string]map[string]rec{}
	for rows.Next() {
		var x rec
		if err := rows.Scan(&x.id, &x.d, &x.up, &x.down, &x.degraded); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan days: %w", err)
		}
		if got[x.id] == nil {
			got[x.id] = map[string]rec{}
		}
		got[x.id][x.d.Format(time.DateOnly)] = x
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load days: %w", err)
	}
	out := map[string][]dayJSON{}
	for _, id := range ids {
		list := make([]dayJSON, n)
		for i := range n {
			key := from.AddDate(0, 0, i).Format(time.DateOnly)
			x := got[id][key]
			list[i] = dayJSON{Day: key, Up: x.up, Down: x.down, Degraded: x.degraded, Uptime: pct(x.up+x.degraded, x.up+x.down+x.degraded)}
		}
		out[id] = list
	}
	return out, nil
}

func pct(ok, total int) *float64 {
	if total == 0 {
		return nil
	}
	v := float64(ok) * 100 / float64(total)
	return &v
}

func (m *Module) listMonitors(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	where, args := "", []any{}
	if t := q.Get("type"); t != "" {
		args = append(args, t)
		where += fmt.Sprintf(" AND m.type = $%d", len(args)+1)
	} else if q.Get("kind") == "checks" {
		where += " AND m.type <> 'heartbeat'"
	}
	for _, t := range q["tag"] {
		args = append(args, t)
		where += fmt.Sprintf(" AND $%d = ANY (m.tags)", len(args)+1)
	}
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		args = append(args, db.Contains(s))
		where += fmt.Sprintf(` AND (m.name ILIKE $%[1]d OR m.description ILIKE $%[1]d OR m.config->>'url' ILIKE $%[1]d OR m.config->>'host' ILIKE $%[1]d
			OR array_to_string(m.tags, ' ') ILIKE $%[1]d)`, len(args)+1)
	}
	all, err := m.loadMonitors(ctx, where, args...)
	if err != nil {
		return err
	}
	counts := map[string]int{"up": 0, "down": 0, "degraded": 0, "pending": 0, "paused": 0, "maintenance": 0}
	status := q.Get("status")
	list := all[:0:0]
	for _, mo := range all {
		s := mo.Status
		if mo.Paused {
			s = "paused"
		}
		counts[s]++
		if mo.InMaintenance {
			counts["maintenance"]++
		}
		if status == "" || status == s || status == "maintenance" && mo.InMaintenance {
			list = append(list, mo)
		}
	}
	if err := m.addListExtras(ctx, list); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitors": nonNil(list), "counts": counts})
	return nil
}

const beatsInList = 50

// addListExtras adds the 24h uptime and the last checks (heartbeat bar) to each monitor.
func (m *Module) addListExtras(ctx context.Context, list []monitorJSON) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]string, len(list))
	for i, mo := range list {
		ids[i] = mo.ID
	}
	type agg struct {
		ok, total int
		beats     []beatJSON
	}
	counts, err := m.counts24h(ctx, ids)
	if err != nil {
		return err
	}
	stats := map[string]*agg{}
	for id, n := range counts {
		stats[id] = &agg{ok: n.ok, total: n.total}
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT x.id::text, b.checked_at, b.status, b.response_ms, left(coalesce(b.message, ''), 160)
		FROM unnest($1::uuid[]) AS x(id)
		CROSS JOIN LATERAL (SELECT checked_at, status, response_ms, message FROM uptime.check_results
			WHERE monitor_id = x.id AND checked_at > now() - make_interval(days => $2) ORDER BY checked_at DESC LIMIT `+strconv.Itoa(beatsInList)+`) b
		ORDER BY 1, 2`, ids, m.retention.Get()+1)
	for rows.Next() {
		var id string
		var b beatJSON
		var st int
		if err := rows.Scan(&id, &b.T, &st, &b.Ms, &b.Msg); err != nil {
			rows.Close()
			return fmt.Errorf("scan beats: %w", err)
		}
		b.S = statusCode[st]
		if a := stats[id]; a != nil {
			a.beats = append(a.beats, b)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list beats: %w", err)
	}
	for i := range list {
		if a := stats[list[i].ID]; a != nil {
			list[i].Uptime24h, list[i].Beats = pct(a.ok, a.total), nonNil(a.beats)
		}
	}
	return nil
}

type statsJSON struct {
	Uptime map[string]*float64 `json:"uptime"` // "24h", "7d", "30d", "90d", "1y": percent or null
	AvgMs  *int                `json:"avgMs"`  // last 24h
	MinMs  *int                `json:"minMs"`
	MaxMs  *int                `json:"maxMs"`
	P50Ms  *int                `json:"p50Ms"`
	P95Ms  *int                `json:"p95Ms"`
	P99Ms  *int                `json:"p99Ms"`
	Checks int                 `json:"checks"` // last 24h
}

func (m *Module) getMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.loadMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	days, err := m.days(ctx, []string{mo.ID}, 365)
	if err != nil {
		return err
	}
	year := days[mo.ID]
	mo.Days = year[365-90:]
	st := statsJSON{Uptime: map[string]*float64{}}
	var ok, total int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status <> 0)::int, count(*)::int, avg(response_ms)::int,
			min(response_ms), max(response_ms),
			percentile_disc(0.5) WITHIN GROUP (ORDER BY response_ms), percentile_disc(0.95) WITHIN GROUP (ORDER BY response_ms),
			percentile_disc(0.99) WITHIN GROUP (ORDER BY response_ms)
		FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > now() - interval '24 hours'`, mo.ID).
		Scan(&ok, &total, &st.AvgMs, &st.MinMs, &st.MaxMs, &st.P50Ms, &st.P95Ms, &st.P99Ms); err != nil {
		return fmt.Errorf("monitor stats: %w", err)
	}
	st.Checks = total
	st.Uptime["24h"] = pct(ok, total)
	mo.Uptime24h = st.Uptime["24h"]
	var mon monitor
	mon.ChannelIDs, mon.NotifyMode = mo.ChannelIDs, mo.NotifyMode
	rule, source, err := m.defaultRule(ctx, kernel.OrgFrom(ctx).ID, projectIDOf(ctx, mo.Project))
	if err != nil {
		return err
	}
	mo.Effective = &effectiveJSON{Source: source, Defaults: rule.ChannelIDs, Channels: effectiveChannels(rule.ChannelIDs, mon)}
	for key, n := range map[string]int{"7d": 7, "30d": 30, "90d": 90, "1y": 365} {
		var good, all int
		for _, d := range year[365-n:] {
			good, all = good+d.Up+d.Degraded, all+d.Up+d.Down+d.Degraded
		}
		st.Uptime[key] = pct(good, all)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": mo, "stats": st})
	return nil
}

// monitorInput is the body of POST/PUT /monitors (and /monitors/test with id).
type monitorInput struct {
	ID            string      `json:"id"`        // /monitors/test only: reuse this monitor's stored secrets
	CloneFrom     string      `json:"cloneFrom"` // create only: reuse this monitor's stored secrets
	Project       string      `json:"project"`   // create: the project's slug
	Name          string      `json:"name"`
	Description   string      `json:"description"`
	Type          string      `json:"type"`
	Config        inputConfig `json:"config"` // an empty secret or header value keeps the stored one
	ParentID      *string     `json:"parentId"`
	Tags          []tagJSON   `json:"tags"`
	Interval      int         `json:"interval"`
	Timeout       int         `json:"timeout"`
	Retries       int         `json:"retries"`
	RetryInterval int         `json:"retryInterval"`
	ResendEvery   int         `json:"resendEvery"`
	UpsideDown    bool        `json:"upsideDown"`
	NotifyMode    string      `json:"notifyMode"` // "" = default
	ChannelIDs    []string    `json:"channelIds"` // the monitor's own channels (add, only)

	// Import only: a missing required secret (bearer token, client key, connection string, header
	// value) is no error; its field is appended here and the monitor is created paused.
	missing *[]string
}

// inputConfig is config as a request sends it: an absent followRedirects means true for a new
// monitor, as in the form, and unchanged on update (stored configs omit false; imports of export
// files set it explicitly).
type inputConfig struct {
	config
	FollowRedirects *bool `json:"followRedirects"`
}

var (
	types       = []string{"http", "tcp", "dns", "tls", "heartbeat", "ping", "grpc", "websocket", "postgres", "mysql", "redis", "smtp", "group", "change"}
	methods     = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	recordTypes = []string{"A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV"}
	jsonOps     = []string{"", "==", "!=", "<", "<=", ">", ">=", "contains"}
	headerRe    = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,100}$")
	codeRe      = regexp.MustCompile(`^([1-5]\d\d)(?:-([1-5]\d\d))?$`)
	hostRe      = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
	colorRe     = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

const maxMonitors = 1000 // per project

// checkHost validates a host name or IP literal; without the private opt-in only public targets.
func (m *Module) checkHost(bad map[string]string, field, host string) {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	ip, ipErr := netip.ParseAddr(strings.Trim(h, "[]"))
	switch {
	case h == "":
		bad[field] = "is required"
	case ipErr != nil && !hostRe.MatchString(h):
		bad[field] = "must be a host name or IP address"
	case m.checks.allowPrivate:
	case h == "localhost" || strings.HasSuffix(h, ".localhost") || ipErr == nil && safehttp.Blocked(ip):
		bad[field] = "must be a public address (an admin can allow private targets with PULSEWARD_UPTIME_ALLOW_PRIVATE)"
	}
}

func checkPort(bad map[string]string, port int) {
	if port < 1 || port > 65535 {
		bad["config.port"] = "must be between 1 and 65535"
	}
}

func checkRange(bad map[string]string, field string, v, lo, hi int, msg string) {
	if v < lo || v > hi {
		bad[field] = msg
	}
}

func oneLine(bad map[string]string, field, v string, n int) {
	if strings.ContainsAny(v, "\r\n") || len(v) > n {
		bad[field] = fmt.Sprintf("must be one line of at most %d characters", n)
	}
}

// validate checks in and returns the monitor to store; cur is the stored monitor on update (or the
// clone source / test subject): empty secret and header values are taken from it. Secret values
// come back sealed.
func (m *Module) validate(ctx context.Context, in monitorInput, cur *monitor) (monitor, map[string]string, error) {
	bad := map[string]string{}
	out := monitor{Name: strings.TrimSpace(in.Name), Type: in.Type, Interval: in.Interval, Timeout: in.Timeout, Retries: in.Retries,
		RetryInterval: in.RetryInterval, ResendEvery: in.ResendEvery, UpsideDown: in.UpsideDown, ParentID: in.ParentID, NotifyMode: cmp(in.NotifyMode, "default")}
	checkName(bad, "name", out.Name, 100)
	if cur != nil && in.Type != cur.Type {
		bad["type"] = "cannot change; create a new monitor"
	} else if !slices.Contains(types, in.Type) {
		bad["type"] = "must be one of " + strings.Join(types, ", ")
	}
	checkRange(bad, "retries", out.Retries, 0, 10, "must be between 0 and 10")
	if out.RetryInterval != 0 {
		checkRange(bad, "retryInterval", out.RetryInterval, 20, 86400, "must be 0 (automatic) or between 20 and 86400 seconds")
	}
	checkRange(bad, "resendEvery", out.ResendEvery, 0, 1000, "must be between 0 (off) and 1000 checks")
	if len(in.Description) > 2000 {
		bad["description"] = "must be at most 2000 characters"
	}
	if !slices.Contains([]string{"default", "add", "only", "none"}, out.NotifyMode) {
		bad["notifyMode"] = "must be default, add, only or none"
	}
	if out.NotifyMode == "add" || out.NotifyMode == "only" {
		out.ChannelIDs = slices.Compact(slices.Sorted(slices.Values(nonNil(in.ChannelIDs))))
		if len(out.ChannelIDs) == 0 {
			bad["channelIds"] = "choose at least one channel"
		}
		if err := m.checkChannels(ctx, out.ChannelIDs, bad); err != nil {
			return out, bad, err
		}
	}
	c, cfg := in.Config.config, config{}
	// Stored secrets and header values are only reused for the same destination: pointing a monitor
	// (or a copy or a test run) elsewhere must not send them to a new server.
	reuse := cur != nil && (originOf(cur.Type, cur.Config) == originOf(in.Type, c) || slices.Contains([]string{"postgres", "mysql", "redis"}, in.Type) && c.ConnectionString == "")
	// keep returns the stored sealed value of a secret field (update, clone, test) or "".
	keep := func(name string) string {
		if !reuse {
			return ""
		}
		cc := cur.Config
		return *secretFields(&cc)[name]
	}
	// secret seals a new value or keeps the stored one; required fails when neither exists.
	secret := func(name, v string, required bool) (string, error) {
		if v == "" {
			if cur != nil && !reuse {
				if cc := cur.Config; *secretFields(&cc)[name] != "" {
					bad["config."+name] = "enter it again: the destination changed"
					return "", nil
				}
			}
			if k := keep(name); k != "" || !required {
				return k, nil
			}
			if in.missing != nil {
				*in.missing = append(*in.missing, "config."+name)
				return "", nil
			}
			bad["config."+name] = "is required"
			return "", nil
		}
		if len(v) > 20000 {
			bad["config."+name] = "is too long"
			return "", nil
		}
		return m.sealer.Seal(v)
	}
	switch in.Type {
	case "heartbeat":
		out.Timeout = 1
		cfg.GraceS = c.GraceS
		checkRange(bad, "config.graceSeconds", c.GraceS, 0, 86400, "must be between 0 and 86400")
		if c.Cron = strings.TrimSpace(c.Cron); c.Cron != "" {
			out.Interval = 0
			if _, err := parseCron(c.Cron); err != nil {
				bad["config.cron"] = err.Error()
			}
			cfg.Cron, cfg.Timezone = c.Cron, cmp(strings.TrimSpace(c.Timezone), "UTC")
			if _, err := time.LoadLocation(cfg.Timezone); err != nil || len(cfg.Timezone) > 64 {
				bad["config.timezone"] = "must be an IANA time zone such as Europe/Vienna"
			}
		} else if out.Interval < 60 || out.Interval > 30*86400 {
			bad["interval"] = "must be between 60 seconds and 30 days, or set a cron schedule"
		}
	case "group":
		out.Interval, out.Timeout, out.Retries, out.UpsideDown = 60, 1, 0, false
	default:
		if out.Interval == 0 {
			out.Interval = 60
		}
		if out.Timeout == 0 {
			out.Timeout = min(10, out.Interval)
		}
		checkRange(bad, "interval", out.Interval, 20, 86400, "must be between 20 and 86400 seconds")
		if out.Timeout < 1 || out.Timeout > int(maxTimeout.Seconds()) {
			bad["timeout"] = fmt.Sprintf("must be between 1 and %d seconds", int(maxTimeout.Seconds()))
		} else if out.Timeout > out.Interval {
			bad["timeout"] = "must not be longer than the interval"
		}
		cfg.MaxResponseMs = c.MaxResponseMs
		checkRange(bad, "config.maxResponseMs", c.MaxResponseMs, 0, 60000, "must be between 0 (off) and 60000")
		if !slices.Contains([]string{"", "4", "6"}, c.IPFamily) {
			bad["config.ipFamily"] = "must be empty (any), 4 or 6"
		}
		cfg.IPFamily = c.IPFamily
	}
	// Certificate options of the types that speak TLS.
	tlsTypes := []string{"http", "change", "websocket", "tls", "grpc", "smtp", "redis"}
	if slices.Contains(tlsTypes, in.Type) {
		cfg.IgnoreTLS, cfg.WarnDays = c.IgnoreTLS, c.WarnDays
		if in.Type == "tls" {
			cfg.WarnDays = cmpInt(c.WarnDays, 14)
		}
		checkRange(bad, "config.warnDays", cfg.WarnDays, 0, 365, "must be between 0 (off) and 365")
	}
	var err error
	switch in.Type {
	case "http", "websocket", "change":
		cfg.URL = strings.TrimSpace(c.URL)
		check := cfg.URL
		if in.Type == "websocket" {
			if !strings.HasPrefix(check, "ws://") && !strings.HasPrefix(check, "wss://") {
				bad["config.url"] = "must be a ws:// or wss:// URL"
			}
			check = strings.Replace(strings.Replace(check, "wss://", "https://", 1), "ws://", "http://", 1)
		}
		if e := m.checkURL(check); e != "" && bad["config.url"] == "" {
			bad["config.url"] = e
		}
		oneLine(bad, "config.userAgent", c.UserAgent, 200)
		cfg.UserAgent = strings.TrimSpace(c.UserAgent)
		if cfg.Headers, err = m.validHeaders(c.Headers, map[bool]*monitor{true: cur}[reuse], bad, in.missing); err != nil {
			return out, bad, err
		}
		if in.Type == "websocket" {
			break
		}
		cfg.Method = cmp(strings.ToUpper(c.Method), "GET")
		if !slices.Contains(methods, cfg.Method) {
			bad["config.method"] = "must be one of " + strings.Join(methods, ", ")
		}
		if len(c.Body) > 10000 {
			bad["config.body"] = "must be at most 10000 characters"
		} else if c.Body != "" && (cfg.Method == "GET" || cfg.Method == "HEAD") {
			bad["config.body"] = "is only sent with POST, PUT, PATCH, DELETE or OPTIONS"
		}
		cfg.Body = c.Body
		if len(c.StatusCodes) > 10 {
			bad["config.statusCodes"] = "at most 10 entries"
		}
		for _, s := range c.StatusCodes {
			s = strings.TrimSpace(s)
			g := codeRe.FindStringSubmatch(s)
			if g == nil || g[2] != "" && g[2] < g[1] {
				bad["config.statusCodes"] = fmt.Sprintf("%q is not a status code or range such as 200-299", s)
				break
			}
			cfg.StatusCodes = append(cfg.StatusCodes, s)
		}
		cfg.Keyword, cfg.KeywordAbsent, cfg.KeywordIgnoreCase = c.Keyword, c.KeywordAbsent && c.Keyword != "", c.KeywordIgnoreCase && c.Keyword != ""
		if len(c.Keyword) > 500 {
			bad["config.keyword"] = "must be at most 500 characters"
		}
		cfg.JSONPath, cfg.JSONExpected, cfg.JSONOp = strings.TrimSpace(c.JSONPath), c.JSONExpected, c.JSONOp
		if len(cfg.JSONPath) > 200 {
			bad["config.jsonPath"] = "must be at most 200 characters"
		}
		if !slices.Contains(jsonOps, c.JSONOp) {
			bad["config.jsonOp"] = "must be ==, !=, <, <=, >, >= or contains"
		}
		if len(cfg.JSONExpected) > 500 {
			bad["config.jsonExpected"] = "must be at most 500 characters"
		} else if cfg.JSONExpected != "" && cfg.JSONPath == "" {
			bad["config.jsonPath"] = "is required with an expected value"
		}
		if slices.Contains([]string{"<", "<=", ">", ">="}, c.JSONOp) {
			if _, err := strconv.ParseFloat(c.JSONExpected, 64); err != nil {
				bad["config.jsonExpected"] = "must be a number for " + c.JSONOp
			}
		}
		if in.Type == "change" {
			validIgnore(bad, c.Ignore)
			cfg.Ignore = c.Ignore
		}
		// Absent: on for a new monitor, unchanged on update (a GET omits false, so GET + PUT keeps it).
		cfg.FollowRedirects, cfg.MaxRedirects = cur == nil || cur.Config.FollowRedirects, c.MaxRedirects
		if in.Config.FollowRedirects != nil {
			cfg.FollowRedirects = *in.Config.FollowRedirects
		}
		if cfg.FollowRedirects {
			cfg.MaxRedirects = cmpInt(c.MaxRedirects, 10)
		}
		checkRange(bad, "config.maxRedirects", cfg.MaxRedirects, 0, 20, "must be between 0 and 20")
		cfg.AuthMethod = c.AuthMethod
		switch c.AuthMethod {
		case "":
		case "basic":
			cfg.BasicUser = strings.TrimSpace(c.BasicUser)
			oneLine(bad, "config.basicUser", cfg.BasicUser, 200)
			if cfg.BasicUser == "" {
				bad["config.basicUser"] = "is required"
			}
			if cfg.BasicPass, err = secret("basicPass", c.BasicPass, false); err != nil {
				return out, bad, errNoKey
			}
		case "bearer":
			oneLine(bad, "config.bearerToken", c.BearerToken, 4000)
			if cfg.BearerToken, err = secret("bearerToken", c.BearerToken, true); err != nil {
				return out, bad, errNoKey
			}
		default:
			bad["config.authMethod"] = "must be empty, basic or bearer"
		}
		if cfg.ClientCert = strings.TrimSpace(c.ClientCert); cfg.ClientCert != "" {
			if len(cfg.ClientCert) > 20000 {
				bad["config.clientCert"] = "is too long"
			}
			if c.ClientKey != "" {
				if _, err := tls.X509KeyPair([]byte(cfg.ClientCert), []byte(c.ClientKey)); err != nil {
					bad["config.clientKey"] = "does not match the certificate (PEM certificate and private key expected)"
				}
			}
			if cfg.ClientKey, err = secret("clientKey", c.ClientKey, true); err != nil {
				return out, bad, errNoKey
			}
		}
	case "tcp", "tls", "ping", "grpc", "smtp":
		cfg.Host = strings.TrimSpace(c.Host)
		m.checkHost(bad, "config.host", cfg.Host)
		cfg.Port = c.Port
		switch in.Type {
		case "tls":
			cfg.Port = cmpInt(c.Port, 443)
		case "smtp":
			cfg.Security = cmp(c.Security, "starttls")
			if !slices.Contains([]string{"starttls", "tls", "none"}, cfg.Security) {
				bad["config.security"] = "must be starttls, tls or none"
			}
			cfg.Port = cmpInt(c.Port, map[string]int{"tls": 465, "starttls": 587, "none": 25}[cfg.Security])
		case "grpc":
			cfg.Service, cfg.UseTLS = strings.TrimSpace(c.Service), c.UseTLS
			oneLine(bad, "config.service", cfg.Service, 200)
		case "ping":
			cfg.Port = 0
			cfg.Count = cmpInt(c.Count, 3)
			checkRange(bad, "config.count", cfg.Count, 1, 10, "must be between 1 and 10")
		}
		if in.Type != "ping" {
			checkPort(bad, cfg.Port)
		}
	case "dns":
		cfg.Host = strings.TrimSpace(c.Host)
		if !hostRe.MatchString(strings.TrimSuffix(cfg.Host, ".")) {
			bad["config.host"] = "must be a domain name such as example.com"
		}
		cfg.RecordType = cmp(strings.ToUpper(c.RecordType), "A")
		if !slices.Contains(recordTypes, cfg.RecordType) {
			bad["config.recordType"] = "must be one of " + strings.Join(recordTypes, ", ")
		}
		cfg.Expected = strings.TrimSpace(c.Expected)
		if len(cfg.Expected) > 500 {
			bad["config.expected"] = "must be at most 500 characters"
		}
		if cfg.Resolver = strings.TrimSpace(c.Resolver); cfg.Resolver != "" {
			host := cfg.Resolver
			if ap, err := netip.ParseAddrPort(host); err == nil {
				host = ap.Addr().String()
			}
			if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err != nil {
				bad["config.resolver"] = "must be an IP address, optionally with a port (1.1.1.1 or 1.1.1.1:53)"
			} else {
				m.checkHost(bad, "config.resolver", host)
			}
		}
	case "postgres", "mysql", "redis":
		if c.ConnectionString != "" {
			_, host, port, err := parseConn(in.Type, c.ConnectionString)
			if err != nil {
				bad["config.connectionString"] = err.Error()
			} else {
				cfg.Host, cfg.Port = host, port
				m.checkHost(bad, "config.connectionString", host)
			}
		} else if cur != nil {
			cfg.Host, cfg.Port = cur.Config.Host, cur.Config.Port
		}
		cfg.AllowInsecureAuth = in.Type == "mysql" && c.AllowInsecureAuth
		if bad["config.connectionString"] == "" {
			if cfg.ConnectionString, err = secret("connectionString", c.ConnectionString, true); err != nil {
				return out, bad, errNoKey
			}
		}
	}
	out.Config = cfg
	return out, bad, nil
}

// validHeaders validates request headers; an empty value keeps the stored value of that name.
// With missing (import), a header without a value is left out and named there instead.
func (m *Module) validHeaders(in []header, cur *monitor, bad map[string]string, missing *[]string) ([]header, error) {
	if len(in) > 20 {
		bad["config.headers"] = "at most 20 headers"
	}
	var out []header
	for i, h := range in {
		f := fmt.Sprintf("config.headers.%d.", i)
		h.Name = strings.TrimSpace(h.Name)
		if !headerRe.MatchString(h.Name) {
			bad[f+"name"] = "must be a header name such as Authorization"
			continue
		}
		switch {
		case strings.ContainsAny(h.Value, "\r\n") || len(h.Value) > 2000:
			bad[f+"value"] = "must be one line of at most 2000 characters"
		case h.Value == "":
			var keep *header
			if cur != nil {
				if j := slices.IndexFunc(cur.Config.Headers, func(x header) bool { return strings.EqualFold(x.Name, h.Name) }); j >= 0 {
					keep = &cur.Config.Headers[j]
				}
			}
			switch {
			case keep == nil && missing != nil:
				*missing = append(*missing, "header "+h.Name)
			case keep == nil:
				bad[f+"value"] = "is required (stored values are only kept for the same destination)"
			default:
				out = append(out, header{Name: h.Name, Value: keep.Value})
			}
		default:
			sealed, err := m.sealer.Seal(h.Value)
			if err != nil {
				return nil, errNoKey
			}
			out = append(out, header{Name: h.Name, Value: sealed})
		}
	}
	return out, nil
}

// validTags normalises tags (trimmed, unique ignoring case, at most 20) and their colours.
func validTags(in []tagJSON, bad map[string]string) []tagJSON {
	if len(in) > 20 {
		bad["tags"] = "at most 20 tags"
	}
	var out []tagJSON
	for _, t := range in {
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" || len(t.Name) > 50 || strings.ContainsAny(t.Name, ",\r\n") {
			bad["tags"] = "tags need 1 to 50 characters and no commas"
			continue
		}
		if t.Color != "" && !colorRe.MatchString(t.Color) {
			bad["tags"] = "colours must be #rrggbb"
		}
		if !slices.ContainsFunc(out, func(x tagJSON) bool { return strings.EqualFold(x.Name, t.Name) }) {
			out = append(out, t)
		}
	}
	return out
}

// checkParent validates a parent group: a group monitor of the same project, no cycles, at most
// maxDepth levels.
func (m *Module) checkParent(ctx context.Context, bad map[string]string, parent *string, projectID, selfID string) error {
	if parent == nil {
		return nil
	}
	if !uuidRe.MatchString(*parent) || *parent == selfID {
		bad["parentId"] = "must be another group monitor"
		return nil
	}
	id := *parent
	for depth := 1; ; depth++ {
		var typ, proj string
		var next *string
		err := m.deps.Pool.QueryRow(ctx, `SELECT type, project_id::text, parent_id::text FROM uptime.monitors WHERE id = $1`, id).Scan(&typ, &proj, &next)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && (typ != "group" || proj != projectID) {
			bad["parentId"] = "must be a group monitor of the same project"
			return nil
		}
		if err != nil {
			return fmt.Errorf("check parent: %w", err)
		}
		if next == nil {
			return nil
		}
		if *next == selfID || depth >= maxDepth {
			bad["parentId"] = fmt.Sprintf("groups cannot contain themselves or nest deeper than %d levels", maxDepth)
			return nil
		}
		id = *next
	}
}

func (m *Module) checkURL(raw string) string {
	if raw == "" {
		return "is required"
	}
	if len(raw) > 2048 {
		return "must be at most 2048 characters"
	}
	if !m.checks.allowPrivate {
		if err := safehttp.CheckURL(raw); err != nil {
			return err.Error()
		}
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "must be an http:// or https:// URL with a host and no user name"
	}
	return ""
}

// storedMonitor loads monitor {id} of the route's projects with its sealed config.
func (m *Module) storedMonitor(ctx context.Context, id string) (monitor, error) {
	if !uuidRe.MatchString(id) {
		return monitor{}, errMonitorMissing
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+monitorCols+` FROM uptime.monitors m WHERE m.id = $1 AND m.project_id = ANY($2)`, id, kernel.ProjectIDs(ctx))
	mon, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[monitor])
	if errors.Is(err, pgx.ErrNoRows) {
		return mon, errMonitorMissing
	}
	return mon, err
}

func (m *Module) createMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in monitorInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var src *monitor
	if in.CloneFrom != "" {
		c, err := m.storedMonitor(ctx, in.CloneFrom)
		if err != nil {
			return err
		}
		src = &c
	}
	out, status, err := m.create(ctx, in, src, "", false)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, status, map[string]any{"monitor": out})
	return nil
}

// dryRunCount counts the monitors an import dry run accepted so far: they count against the
// project's cap and the org's quota as if created, so the dry run answers like the import.
type dryRunCount struct{ all, checks int }

// prepare validates a new monitor (create, import dry run): its settings, tags, project, parent
// group, the project's monitor cap and the org's quota. dry is nil outside a dry run.
func (m *Module) prepare(ctx context.Context, in monitorInput, src *monitor, dry *dryRunCount) (monitor, []tagJSON, kernel.Project, error) {
	mon, bad, err := m.validate(ctx, in, src)
	if err != nil {
		return monitor{}, nil, kernel.Project{}, err
	}
	tags := validTags(in.Tags, bad)
	p := pickProject(ctx, in.Project, bad)
	if p.ID != "" {
		if err := m.checkParent(ctx, bad, in.ParentID, p.ID, ""); err != nil {
			return monitor{}, nil, kernel.Project{}, err
		}
	}
	if src != nil && src.ProjectID != p.ID && p.ID != "" {
		bad["project"] = "a copy stays in the project of its original"
	}
	if len(bad) > 0 {
		return monitor{}, nil, kernel.Project{}, kernel.Invalid(bad)
	}
	var n int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.monitors WHERE project_id = $1`, p.ID).Scan(&n); err != nil {
		return monitor{}, nil, kernel.Project{}, fmt.Errorf("count monitors: %w", err)
	}
	var extra dryRunCount
	if dry != nil {
		extra = *dry
	}
	if n+extra.all >= maxMonitors {
		return monitor{}, nil, kernel.Project{}, kernel.Invalid(map[string]string{"name": fmt.Sprintf("a project can have at most %d monitors", maxMonitors)})
	}
	if err := m.checkMonitorQuota(ctx, kernel.OrgFrom(ctx).ID, mon.Type, int64(extra.checks)); err != nil {
		return monitor{}, nil, kernel.Project{}, err
	}
	if dry != nil {
		dry.all++
		if mon.Type != "group" {
			dry.checks++
		}
	}
	return mon, tags, p, nil
}

// create validates and stores a new monitor (API, import). pushToken "" = a new random token;
// spread delays the first check by up to 10 s (imports), else it runs at once.
func (m *Module) create(ctx context.Context, in monitorInput, src *monitor, pushToken string, spread bool) (monitorJSON, int, error) {
	mon, tags, p, err := m.prepare(ctx, in, src, nil)
	if err != nil {
		return monitorJSON{}, 0, err
	}
	paused := in.missing != nil && len(*in.missing) > 0 // import: stored paused, never checked without its secret
	now := time.Now()
	next := now // a monitor created in the dashboard is checked at once
	if spread {
		next = now.Add(time.Duration(rand.Int64N(int64(min(time.Duration(mon.Interval)*time.Second, 10*time.Second)) + 1))) // an import's burst
	}
	var token *string
	if mon.Type == "heartbeat" {
		t := cmp(pushToken, newToken())
		token, next = &t, heartbeatDeadline(mon, now)
	}
	if err := m.saveTagColors(ctx, tags); err != nil {
		return monitorJSON{}, 0, err
	}
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO uptime.monitors (project_id, org_slug, project_slug, name, type, config, interval_s, timeout_s,
			retries, heartbeat_token, next_check_at, org_id, description, parent_id, tags, retry_interval_s, resend_every, upside_down, channel_ids, notify_mode, paused)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, CASE WHEN $5 = 'group' THEN '9999-12-31' ELSE $11::timestamptz END, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		RETURNING id::text`,
		p.ID, kernel.OrgFrom(ctx).Slug, p.Slug, mon.Name, mon.Type, mon.Config, mon.Interval, mon.Timeout, mon.Retries, token, next, kernel.OrgFrom(ctx).ID,
		strings.TrimSpace(in.Description), mon.ParentID, tagNames(tags), mon.RetryInterval, mon.ResendEvery, mon.UpsideDown, mon.ChannelIDs, mon.NotifyMode, paused).Scan(&id); err != nil {
		return monitorJSON{}, 0, fmt.Errorf("insert monitor: %w", err)
	}
	if mon.ParentID != nil {
		if err := m.rollupGroup(ctx, *mon.ParentID); err != nil {
			return monitorJSON{}, 0, err
		}
	}
	m.audit(ctx, "uptime.monitor.created", p.ID, id, mon)
	out, err := m.loadMonitor(ctx, id)
	return out, http.StatusCreated, err
}

func tagNames(tags []tagJSON) []string {
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = t.Name
	}
	return out
}

func (m *Module) audit(ctx context.Context, action, projectID, id string, mon monitor) {
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID,
		TargetType: "uptime_monitor", TargetID: id, Meta: map[string]any{"name": mon.Name, "type": mon.Type, "target": target(mon)}})
}

func (m *Module) updateMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in monitorInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	mon, bad, err := m.validate(ctx, in, &cur)
	if err != nil {
		return err
	}
	tags := validTags(in.Tags, bad)
	if err := m.checkParent(ctx, bad, in.ParentID, cur.ProjectID, cur.ID); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	mon.ID, mon.ProjectID = cur.ID, cur.ProjectID
	if err := m.saveTagColors(ctx, tags); err != nil {
		return err
	}
	// Checks run again right away; a heartbeat's deadline follows a changed schedule.
	due, err := m.heartbeatDue(ctx, cur, mon)
	if err != nil {
		return err
	}
	// A new target drops the old certificate (panel, badges, TLS findings, certificate.changed) until its first check.
	newTarget := originOf(cur.Type, cur.Config) != originOf(mon.Type, mon.Config)
	// Other content to compare starts a new baseline: the edit is no change of the page.
	newContent := cur.Type == "change" && contentKey(cur.Config) != contentKey(mon.Config)
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE uptime.monitors SET name = $3, config = $4, interval_s = $5, timeout_s = $6, retries = $7,
				org_slug = $8, project_slug = $9, updated_at = now(), description = $11, parent_id = $12, tags = $13, retry_interval_s = $14,
				resend_every = $15, upside_down = $16, channel_ids = $17, notify_mode = $18,
				tls_info = CASE WHEN $19 THEN NULL ELSE tls_info END, tls_expires_at = CASE WHEN $19 THEN NULL ELSE tls_expires_at END,
				content_hash = CASE WHEN $20 THEN NULL ELSE content_hash END, content = CASE WHEN $20 THEN NULL ELSE content END,
				next_check_at = CASE WHEN type = 'heartbeat' THEN coalesce($10, next_check_at) WHEN type = 'group' THEN '9999-12-31' ELSE now() END
			WHERE id = $1 AND project_id = $2`, cur.ID, cur.ProjectID, mon.Name, mon.Config, mon.Interval, mon.Timeout, mon.Retries,
			kernel.OrgFrom(ctx).Slug, kernel.ProjectSlugs(ctx)[cur.ProjectID], due, strings.TrimSpace(in.Description), mon.ParentID,
			tagNames(tags), mon.RetryInterval, mon.ResendEvery, mon.UpsideDown, mon.ChannelIDs, mon.NotifyMode, newTarget, newContent); err != nil {
			return fmt.Errorf("update monitor: %w", err)
		}
		for _, g := range []*string{cur.ParentID, mon.ParentID} {
			if g != nil {
				if err := rollup(ctx, tx, *g); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.audit(ctx, "uptime.monitor.updated", cur.ProjectID, cur.ID, mon)
	out, err := m.loadMonitor(ctx, cur.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": out})
	return nil
}

// heartbeatDue is the deadline of heartbeat mon after its schedule changed from cur's: counted from
// its last ping, or from now without one and where that would make a heartbeat overdue that is not
// (resumed after its last ping, or a shorter period). nil = the schedule did not change (or not a
// heartbeat): keep the stored deadline.
func (m *Module) heartbeatDue(ctx context.Context, cur, mon monitor) (*time.Time, error) {
	a, b := cur.Config, mon.Config
	if mon.Type != "heartbeat" || cur.Interval == mon.Interval && a.Cron == b.Cron && a.Timezone == b.Timezone && a.GraceS == b.GraceS {
		return nil, nil
	}
	now := time.Now()
	var last *time.Time
	var stored time.Time
	if err := m.deps.Pool.QueryRow(ctx, `SELECT last_ping_at, next_check_at FROM uptime.monitors WHERE id = $1`, mon.ID).Scan(&last, &stored); err != nil {
		return nil, fmt.Errorf("heartbeat last ping: %w", err)
	}
	due := heartbeatDeadline(mon, now)
	if last != nil {
		if d := heartbeatDeadline(mon, *last); d.After(now) || !stored.After(now) {
			due = d
		}
	}
	return &due, nil
}

func (m *Module) deleteMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := m.deleteOne(ctx, cur); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// deleteOne deletes a monitor (children of a group stay, without a group) and updates its group.
func (m *Module) deleteOne(ctx context.Context, cur monitor) error {
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.monitors WHERE id = $1 AND project_id = $2`, cur.ID, cur.ProjectID); err != nil {
		return fmt.Errorf("delete monitor: %w", err)
	}
	if cur.ParentID != nil {
		if err := m.rollupGroup(ctx, *cur.ParentID); err != nil {
			return err
		}
	}
	m.audit(ctx, "uptime.monitor.deleted", cur.ProjectID, cur.ID, cur)
	return nil
}

func (m *Module) pauseMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := m.setPaused(ctx, cur, strings.HasSuffix(r.URL.Path, "/pause")); err != nil {
		return err
	}
	out, err := m.loadMonitor(ctx, cur.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": out})
	return nil
}

// setPaused pauses or resumes a monitor (a group with everything in it, nested groups too). Resuming checks right away;
// a heartbeat gets a full period from now.
func (m *Module) setPaused(ctx context.Context, cur monitor, pause bool) error {
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `UPDATE uptime.monitors m SET paused = $2, updated_at = now(),
				next_check_at = CASE WHEN $2 OR type = 'group' THEN next_check_at WHEN type = 'heartbeat' THEN $3 ELSE now() END
			WHERE id IN (WITH RECURSIVE sub (id) AS (SELECT $1::uuid UNION SELECT c.id FROM uptime.monitors c JOIN sub ON c.parent_id = sub.id)
				SELECT id FROM sub) AND project_id = $4 RETURNING `+monitorCols, cur.ID, pause, heartbeatDeadline(cur, time.Now()), cur.ProjectID)
		changed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[monitor])
		if err != nil {
			return fmt.Errorf("pause monitor: %w", err)
		}
		for _, c := range changed {
			if c.ID != cur.ID { // children of a paused group: their deadline from now, too
				if _, err := tx.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = $2 WHERE id = $1 AND type = 'heartbeat' AND NOT $3`,
					c.ID, heartbeatDeadline(c, time.Now()), pause); err != nil {
					return err
				}
			}
		}
		for _, c := range changed { // each updates the groups above it too, so any order ends right
			if c.Type == "group" {
				if err := rollup(ctx, tx, c.ID); err != nil {
					return err
				}
			}
		}
		if cur.Type != "group" && cur.ParentID != nil {
			return rollup(ctx, tx, *cur.ParentID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	action := "uptime.monitor.resumed"
	if pause {
		action = "uptime.monitor.paused"
	}
	m.audit(ctx, action, cur.ProjectID, cur.ID, cur)
	return nil
}

func (m *Module) checkNow(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	switch cur.Type {
	case "heartbeat":
		return kernel.Errorf(http.StatusConflict, "heartbeat", "Push monitors wait for pings; they cannot be checked.")
	case "group":
		return kernel.Errorf(http.StatusConflict, "group", "Groups show their monitors' status; they run no checks.")
	}
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = now() WHERE id = $1 AND NOT paused`, cur.ID); err != nil {
		return fmt.Errorf("check now: %w", err)
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

type resultJSON struct {
	CheckedAt  time.Time `json:"checkedAt"`
	Status     string    `json:"status"` // up | down | degraded
	ResponseMs *int      `json:"responseMs"`
	Message    string    `json:"message"`
	TLS        *tlsInfo  `json:"tlsInfo,omitempty"` // /monitors/test only
	Body       string    `json:"body,omitempty"`    // /monitors/test only: the HTTP response body (up to httpMaxBody)
}

// testMonitor runs a check of the submitted settings once without storing anything.
func (m *Module) testMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in monitorInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var cur *monitor
	if id := cmp(in.ID, in.CloneFrom); id != "" {
		c, err := m.storedMonitor(ctx, id)
		if err != nil {
			return err
		}
		cur = &c
	}
	mon, bad, err := m.validate(ctx, in, cur)
	if err != nil {
		return err
	}
	delete(bad, "project")
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	switch mon.Type {
	case "heartbeat":
		return kernel.Errorf(http.StatusConflict, "heartbeat", "Push monitors wait for pings; send one to the push URL instead.")
	case "group":
		return kernel.Errorf(http.StatusConflict, "group", "Groups run no checks.")
	}
	if cur != nil { // the run may use the monitor's stored secrets
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.monitor.tested", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: cur.ProjectID,
			TargetType: "uptime_monitor", TargetID: cur.ID, Meta: map[string]any{"name": mon.Name, "target": target(mon)}})
	}
	select {
	case m.tests <- struct{}{}:
		defer func() { <-m.tests }()
	case <-ctx.Done():
		return ctx.Err()
	}
	res := m.checks.run(ctx, mon)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"result": resultJSON{CheckedAt: time.Now(), Status: statusCode[res.Status], ResponseMs: res.Ms, Message: res.Msg, TLS: res.TLS, Body: strings.ToValidUTF8(string(res.body), "\uFFFD")}})
	return nil
}

func (m *Module) listResults(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.loadMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	q := r.URL.Query()
	before := time.Now().Add(time.Minute)
	if c := q.Get("before"); c != "" {
		if before, err = time.Parse(time.RFC3339Nano, c); err != nil {
			return kernel.Invalid(map[string]string{"before": "must be a cursor from nextCursor"})
		}
	}
	if t := q.Get("to"); t != "" {
		to, err := time.Parse(time.RFC3339Nano, t)
		if err != nil {
			return kernel.Invalid(map[string]string{"to": "must be an RFC 3339 time"})
		}
		if to.Before(before) {
			before = to.Add(time.Nanosecond)
		}
	}
	from := time.Now().AddDate(0, 0, -m.retention.Get()-1)
	if f := q.Get("from"); f != "" {
		if from, err = time.Parse(time.RFC3339Nano, f); err != nil {
			return kernel.Invalid(map[string]string{"from": "must be an RFC 3339 time"})
		}
	}
	filter := ""
	switch q.Get("status") {
	case "":
	case "problems":
		filter = " AND status <> 1"
	case "down":
		filter = " AND status = 0"
	default:
		return kernel.Invalid(map[string]string{"status": "must be problems or down"})
	}
	const limit = 50
	rows, _ := m.deps.Pool.Query(ctx, `SELECT checked_at, status, response_ms, coalesce(message, '') FROM uptime.check_results
		WHERE monitor_id = $1 AND checked_at < $2 AND checked_at >= $3`+filter+`
		ORDER BY checked_at DESC LIMIT `+strconv.Itoa(limit), mo.ID, before, from)
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (resultJSON, error) {
		var x resultJSON
		var s int
		err := row.Scan(&x.CheckedAt, &s, &x.ResponseMs, &x.Message)
		x.Status = statusCode[s]
		return x, err
	})
	if err != nil {
		return fmt.Errorf("list results: %w", err)
	}
	var next *string
	if len(list) == limit {
		c := list[limit-1].CheckedAt.Format(time.RFC3339Nano)
		next = &c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"results": nonNil(list), "nextCursor": next})
	return nil
}

var chartRanges = map[string]time.Duration{"1h": time.Hour, "3h": 3 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour, "1y": 365 * 24 * time.Hour}

// chartBuckets are the bucket sizes a chart may use, smallest first.
var chartBuckets = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}

// pointJSON is one chart point: a single check (bucketSeconds 0: t, status, avgMs = minMs = maxMs
// = its response time, message) or a bucket (min/avg/max response time, counts, worst status).
type pointJSON struct {
	T        time.Time `json:"t"`
	AvgMs    *int      `json:"avgMs"`
	MinMs    *int      `json:"minMs"`
	MaxMs    *int      `json:"maxMs"`
	Up       int       `json:"up"`
	Down     int       `json:"down"`
	Degraded int       `json:"degraded"`
	Status   string    `json:"status"` // the check's, or the worst in the bucket: down > degraded > up
	Message  string    `json:"message,omitempty"`
}

// chart serves the checks of a range with a bounded point count:
//
//	?range=1h|3h|24h|7d|30d|90d|1y or ?from=&to= (RFC 3339), &max= (points, 50-2000, default 600)
//
// When the range holds at most max checks they come back one by one (bucketSeconds 0); otherwise
// they are downsampled into the smallest bucket (1m, 5m, 15m, 1h, 6h, 1d) that fits, with min/avg/
// max and the worst status per bucket. Ranges reaching beyond raw retention use the daily rollups.
func (m *Module) chart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.loadMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	q := r.URL.Query()
	to := time.Now()
	from := to.Add(-24 * time.Hour)
	if q.Get("from") != "" || q.Get("to") != "" {
		f, err1 := time.Parse(time.RFC3339, q.Get("from"))
		t, err2 := time.Parse(time.RFC3339, cmp(q.Get("to"), to.Format(time.RFC3339)))
		if err1 != nil || err2 != nil || !t.After(f) {
			return kernel.Invalid(map[string]string{"from": "from and to must be RFC 3339 times, from before to"})
		}
		from, to = f, t
	} else if rg := q.Get("range"); rg != "" {
		span, ok := chartRanges[rg]
		if !ok {
			return kernel.Invalid(map[string]string{"range": "must be 1h, 3h, 24h, 7d, 30d, 90d or 1y"})
		}
		from = to.Add(-span)
	}
	maxPoints := 600
	if v := q.Get("max"); v != "" {
		if maxPoints, err = strconv.Atoi(v); err != nil || maxPoints < 50 || maxPoints > 2000 {
			return kernel.Invalid(map[string]string{"max": "must be between 50 and 2000"})
		}
	}
	const worst = `CASE WHEN bool_or(status = 0) THEN 'down' WHEN bool_or(status = 2) THEN 'degraded' ELSE 'up' END`
	var points []pointJSON
	bucket := time.Duration(0)
	rawSince, err := m.rawSince(ctx, projectIDOf(ctx, mo.Project))
	if err != nil {
		return err
	}
	if from.Before(rawSince) { // raw results are gone: daily rollups
		bucket = 24 * time.Hour
		rows, _ := m.deps.Pool.Query(ctx, `SELECT day::timestamptz, CASE WHEN timed > 0 THEN (sum_ms / timed)::int END, min_ms, max_ms, up, down, degraded,
				CASE WHEN down > 0 THEN 'down' WHEN degraded > 0 THEN 'degraded' ELSE 'up' END, ''
			FROM uptime.daily_stats WHERE monitor_id = $1 AND day >= $2::date AND day <= $3::date ORDER BY day`, mo.ID, from.UTC(), to.UTC())
		points, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pointJSON])
	} else {
		var n int
		if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > $2 AND checked_at <= $3 LIMIT $4) x`,
			mo.ID, from, to, maxPoints+1).Scan(&n); err != nil {
			return fmt.Errorf("count checks: %w", err)
		}
		if n <= maxPoints {
			rows, _ := m.deps.Pool.Query(ctx, `SELECT checked_at, response_ms, response_ms, response_ms, (status IN (1, 3))::int, (status = 0)::int, (status = 2)::int,
					CASE status WHEN 0 THEN 'down' WHEN 2 THEN 'degraded' WHEN 3 THEN 'pending' ELSE 'up' END, coalesce(left(message, 300), '')
				FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > $2 AND checked_at <= $3 ORDER BY checked_at`, mo.ID, from, to)
			points, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pointJSON])
		} else {
			bucket = chartBuckets[len(chartBuckets)-1]
			for _, b := range chartBuckets {
				if int(to.Sub(from)/b) <= maxPoints {
					bucket = b
					break
				}
			}
			rows, _ := m.deps.Pool.Query(ctx, `SELECT date_bin($2::interval, checked_at, '2000-01-01') AS t, avg(response_ms)::int, min(response_ms), max(response_ms),
					count(*) FILTER (WHERE status IN (1, 3))::int, count(*) FILTER (WHERE status = 0)::int, count(*) FILTER (WHERE status = 2)::int, `+worst+`, ''
				FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > $3 AND checked_at <= $4 GROUP BY 1 ORDER BY 1`, mo.ID, bucket, from, to)
			points, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pointJSON])
		}
	}
	if err != nil {
		return fmt.Errorf("chart: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "bucketSeconds": int(bucket.Seconds()), "points": nonNil(points)})
	return nil
}

// rawSince is the time from which every raw result of a project is still there: the instance's
// retention, or its org's shorter one (orgRetention deletes whole UTC days).
func (m *Module) rawSince(ctx context.Context, projectID string) (time.Time, error) {
	now := time.Now()
	rules, err := m.deps.Usage.Retention(ctx, "uptime", m.retention.Get())
	if err != nil {
		return time.Time{}, fmt.Errorf("retention: %w", err)
	}
	for _, r := range rules {
		if slices.Contains(r.ProjectIDs, projectID) {
			return day(now).AddDate(0, 0, -r.Days), nil
		}
	}
	return now.AddDate(0, 0, -m.retention.Get()), nil
}

// originOf is where a monitor's secrets go: scheme, host and port of a URL, or host and port.
func originOf(typ string, c config) string {
	switch typ {
	case "http", "websocket", "change":
		u, err := url.Parse(strings.TrimSpace(c.URL))
		if err != nil {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "ws": "80", "https": "443", "wss": "443"}[u.Scheme]
		}
		return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
	case "postgres", "mysql", "redis":
		if c.ConnectionString != "" {
			if _, host, port, err := parseConn(typ, c.ConnectionString); err == nil {
				return fmt.Sprintf("%s:%d", strings.ToLower(host), port)
			}
		}
	}
	return fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(c.Host)), c.Port)
}
