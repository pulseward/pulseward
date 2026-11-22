package uptime

import (
	"context"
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

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Monitor API, org-wide (/api/v1/orgs/{org}/uptime/..., narrowed by ?project=). types.ts mirrors it.
//
//	GET    /monitors?type=&status=&q=        -> {monitors: Monitor[], counts}       uptime.monitors.view
//	POST   /monitors          MonitorInput    -> 201 {monitor}                       uptime.monitors.manage, audit uptime.monitor.created
//	POST   /monitors/test     MonitorInput+id -> {result}  (dry run, nothing stored)  uptime.monitors.manage
//	GET    /monitors/{id}                     -> {monitor, stats}                    uptime.monitors.view
//	PUT    /monitors/{id}     MonitorInput    -> {monitor}                           audit uptime.monitor.updated
//	DELETE /monitors/{id}                     -> 204                                 audit uptime.monitor.deleted
//	POST   /monitors/{id}/pause|resume        -> {monitor}                           audit uptime.monitor.paused|resumed
//	POST   /monitors/{id}/check               -> 202 (the scheduler runs it within a second)
//	GET    /monitors/{id}/results?status=down&before= -> {results, nextCursor}
//	GET    /monitors/{id}/chart?range=24h|7d|30d     -> {bucketSeconds, points}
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
}

var (
	uuidRe            = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	errMonitorMissing = kernel.Errorf(http.StatusNotFound, "not_found", "Monitor not found.")
)

// projectSlugs maps the route's project IDs to slugs.
func projectSlugs(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, p := range kernel.ProjectsFrom(ctx) {
		out[p.ID] = p.Slug
	}
	return out
}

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

type monitorJSON struct {
	ID             string       `json:"id"`
	Project        string       `json:"project"`
	Name           string       `json:"name"`
	Type           string       `json:"type"`
	Target         string       `json:"target"`
	Config         config       `json:"config"` // headers without values
	Headers        []headerJSON `json:"headers"`
	Interval       int          `json:"interval"`
	Timeout        int          `json:"timeout"`
	Retries        int          `json:"retries"`
	Paused         bool         `json:"paused"`
	Status         string       `json:"status"` // pending | up | down | degraded
	StatusSince    time.Time    `json:"statusSince"`
	InMaintenance  bool         `json:"inMaintenance"`
	LastCheckAt    *time.Time   `json:"lastCheckAt"`
	LastResponseMs *int         `json:"lastResponseMs"`
	LastMessage    string       `json:"lastMessage"`
	TLSExpiresAt   *time.Time   `json:"tlsExpiresAt"`
	PushPath       string       `json:"pushPath,omitempty"` // heartbeat: path of the push URL
	LastPingAt     *time.Time   `json:"lastPingAt"`
	NextCheckAt    time.Time    `json:"nextCheckAt"`
	CreatedAt      time.Time    `json:"createdAt"`
	UpdatedAt      time.Time    `json:"updatedAt"`
	// List and detail extras.
	Uptime24h *float64  `json:"uptime24h"`
	Days      []dayJSON `json:"days,omitempty"`  // oldest first: 30 in the list, 90 in the detail
	Spark     []int     `json:"spark,omitempty"` // recent response times, oldest first (list)
}

const monitorJSONCols = monitorCols + `, m.paused, m.status, m.status_since, m.last_check_at, m.last_response_ms, m.last_message,
	m.tls_expires_at, m.heartbeat_token, m.last_ping_at, m.next_check_at, m.created_at, m.updated_at,
	EXISTS (SELECT 1 FROM uptime.maintenance_windows w WHERE w.project_id = m.project_id AND w.starts_at <= now()
		AND w.ends_at > now() AND (cardinality(w.monitor_ids) = 0 OR m.id = ANY (w.monitor_ids)))`

func scanMonitor(row pgx.CollectableRow) (monitorJSON, error) {
	var mon monitor
	var j monitorJSON
	var token *string
	err := row.Scan(&mon.ID, &mon.ProjectID, &mon.OrgID, &mon.OrgSlug, &mon.ProjectSlug, &mon.Name, &mon.Type, &mon.Config, &mon.Interval,
		&mon.Timeout, &mon.Retries, &j.Paused, &j.Status, &j.StatusSince, &j.LastCheckAt, &j.LastResponseMs, &j.LastMessage,
		&j.TLSExpiresAt, &token, &j.LastPingAt, &j.NextCheckAt, &j.CreatedAt, &j.UpdatedAt, &j.InMaintenance)
	j.ID, j.Project, j.Name, j.Type, j.Interval, j.Timeout, j.Retries = mon.ID, mon.ProjectID, mon.Name, mon.Type, mon.Interval, mon.Timeout, mon.Retries
	j.Target = target(mon)
	j.Headers = []headerJSON{}
	for _, h := range mon.Config.Headers {
		j.Headers = append(j.Headers, headerJSON{Name: h.Name, Set: true})
	}
	mon.Config.Headers = nil
	j.Config = mon.Config
	if token != nil {
		j.PushPath = "/api/v1/uptime/heartbeat/" + *token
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
	slugs := projectSlugs(ctx)
	for i := range list {
		list[i].Project = slugs[list[i].Project]
	}
	return list, nil
}

func (m *Module) findMonitor(ctx context.Context, id string) (monitorJSON, error) {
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
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)+"%")
		where += fmt.Sprintf(" AND (m.name ILIKE $%[1]d OR m.config->>'url' ILIKE $%[1]d OR m.config->>'host' ILIKE $%[1]d)", len(args)+1)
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

// addListExtras adds the 24h uptime, 30 days and a response time sparkline to each monitor.
func (m *Module) addListExtras(ctx context.Context, list []monitorJSON) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]string, len(list))
	for i, mo := range list {
		ids[i] = mo.ID
	}
	days, err := m.days(ctx, ids, 30)
	if err != nil {
		return err
	}
	type agg struct {
		ok, total int
		spark     []int
	}
	stats := map[string]agg{}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT x.id::text, s.ok, s.total, coalesce(sp.ms, '{}')
		FROM unnest($1::uuid[]) AS x(id)
		CROSS JOIN LATERAL (SELECT count(*) FILTER (WHERE status <> 0)::int AS ok, count(*)::int AS total FROM uptime.check_results
			WHERE monitor_id = x.id AND checked_at > now() - interval '24 hours') s
		CROSS JOIN LATERAL (SELECT array_agg(response_ms ORDER BY checked_at) AS ms FROM (SELECT checked_at, response_ms FROM uptime.check_results
			WHERE monitor_id = x.id AND checked_at > now() - interval '24 hours' AND response_ms IS NOT NULL
			ORDER BY checked_at DESC LIMIT 30) t) sp`, ids)
	for rows.Next() {
		var id string
		var a agg
		if err := rows.Scan(&id, &a.ok, &a.total, &a.spark); err != nil {
			rows.Close()
			return fmt.Errorf("scan list stats: %w", err)
		}
		stats[id] = a
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list stats: %w", err)
	}
	for i := range list {
		a := stats[list[i].ID]
		list[i].Uptime24h, list[i].Days, list[i].Spark = pct(a.ok, a.total), days[list[i].ID], a.spark
	}
	return nil
}

type statsJSON struct {
	Uptime map[string]*float64 `json:"uptime"` // "24h", "7d", "30d", "90d": percent or null
	AvgMs  *int                `json:"avgMs"`  // last 24h
	P50Ms  *int                `json:"p50Ms"`
	P95Ms  *int                `json:"p95Ms"`
	P99Ms  *int                `json:"p99Ms"`
	Checks int                 `json:"checks"` // last 24h
}

func (m *Module) getMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.findMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	days, err := m.days(ctx, []string{mo.ID}, 90)
	if err != nil {
		return err
	}
	mo.Days = days[mo.ID]
	st := statsJSON{Uptime: map[string]*float64{}}
	var ok, total int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status <> 0)::int, count(*)::int, avg(response_ms)::int,
			percentile_disc(0.5) WITHIN GROUP (ORDER BY response_ms), percentile_disc(0.95) WITHIN GROUP (ORDER BY response_ms),
			percentile_disc(0.99) WITHIN GROUP (ORDER BY response_ms)
		FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > now() - interval '24 hours'`, mo.ID).
		Scan(&ok, &total, &st.AvgMs, &st.P50Ms, &st.P95Ms, &st.P99Ms); err != nil {
		return fmt.Errorf("monitor stats: %w", err)
	}
	st.Checks = total
	st.Uptime["24h"] = pct(ok, total)
	mo.Uptime24h = st.Uptime["24h"]
	for _, n := range []int{7, 30, 90} {
		var good, all int
		for _, d := range mo.Days[90-n:] {
			good, all = good+d.Up+d.Degraded, all+d.Up+d.Down+d.Degraded
		}
		st.Uptime[strconv.Itoa(n)+"d"] = pct(good, all)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": mo, "stats": st})
	return nil
}

// monitorInput is the body of POST/PUT /monitors (and /monitors/test with id).
type monitorInput struct {
	ID       string `json:"id"`      // /monitors/test only: reuse this monitor's stored header values
	Project  string `json:"project"` // create: the project's slug
	Name     string `json:"name"`
	Type     string `json:"type"`
	Config   config `json:"config"` // a header with an empty value keeps the stored value of that name
	Interval int    `json:"interval"`
	Timeout  int    `json:"timeout"`
	Retries  int    `json:"retries"`
}

var (
	types       = []string{"http", "tcp", "dns", "tls", "heartbeat"}
	methods     = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	recordTypes = []string{"A", "AAAA", "CNAME", "MX", "TXT", "NS"}
	headerRe    = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,100}$")
	codeRe      = regexp.MustCompile(`^([1-5]\d\d)(?:-([1-5]\d\d))?$`)
	hostRe      = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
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

// validate checks in and returns the monitor to store; cur is the stored monitor on update (header
// values are taken from it when left empty). Header values come back sealed.
func (m *Module) validate(in monitorInput, cur *monitor) (monitor, map[string]string, error) {
	bad := map[string]string{}
	out := monitor{Name: strings.TrimSpace(in.Name), Type: in.Type, Interval: in.Interval, Timeout: in.Timeout, Retries: in.Retries}
	checkName(bad, "name", out.Name, 100)
	if cur != nil && in.Type != cur.Type {
		bad["type"] = "cannot change; create a new monitor"
	} else if !slices.Contains(types, in.Type) {
		bad["type"] = "must be http, tcp, dns, tls or heartbeat"
	}
	if out.Retries < 0 || out.Retries > 10 {
		bad["retries"] = "must be between 0 and 10"
	}
	c, cfg := in.Config, config{}
	if in.Type == "heartbeat" {
		out.Timeout = 1
		cfg.GraceS = c.GraceS
		if c.GraceS < 0 || c.GraceS > 86400 {
			bad["config.graceSeconds"] = "must be between 0 and 86400"
		}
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
	} else {
		if out.Interval == 0 {
			out.Interval = 60
		}
		if out.Timeout == 0 {
			out.Timeout = 10
		}
		if out.Interval < 20 || out.Interval > 86400 {
			bad["interval"] = "must be between 20 and 86400 seconds"
		}
		if out.Timeout < 1 || out.Timeout > int(maxTimeout.Seconds()) {
			bad["timeout"] = fmt.Sprintf("must be between 1 and %d seconds", int(maxTimeout.Seconds()))
		} else if out.Timeout > out.Interval {
			bad["timeout"] = "must not be longer than the interval"
		}
	}
	switch in.Type {
	case "http":
		cfg.URL = strings.TrimSpace(c.URL)
		if err := m.checkURL(cfg.URL); err != "" {
			bad["config.url"] = err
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
		if len(c.Headers) > 20 {
			bad["config.headers"] = "at most 20 headers"
		}
		for i, h := range c.Headers {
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
				if keep == nil {
					bad[f+"value"] = "is required"
				} else {
					cfg.Headers = append(cfg.Headers, header{Name: h.Name, Value: keep.Value})
				}
			default:
				sealed, err := m.sealer.Seal(h.Value)
				if err != nil {
					return out, bad, errNoKey
				}
				cfg.Headers = append(cfg.Headers, header{Name: h.Name, Value: sealed})
			}
		}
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
		cfg.Keyword, cfg.KeywordAbsent = c.Keyword, c.KeywordAbsent && c.Keyword != ""
		if len(c.Keyword) > 500 {
			bad["config.keyword"] = "must be at most 500 characters"
		}
		cfg.JSONPath, cfg.JSONExpected = strings.TrimSpace(c.JSONPath), c.JSONExpected
		if len(cfg.JSONPath) > 200 {
			bad["config.jsonPath"] = "must be at most 200 characters"
		}
		if len(cfg.JSONExpected) > 500 {
			bad["config.jsonExpected"] = "must be at most 500 characters"
		} else if cfg.JSONExpected != "" && cfg.JSONPath == "" {
			bad["config.jsonPath"] = "is required with an expected value"
		}
		cfg.MaxResponseMs, cfg.FollowRedirects = c.MaxResponseMs, c.FollowRedirects
		if c.MaxResponseMs < 0 || c.MaxResponseMs > 60000 {
			bad["config.maxResponseMs"] = "must be between 0 (off) and 60000"
		}
	case "tcp", "tls":
		cfg.Host = strings.TrimSpace(c.Host)
		m.checkHost(bad, "config.host", cfg.Host)
		cfg.Port = c.Port
		if in.Type == "tls" {
			cfg.Port = cmpInt(c.Port, 443)
			cfg.WarnDays = cmpInt(c.WarnDays, 14)
			if cfg.WarnDays < 1 || cfg.WarnDays > 365 {
				bad["config.warnDays"] = "must be between 1 and 365"
			}
		}
		if cfg.Port < 1 || cfg.Port > 65535 {
			bad["config.port"] = "must be between 1 and 65535"
		}
		cfg.MaxResponseMs = c.MaxResponseMs
		if c.MaxResponseMs < 0 || c.MaxResponseMs > 60000 {
			bad["config.maxResponseMs"] = "must be between 0 (off) and 60000"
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
	}
	out.Config = cfg
	return out, bad, nil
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
	mon, bad, err := m.validate(in, nil)
	if err != nil {
		return err
	}
	p := pickProject(ctx, in.Project, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var n int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.monitors WHERE project_id = $1`, p.ID).Scan(&n); err != nil {
		return fmt.Errorf("count monitors: %w", err)
	}
	if n >= maxMonitors {
		return kernel.Invalid(map[string]string{"name": fmt.Sprintf("a project can have at most %d monitors", maxMonitors)})
	}
	now := time.Now()
	next := now.Add(time.Duration(rand.Int64N(int64(min(time.Duration(mon.Interval)*time.Second, 10*time.Second)) + 1))) // spread a burst of new monitors
	var token *string
	if mon.Type == "heartbeat" {
		t := newToken()
		token, next = &t, heartbeatDeadline(mon, now)
	}
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO uptime.monitors (project_id, org_slug, project_slug, name, type, config, interval_s, timeout_s,
			retries, heartbeat_token, next_check_at, org_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id::text`,
		p.ID, kernel.OrgFrom(ctx).Slug, p.Slug, mon.Name, mon.Type, mon.Config, mon.Interval, mon.Timeout, mon.Retries, token, next, kernel.OrgFrom(ctx).ID).Scan(&id); err != nil {
		return fmt.Errorf("insert monitor: %w", err)
	}
	m.audit(ctx, "uptime.monitor.created", p.ID, id, mon)
	out, err := m.findMonitor(ctx, id)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"monitor": out})
	return nil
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
	mon, bad, err := m.validate(in, &cur)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	mon.ID, mon.ProjectID = cur.ID, cur.ProjectID
	// Checks run again right away; a heartbeat's deadline follows its new schedule from the last ping.
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET name = $3, config = $4, interval_s = $5, timeout_s = $6, retries = $7,
			org_slug = $8, project_slug = $9, updated_at = now(),
			next_check_at = CASE WHEN type = 'heartbeat' THEN $10 ELSE now() END
		WHERE id = $1 AND project_id = $2`, cur.ID, cur.ProjectID, mon.Name, mon.Config, mon.Interval, mon.Timeout, mon.Retries,
		kernel.OrgFrom(ctx).Slug, projectSlugs(ctx)[cur.ProjectID], m.heartbeatDue(ctx, mon)); err != nil {
		return fmt.Errorf("update monitor: %w", err)
	}
	m.audit(ctx, "uptime.monitor.updated", cur.ProjectID, cur.ID, mon)
	out, err := m.findMonitor(ctx, cur.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": out})
	return nil
}

// heartbeatDue is a heartbeat's deadline counted from its last ping (or now, without one).
func (m *Module) heartbeatDue(ctx context.Context, mon monitor) time.Time {
	from := time.Now()
	if mon.Type == "heartbeat" {
		var last *time.Time
		_ = m.deps.Pool.QueryRow(ctx, `SELECT last_ping_at FROM uptime.monitors WHERE id = $1`, mon.ID).Scan(&last)
		if last != nil {
			from = *last
		}
	}
	return heartbeatDeadline(mon, from)
}

func (m *Module) deleteMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.monitors WHERE id = $1 AND project_id = $2`, cur.ID, cur.ProjectID); err != nil {
		return fmt.Errorf("delete monitor: %w", err)
	}
	m.audit(ctx, "uptime.monitor.deleted", cur.ProjectID, cur.ID, cur)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) pauseMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	pause := strings.HasSuffix(r.URL.Path, "/pause")
	// Resuming checks right away; a heartbeat gets a full period from now.
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET paused = $2, updated_at = now(),
			next_check_at = CASE WHEN $2 THEN next_check_at WHEN type = 'heartbeat' THEN $3 ELSE now() END
		WHERE id = $1`, cur.ID, pause, heartbeatDeadline(cur, time.Now())); err != nil {
		return fmt.Errorf("pause monitor: %w", err)
	}
	action := "uptime.monitor.resumed"
	if pause {
		action = "uptime.monitor.paused"
	}
	m.audit(ctx, action, cur.ProjectID, cur.ID, cur)
	out, err := m.findMonitor(ctx, cur.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": out})
	return nil
}

func (m *Module) checkNow(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if cur.Type == "heartbeat" {
		return kernel.Errorf(http.StatusConflict, "heartbeat", "Heartbeat monitors wait for pings; they cannot be checked.")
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
}

// testMonitor runs a check of the submitted settings once without storing anything.
func (m *Module) testMonitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in monitorInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var cur *monitor
	if in.ID != "" {
		c, err := m.storedMonitor(ctx, in.ID)
		if err != nil {
			return err
		}
		cur = &c
	}
	mon, bad, err := m.validate(in, cur)
	if err != nil {
		return err
	}
	delete(bad, "project")
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if mon.Type == "heartbeat" {
		return kernel.Errorf(http.StatusConflict, "heartbeat", "Heartbeat monitors wait for pings; send one to the push URL instead.")
	}
	res := m.checks.run(ctx, mon)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"result": resultJSON{CheckedAt: time.Now(), Status: statusCode[res.Status], ResponseMs: res.Ms, Message: res.Msg}})
	return nil
}

func (m *Module) listResults(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.findMonitor(ctx, r.PathValue("id"))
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
		WHERE monitor_id = $1 AND checked_at < $2 AND checked_at > now() - make_interval(days => $3)`+filter+`
		ORDER BY checked_at DESC LIMIT `+strconv.Itoa(limit), mo.ID, before, m.retention+1)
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

var chartRanges = map[string][2]time.Duration{ // range -> span, bucket
	"24h": {24 * time.Hour, 15 * time.Minute}, "7d": {7 * 24 * time.Hour, 2 * time.Hour}, "30d": {30 * 24 * time.Hour, 6 * time.Hour},
}

type pointJSON struct {
	T        time.Time `json:"t"`
	AvgMs    *int      `json:"avgMs"`
	MaxMs    *int      `json:"maxMs"`
	Up       int       `json:"up"`
	Down     int       `json:"down"`
	Degraded int       `json:"degraded"`
}

func (m *Module) chart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.findMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	rg, ok := chartRanges[cmp(r.URL.Query().Get("range"), "24h")]
	if !ok {
		return kernel.Invalid(map[string]string{"range": "must be 24h, 7d or 30d"})
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT date_bin($2::interval, checked_at, '2000-01-01') AS t, avg(response_ms)::int, max(response_ms),
			count(*) FILTER (WHERE status = 1)::int, count(*) FILTER (WHERE status = 0)::int, count(*) FILTER (WHERE status = 2)::int
		FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > now() - $3::interval GROUP BY 1 ORDER BY 1`, mo.ID, rg[1], rg[0])
	points, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pointJSON])
	if err != nil {
		return fmt.Errorf("chart: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"bucketSeconds": int(rg[1].Seconds()), "points": nonNil(points)})
	return nil
}
