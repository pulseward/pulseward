// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// registerAPI mounts the dashboard API org-wide under /api/v1/orgs/{org}/observe (kernel OrgWide),
// all with observe.overview.view. Contract (apps/web/src/modules/observe/types.ts mirrors it):
//
// The API covers the projects of the organization the user may view; project=<slug> (repeatable)
// narrows it. Rows carry their project's slug (`project`). Common parameters: from, to (RFC 3339; default the last hour, at most 31 days, from < to) and
// env (deployment.environment[.name] of the resource; unknown values match nothing). Charts use
// buckets of `interval` seconds chosen from the range (about 60 buckets, 10s to 1d), aligned to
// the Unix epoch, oldest first, zero-filled. Lists use keyset pagination, newest first:
// ?cursor=<nextCursor>&limit=<1..200, default 50>. attr=key=value (repeatable) matches a record's
// or its resource's attribute; logs and spans also take key!=value, key>N, key>=N, key<N, key<=N
// and key:* (search.go). Invalid parameters answer 422.
// Trace and span ids are lowercase hex (32 and 16 characters). Durations are milliseconds.
//
//	GET /overview                     -> Overview (log and span volume, totals)
//	GET /logs?q=&severity=&service=&traceId=&attr=  -> {logs: LogRecord[], nextCursor}
//	    q: search (search.go: body words and phrases, AND/OR/NOT/-, parentheses, attribute
//	    conditions); severity: minimum level
//	    (trace|debug|info|warn|error|fatal; trace also keeps logs without a severity); traceId: logs of one trace
//	GET /logs/histogram (same filters) -> {interval, buckets: VolumeBucket[]} (errors = severity >= error)
//	GET /traces?service=&status=&minDuration=&q=&attr=&spanName=&spanKind= -> {traces: TraceSummary[], nextCursor}
//	    Traces are listed by their root span; a trace whose root never arrived by its earliest
//	    server or consumer span (orphanRoot). service, status (error|ok) and attr match any span
//	    of the trace; with spanName (exact) or spanKind (internal|server|client|producer|consumer,
//	    comma-separated) one span must match those together with service, status and attr.
//	    minDuration (ms) and q (substring of the root span name) match the root span. A page can
//	    hold fewer traces than limit, even none, and still carry nextCursor (queryTraces' candidate cap).
//	GET /traces/{traceId}?status=error&service=&spanName=&limit= -> {traceId, spans: Span[], total}
//	    spans in start order, at most limit (1..10000, default 10000), narrowed by the filters;
//	    total = all spans of the trace. 404 when the trace has no span.
//	GET /metrics?q=&service=          -> {metrics: MetricInfo[]} (catalog by name, each with its
//	    aggs; q: name contains, service: reported by that service)
//	GET /metrics/query?name=&agg=&groupBy=&service=&attr=&compare=previous -> MetricSeries
//	    agg: one of MetricSeries.aggs (aggsFor): avg|sum|min|max, rate|increase for monotonic
//	    sums (default rate), count|rate|p50|p95|p99 for histograms and summaries. rate, increase,
//	    count and histogram percentiles use per-series deltas: cumulative points are converted
//	    (a new start time or a falling value is a reset), delta points are summed. Summary
//	    percentiles average the reported quantiles. groupBy: one attribute key (or service.name);
//	    the 10 groups with most points are returned. Exemplars of the range link to traces.
//	    attr also takes key!=value (the attribute differs or is missing), for metrics only.
//	GET /services                     -> {services: ServiceSummary[]} (RED from server and consumer spans)
//	GET /services/{name}              -> ServiceDetail (RED per bucket, top 20 operations)
func (m *Module) registerAPI(r *kernel.Router) {
	const view = "observe.overview.view"
	r.OrgWide("GET", "/overview", view, m.read(m.overview))
	r.OrgWide("GET", "/logs", view, m.read(m.listLogs))
	r.OrgWide("GET", "/logs/histogram", view, m.read(m.logHistogram))
	r.OrgWide("GET", "/traces", view, m.read(m.listTraces))
	r.OrgWide("GET", "/traces/{traceId}", view, m.read(m.trace))
	r.OrgWide("GET", "/metrics", view, m.read(m.listMetrics))
	r.OrgWide("GET", "/metrics/query", view, m.read(m.queryMetric))
	r.OrgWide("GET", "/services", view, m.read(m.listServices))
	r.OrgWide("GET", "/services/{name}", view, m.read(m.service))
	r.OrgWide("GET", "/logs/fields", view, m.read(m.logFields))
	r.OrgWide("GET", "/logs/context", view, m.read(m.logContext))
	r.OrgWide("GET", "/logs/export", view, m.read(m.exportLogs))
	r.OrgWide("GET", "/logs/top", view, m.read(m.topLogs))
	r.OrgWide("GET", "/traces/export", view, m.read(m.exportTraces))
	r.OrgWide("GET", "/spans/top", view, m.read(m.topSpans))
	r.OrgWide("GET", "/spans/fields", view, m.read(m.spanFields))
	r.OrgWide("GET", "/servicemap", view, m.read(m.serviceMap))
	r.OrgWide("GET", "/dashboards", view, m.read(m.listDashboards))
	r.OrgWide("GET", "/dashboards/{id}", view, m.read(m.dashboard))
	r.OrgWide("GET", "/views", view, m.read(m.listViews))
	r.OrgWide("POST", "/views", "observe.views.manage", m.createView)
	r.OrgWide("DELETE", "/views/{id}", "observe.views.manage", m.deleteView)
	r.OrgWide("DELETE", "/views/{id}/any", "observe.settings.manage", m.deleteAnyView)
}

// queryTimeout bounds every dashboard query: a 31-day ILIKE or percentile scan must not hold one of
// the pool's connections, which ingest shares, for minutes. A var only so tests can shorten it.
var queryTimeout = 15 * time.Second

var errTooSlow = kernel.Errorf(http.StatusUnprocessableEntity, "query_timeout", "This query took too long: narrow the time range or add filters.")

type txKey struct{}

// read runs h in a read-only transaction with a statement timeout of queryTimeout; the queries of
// h reach it through m.db. A request deadline of twice that bounds handlers running several
// queries in a row (pgx cancels the running query, the connection stays usable). A query cancelled
// by either answers errTooSlow.
func (m *Module) read(h kernel.HandlerFunc) kernel.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !validText(r.URL.Path) {
			return kernel.Errorf(http.StatusNotFound, "not_found", "Not found.")
		}
		if bad := badText(r.URL.Query()); len(bad) > 0 {
			return kernel.Invalid(bad)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*queryTimeout)
		defer cancel()
		// Custom plans: from a statement's sixth run on a connection Postgres may switch to a generic plan,
		// which misjudges project_id = ANY(...) with a time range (up to 12 times slower).
		// One round trip for all statements (pgx sends a BeginQuery without arguments as a simple query).
		tx, err := m.deps.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: fmt.Sprintf("BEGIN READ ONLY; SET LOCAL plan_cache_mode = force_custom_plan; SET LOCAL statement_timeout = %d", queryTimeout.Milliseconds())})
		if err != nil {
			return fmt.Errorf("begin read: %w", err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read-only
		err = h(w, r.WithContext(context.WithValue(ctx, txKey{}, tx)))
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "57014" { // query_canceled
			return errTooSlow
		}
		if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
			return errTooSlow
		}
		return err
	}
}

// validText reports whether Postgres takes s as text: UTF-8 without NUL.
func validText(s string) bool { return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 }

// badText lists the parameters of qs that no query can take, as 422 field messages.
func badText(qs url.Values) map[string]string {
	bad := map[string]string{}
	for k, vs := range qs {
		if !validText(k) || slices.ContainsFunc(vs, func(v string) bool { return !validText(v) }) {
			bad[strings.ToValidUTF8(k, "?")] = "must be UTF-8 text without NUL characters"
		}
	}
	return bad
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// db is the read transaction of the request (see read), else the pool (background work).
func (m *Module) db(ctx context.Context) querier {
	if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return tx
	}
	return m.deps.Pool
}

// Response types (types.ts mirrors them).

type VolumeBucket struct {
	T      time.Time `json:"t"`
	Count  int64     `json:"count"`
	Errors int64     `json:"errors"`
}

type Overview struct {
	Interval   int64          `json:"interval"`
	Logs       []VolumeBucket `json:"logs"`
	Spans      []VolumeBucket `json:"spans"`
	LogCount   int64          `json:"logCount"`
	ErrorLogs  int64          `json:"errorLogs"`
	SpanCount  int64          `json:"spanCount"`
	ErrorSpans int64          `json:"errorSpans"`
	// SetUp: the projects in scope hold any log, span or metric point (any time, any environment).
	SetUp bool `json:"setUp"`
}

type LogRecord struct {
	ProjectID      string          `json:"-"`
	Project        string          `json:"project" db:"-"`
	ID             string          `json:"id"`
	Timestamp      time.Time       `json:"timestamp"`
	ObservedAt     time.Time       `json:"observedAt"`
	SeverityNumber int16           `json:"severityNumber"`
	SeverityText   string          `json:"severityText"`
	Body           string          `json:"body"`
	BodyJSON       json.RawMessage `json:"bodyJson"`
	TraceID        string          `json:"traceId"`
	SpanID         string          `json:"spanId"`
	Service        string          `json:"service"`
	Environment    string          `json:"environment"`
	Scope          string          `json:"scope"`
	Resource       json.RawMessage `json:"resource"`
	Attributes     json.RawMessage `json:"attributes"`
	ClientIP       string          `json:"-"`
	UserAgent      string          `json:"-"`
	// Client is derived at query time from client.address and user_agent.original (geo, browser).
	Client *clientinfo.Info `json:"client,omitempty" db:"-"`
}

type TraceSummary struct {
	ProjectID  string    `json:"-"`
	Project    string    `json:"project" db:"-"`
	TraceID    string    `json:"traceId"`
	RootName   string    `json:"rootName"`
	Service    string    `json:"service"`
	Start      time.Time `json:"start"`
	DurationMs float64   `json:"durationMs"`
	SpanCount  int64     `json:"spanCount"`
	ErrorCount int64     `json:"errorCount"`
	Services   []string  `json:"services"`
}

type Span struct {
	ProjectID     string           `json:"-"`
	Project       string           `json:"project" db:"-"`
	TraceID       string           `json:"traceId"`
	SpanID        string           `json:"spanId"`
	ParentSpanID  string           `json:"parentSpanId"`
	Name          string           `json:"name"`
	Kind          int16            `json:"kind"`
	Start         time.Time        `json:"start"`
	End           time.Time        `json:"end"`
	DurationMs    float64          `json:"durationMs"`
	StatusCode    int16            `json:"statusCode"`
	StatusMessage string           `json:"statusMessage"`
	Service       string           `json:"service"`
	Environment   string           `json:"environment"`
	Scope         string           `json:"scope"`
	Resource      json.RawMessage  `json:"resource"`
	Attributes    json.RawMessage  `json:"attributes"`
	Events        json.RawMessage  `json:"events"`
	Links         json.RawMessage  `json:"links"`
	ClientIP      string           `json:"-"`
	UserAgent     string           `json:"-"`
	Client        *clientinfo.Info `json:"client,omitempty" db:"-"`
}

type MetricInfo struct {
	Name          string    `json:"name"`
	Type          string    `json:"type"`
	Unit          string    `json:"unit"`
	Description   string    `json:"description"`
	Temporality   string    `json:"temporality"`
	Monotonic     bool      `json:"monotonic"`
	Services      []string  `json:"services"`
	AttributeKeys []string  `json:"attributeKeys"`
	LastSeen      time.Time `json:"lastSeen"`
	// Projects that reported the metric (slugs); the catalog is merged by name across projects.
	Projects []string `json:"projects" db:"-"`
	// Aggs are the aggregations /metrics/query and alert rules accept for it, the default first.
	Aggs []string `json:"aggs" db:"-"`
}

type Point struct {
	T     time.Time `json:"t"`
	Value *float64  `json:"value"`
}

type Series struct {
	Group  *string `json:"group"`
	Points []Point `json:"points"`
}

type MetricSeries struct {
	Metric    MetricInfo `json:"metric"`
	Agg       string     `json:"agg"`
	Aggs      []string   `json:"aggs"` // available aggregations, the default first
	GroupBy   string     `json:"groupBy"`
	Interval  int64      `json:"interval"`
	Series    []Series   `json:"series"`
	Exemplars []Exemplar `json:"exemplars"` // newest first, at most 50
	// compare=previous: Previous[i] is Series[i] (the first maxCompare) over the preceding range of
	// equal length, its points shifted onto the current buckets.
	Previous []Series `json:"previous,omitempty"`
}

type ServiceSummary struct {
	Project   string  `json:"project"`
	Name      string  `json:"name"`
	Requests  int64   `json:"requests"`
	Errors    int64   `json:"errors"`
	ErrorRate float64 `json:"errorRate"` // errors / requests, 0..1
	Rate      float64 `json:"rate"`      // requests per second over the range
	P95Ms     float64 `json:"p95Ms"`
	Spans     int64   `json:"spans"`
	Logs      int64   `json:"logs"`
}

type REDBucket struct {
	T        time.Time `json:"t"`
	Requests int64     `json:"requests"`
	Errors   int64     `json:"errors"`
	P95Ms    *float64  `json:"p95Ms"`
}

type Operation struct {
	Name     string  `json:"name"`
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	P95Ms    float64 `json:"p95Ms"`
}

type ServiceDetail struct {
	Name       string      `json:"name"`
	Interval   int64       `json:"interval"`
	Buckets    []REDBucket `json:"buckets"`
	Operations []Operation `json:"operations"`
}

// Query building.

// args collects query arguments; add returns the placeholder.
type args []any

func (a *args) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

var (
	hex32Re = regexp.MustCompile(`^[0-9a-f]{32}$`)
	steps   = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute,
		30 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}
	severities = map[string]int{"trace": 1, "debug": 5, "info": 9, "warn": 13, "error": 17, "fatal": 21}
)

const maxRange = 31 * 24 * time.Hour

// query is the parsed common parameters of a request.
type query struct {
	qs       url.Values
	projects []string          // IDs the request covers (kernel.ProjectIDs)
	slugs    map[string]string // project ID -> slug
	env      string
	from, to time.Time
	step     time.Duration
	origin   time.Time // bucket origin; zero = the Unix epoch (alerts use one bucket starting at from)
	groups   int       // most series metricSeries returns, 0 = maxGroups, allGroups = every one (alerts)
	only     []*string // metricSeries reads only these groups (nil entry: the attribute is missing)
	noEx     bool      // metricSeries skips the exemplars
	bad      map[string]string
}

func parseQuery(r *http.Request, now time.Time) *query {
	q := &query{qs: r.URL.Query(), projects: kernel.ProjectIDs(r.Context()), slugs: kernel.ProjectSlugs(r.Context()), bad: map[string]string{}}
	q.env = q.qs.Get("env")
	q.to = now
	if s := q.qs.Get("to"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			q.bad["to"] = "must be an RFC 3339 time"
		}
		q.to = t
	}
	q.from = q.to.Add(-time.Hour)
	if s := q.qs.Get("from"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			q.bad["from"] = "must be an RFC 3339 time"
		}
		q.from = t
	}
	if len(q.bad) == 0 && (!q.from.Before(q.to) || q.to.Sub(q.from) > maxRange) {
		q.bad["from"] = "must be before to, at most 31 days"
	}
	q.step = stepFor(q.to.Sub(q.from))
	return q
}

// stepFor picks the bucket size for about 60 buckets over d.
func stepFor(d time.Duration) time.Duration {
	for _, s := range steps {
		if d/s <= 60 {
			return s
		}
	}
	return steps[len(steps)-1]
}

func (q *query) err() error {
	if len(q.bad) > 0 {
		return kernel.Invalid(q.bad)
	}
	return nil
}

// attrConds adds the attr filters (one condition each, see search.go: key=value, key!=value,
// key>N, key>=N, key<N, key<=N, key:*) on columns attributes and resource of alias t.
func (q *query) attrConds(a *args, t string) string {
	var sb strings.Builder
	for _, f := range q.qs["attr"] {
		k, op, v, ok := splitCond(f, len(f))
		if !ok {
			q.bad["attr"] = "must be key=value, key!=value, key>N, key>=N, key<N, key<=N or key:*"
			continue
		}
		sb.WriteString(" AND " + condSQL(a, t, k, op, v, "attr", q.bad))
	}
	return sb.String()
}

// page reads limit and cursor ("<RFC 3339 time>|<id>", base64url).
func (q *query) page() (limit int, after *time.Time, afterID string) {
	limit = 50
	if s := q.qs.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 200 {
			q.bad["limit"] = "must be between 1 and 200"
		}
		limit = n
	}
	s := q.qs.Get("cursor")
	if s == "" {
		return limit, nil, ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	ts, id, ok := strings.Cut(string(raw), "|")
	t, terr := time.Parse(time.RFC3339Nano, ts)
	if err != nil || !ok || terr != nil || id == "" || !validText(id) {
		q.bad["cursor"] = "is invalid"
		return limit, nil, ""
	}
	return limit, &t, id
}

func cursor(t time.Time, id string) *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(t.Format(time.RFC3339Nano) + "|" + id))
	return &c
}

// buckets returns the zero-filled bucket start times of the query range.
func (q *query) buckets() []time.Time {
	var out []time.Time
	start := q.from.Truncate(q.step)
	if !q.origin.IsZero() {
		start = q.origin
	}
	for t := start; t.Before(q.to); t = t.Add(q.step) {
		out = append(out, t.UTC())
	}
	return out
}

// bin is the SQL bucket expression for column col.
func (q *query) bin(a *args, col string) string {
	origin := "'epoch'"
	if !q.origin.IsZero() {
		origin = a.add(q.origin) + "::timestamptz"
	}
	return "date_bin(" + a.add(q.step.String()) + "::interval, " + col + ", " + origin + ")"
}

// volume counts rows of table t (time column col, error condition errCond) per bucket.
func (m *Module) volume(ctx context.Context, q *query, table, col, errCond, cond string, a args) ([]VolumeBucket, int64, int64, error) {
	return m.volumeOf(ctx, q, table, col, "count(*)", "count(*) FILTER (WHERE "+errCond+")", cond, a)
}

func (m *Module) volumeOf(ctx context.Context, q *query, table, col, count, errCount, cond string, a args) ([]VolumeBucket, int64, int64, error) {
	sql := "SELECT " + q.bin(&a, "t."+col) + ", " + count + ", " + errCount + " FROM observe." + table + " t WHERE " + cond +
		" GROUP BY 1"
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	got := map[int64][2]int64{}
	var total, errs int64
	var t time.Time
	var c, e int64
	if _, err := pgx.ForEachRow(rows, []any{&t, &c, &e}, func() error {
		got[t.Unix()] = [2]int64{c, e}
		total += c
		errs += e
		return nil
	}); err != nil {
		return nil, 0, 0, fmt.Errorf("volume %s: %w", table, err)
	}
	bs := q.buckets()
	out := make([]VolumeBucket, len(bs))
	for i, b := range bs {
		v := got[b.Unix()]
		out[i] = VolumeBucket{T: b, Count: v[0], Errors: v[1]}
	}
	return out, total, errs, nil
}

// spanVolume is volume for all spans, from the rollups where they cover the range (up to a minute
// beyond each edge, as red's span counts), else from the raw spans.
func (m *Module) spanVolume(ctx context.Context, q *query) ([]VolumeBucket, int64, int64, error) {
	var a args
	_, _, roll, err := m.rollupRange(ctx, q, true)
	if err != nil {
		return nil, 0, 0, err
	}
	if !roll {
		return m.volume(ctx, q, "spans", "start_time", "t.status_code = 2", q.base(&a, "start_time"), a)
	}
	qq := *q
	qq.from = q.from.Truncate(time.Minute)
	return m.volumeOf(ctx, q, "span_rollups", "minute", "sum(t.count)::bigint", "sum(t.errors)::bigint", qq.base(&a, "minute"), a)
}

// base is the project, time range and environment condition on alias t.
func (q *query) base(a *args, col string) string {
	c := "t.project_id = ANY(" + a.add(q.projects) + "::uuid[]) AND t." + col + " >= " + a.add(q.from) + " AND t." + col + " < " + a.add(q.to)
	if q.env != "" {
		c += " AND t.environment = " + a.add(q.env)
	}
	return c
}

func (m *Module) overview(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	if err := q.err(); err != nil {
		return err
	}
	o := Overview{Interval: int64(q.step.Seconds())}
	var a args
	var err error
	if o.Logs, o.LogCount, o.ErrorLogs, err = m.volume(r.Context(), q, "logs", "timestamp", "t.severity_number >= 17", q.base(&a, "timestamp"), a); err != nil {
		return err
	}
	if o.Spans, o.SpanCount, o.ErrorSpans, err = m.spanVolume(r.Context(), q); err != nil {
		return err
	}
	// ponytail: within retention only; a project silent for longer than the retention counts as not set up again.
	if err := m.db(r.Context()).QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM observe.logs WHERE project_id = ANY($1::uuid[]))
		OR EXISTS (SELECT 1 FROM observe.spans WHERE project_id = ANY($1::uuid[])) OR EXISTS (SELECT 1 FROM observe.metric_points WHERE project_id = ANY($1::uuid[]))`,
		q.projects).Scan(&o.SetUp); err != nil {
		return fmt.Errorf("any telemetry: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, o)
	return nil
}

// logFilter is the WHERE condition of a log search.
func (q *query) logFilter(a *args) string {
	c := q.base(a, "timestamp")
	if s := q.qs.Get("q"); s != "" {
		if n, err := parseSearch(s); err != nil {
			q.bad["q"] = err.Error()
		} else {
			c += " AND " + n.sql(a, "t", "q", q.bad)
		}
	}
	if s := q.qs.Get("severity"); s != "" {
		n, ok := severities[s]
		if !ok {
			q.bad["severity"] = "must be trace, debug, info, warn, error or fatal"
		}
		// Unset severity (0, no number or known text at ingest) is no level: trace, the lowest, keeps it.
		if n > severities["trace"] {
			c += " AND t.severity_number >= " + a.add(n)
		}
	}
	if s := q.qs.Get("service"); s != "" {
		c += " AND t.service = " + a.add(s)
	}
	if s := q.qs.Get("traceId"); s != "" {
		b, err := hex.DecodeString(s)
		if err != nil || !hex32Re.MatchString(s) {
			q.bad["traceId"] = "must be 32 lowercase hex characters"
		}
		c += " AND t.trace_id = " + a.add(b)
	}
	return c + q.attrConds(a, "t")
}

func (m *Module) listLogs(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.logFilter(&a)
	limit, after, afterID := q.page()
	if after != nil {
		n, err := strconv.ParseInt(afterID, 10, 64)
		if err != nil {
			q.bad["cursor"] = "is invalid"
		}
		cond += " AND (t.timestamp, t.id) < (" + a.add(*after) + ", " + a.add(n) + ")"
	}
	if err := q.err(); err != nil {
		return err
	}
	logs, err := m.queryLogs(r.Context(), q.slugs, newestLogsSQL(q, &a, logColsSQL, cond, limit+1), a)
	if err != nil {
		return err
	}
	var next *string
	if len(logs) > limit {
		logs = logs[:limit]
		last := logs[limit-1]
		next = cursor(last.Timestamp, last.ID)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"logs": logs, "nextCursor": next})
	return nil
}

// logColsSQL selects LogRecord columns (with client fields) of logs t; logSelectSQL reads them
// from observe.logs, the WHERE condition follows.
const (
	logColsSQL = `SELECT t.project_id::text, t.id::text, t.timestamp, t.observed_at, t.severity_number, t.severity_text, t.body, t.body_json,
		COALESCE(encode(t.trace_id, 'hex'), ''), COALESCE(encode(t.span_id, 'hex'), ''), t.service, t.environment, t.scope,
		t.resource, t.attributes, ` + clientSQL
	logSelectSQL = logColsSQL + ` FROM observe.logs t WHERE `
)

// newestLogsSQL selects cols (on alias t) of the n newest logs matching cond (logFilter), newest
// first: each project in index order (logs_time_idx), at most n each, then merged. With
// project_id = ANY(...) alone Postgres cannot use the index order and sorted every log of the
// range (1 s per million).
func newestLogsSQL(q *query, a *args, cols, cond string, n int) string {
	order := " ORDER BY t.timestamp DESC, t.id DESC LIMIT " + a.add(n)
	return cols + " FROM unnest(" + a.add(q.projects) + "::uuid[]) p(id), LATERAL (SELECT * FROM observe.logs t WHERE t.project_id = p.id AND " +
		cond + order + ") t" + order
}

// queryLogs runs a logSelectSQL query and fills each record's project slug and client info.
func (m *Module) queryLogs(ctx context.Context, slugs map[string]string, sql string, a args) ([]LogRecord, error) {
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	logs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[LogRecord])
	if err != nil {
		return nil, fmt.Errorf("query logs: %w", err)
	}
	for i := range logs {
		logs[i].Project = slugs[logs[i].ProjectID]
		logs[i].Client = client(logs[i].ClientIP, logs[i].UserAgent)
	}
	return logs, nil
}

func (m *Module) logHistogram(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.logFilter(&a)
	if err := q.err(); err != nil {
		return err
	}
	b, _, _, err := m.volume(r.Context(), q, "logs", "timestamp", "t.severity_number >= 17", cond, a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"interval": int64(q.step.Seconds()), "buckets": b})
	return nil
}

// spansOf matches spans s of trace t, in any project of the request (a trace may cross projects), near its root's time (the bound lets runtime partition
// pruning skip other days; spans more than an hour before or after their root are missed).
func (q *query) spansOf(a *args) string {
	return "s.project_id = ANY(" + a.add(q.projects) + "::uuid[]) AND s.trace_id = t.trace_id AND s.start_time >= t.start_time - interval '1 hour' AND s.start_time <= t.end_time + interval '1 hour'"
}

func (m *Module) listTraces(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.traceFilter(&a)
	limit, after, afterID := q.page()
	var id []byte
	if after != nil {
		var err error
		if id, err = hex.DecodeString(afterID); err != nil {
			q.bad["cursor"] = "is invalid"
		}
		cond += " AND (t.start_time, t.trace_id) < (" + a.add(*after) + ", " + a.add(id) + ")"
	}
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	traces, edge, err := m.queryTraces(ctx, q, cond, a, limit+1, after, id)
	if err != nil {
		return err
	}
	var next *string
	if len(traces) > limit {
		traces = traces[:limit]
		next = cursor(traces[limit-1].Start, traces[limit-1].TraceID)
	} else if edge != nil {
		next = cursor(edge.Start, edge.TraceID)
	}
	if err := m.traceStats(ctx, q.projects, traces); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"traces": traces, "nextCursor": next})
	return nil
}

// orphanRoot is true when span t is the root of a trace whose root span never arrived (an
// uninstrumented caller or proxy passed a traceparent): t, a server or consumer span with a
// parent, has no root span and no earlier server or consumer span in its trace, in any of projects
// (a placeholder; bounded like spansOf), so a trace that crosses projects is listed once. ponytail: a trace without a root and without any server or consumer span stays
// unlisted; widening that needs a time index on every span.
func orphanRoot(projects string) string {
	return `NOT EXISTS (SELECT 1 FROM observe.spans e
	WHERE e.project_id = ANY(` + projects + `::uuid[]) AND e.trace_id = t.trace_id AND e.start_time >= t.start_time - interval '1 hour' AND e.start_time <= t.end_time + interval '1 hour'
	AND (e.parent_span_id IS NULL OR (e.kind IN (2, 5) AND (e.start_time, e.span_id) < (t.start_time, t.span_id))))`
}

// traceCols are the TraceSummary columns of span t up to the stats traceStats fills.
const traceCols = "t.project_id::text, encode(t.trace_id, 'hex'), t.name, t.service, t.start_time, t.duration_ns / 1e6::float8"

// queryTraces lists the n newest traces whose root span t matches cond (traceFilter), newest
// first, below the cursor (after, afterID; nil for the first page): root spans, plus traces
// without a received root listed by their orphanRoot span. Those are searched among the newest
// server and consumer spans of each project, at most 20 per trace asked for (max 20000), read in
// index order (spans_red_idx) before cond and the orphan probe run on them; when that cap cuts
// the search, the list holds only traces down to edge, the last candidate read, and the next
// page continues below edge. Root spans are read the same way: per project in index order
// (spans_root_idx), at most n each, then merged, so "All projects" never sorts every root of
// the range. ponytail: the cap applies per project, so an unfiltered view of P projects reads up
// to P times it; merge the projects in one index scan if that gets slow.
func (m *Module) queryTraces(ctx context.Context, q *query, cond string, a args, n int, after *time.Time, afterID []byte) (traces []TraceSummary, edge *TraceSummary, err error) {
	const order = " ORDER BY t.start_time DESC, t.trace_id DESC"
	ra := slices.Clone(a)
	rows, _ := m.db(ctx).Query(ctx, "SELECT "+traceCols+", 0::bigint, 0::bigint, '{}'::text[] FROM unnest("+ra.add(q.projects)+"::uuid[]) p(id),"+
		" LATERAL (SELECT * FROM observe.spans t WHERE t.project_id = p.id AND "+cond+" AND t.parent_span_id IS NULL"+order+" LIMIT "+strconv.Itoa(n)+") t"+
		order+" LIMIT "+strconv.Itoa(n), ra...)
	traces, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TraceSummary])
	if err != nil {
		return nil, nil, fmt.Errorf("query traces: %w", err)
	}
	// Candidates: only the project, the range and the cursor, so the index scan stops after cap
	// rows however few of them match cond.
	oa := slices.Clone(a)
	scan := "t.project_id = p.id AND t.kind IN (2, 5) AND t.start_time >= " + oa.add(q.from) + " AND t.start_time < " + oa.add(q.to)
	if after != nil {
		scan += " AND t.start_time <= " + oa.add(*after) + " AND (t.start_time, t.trace_id) < (" + oa.add(*after) + ", " + oa.add(afterID) + ")"
	}
	if len(traces) == n {
		// Only orphans within the time span of the page of roots can be on the page.
		scan += " AND t.start_time >= " + oa.add(traces[n-1].Start)
	}
	// Ties within a trace come earliest span first, so a cut never separates an orphan root from
	// a later sibling of the same start time.
	limit := min(20*n, 20000)
	lim := strconv.Itoa(limit)
	projects := oa.add(q.projects)
	rows, _ = m.db(ctx).Query(ctx, "SELECT "+traceCols+", CASE WHEN t.parent_span_id IS NOT NULL AND "+cond+" THEN "+orphanRoot(projects)+" ELSE false END"+
		" FROM unnest("+projects+"::uuid[]) p(id), LATERAL (SELECT * FROM observe.spans t WHERE "+scan+order+", t.span_id LIMIT "+lim+") t"+
		order+", t.span_id LIMIT "+lim, oa...)
	tr := TraceSummary{Services: []string{}}
	var orphan bool
	read := 0
	_, err = pgx.ForEachRow(rows, []any{&tr.ProjectID, &tr.TraceID, &tr.RootName, &tr.Service, &tr.Start, &tr.DurationMs, &orphan}, func() error {
		if read++; read == limit {
			last := tr
			edge = &last
		}
		if orphan {
			traces = append(traces, tr)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("query orphan traces: %w", err)
	}
	byNewest := func(x, y TraceSummary) int {
		return cmp.Or(y.Start.Compare(x.Start), strings.Compare(y.TraceID, x.TraceID))
	}
	slices.SortFunc(traces, byNewest)
	if edge != nil {
		traces = slices.DeleteFunc(traces, func(t TraceSummary) bool { return byNewest(t, *edge) > 0 })
	}
	traces = traces[:min(len(traces), n)]
	for i := range traces {
		traces[i].Project = q.slugs[traces[i].ProjectID]
	}
	return traces, edge, nil
}

var spanKinds = map[string]int16{"internal": 1, "server": 2, "client": 3, "producer": 4, "consumer": 5}

// spanConds is the condition of spanName (exact) and spanKind (kind names, comma-separated) on
// spans of alias t; set reports whether either was given.
func (q *query) spanConds(a *args, t string) (cond string, set bool) {
	if s := q.qs.Get("spanName"); s != "" {
		cond += " AND " + t + ".name = " + a.add(s)
	}
	if s := q.qs.Get("spanKind"); s != "" {
		var kinds []int16
		for k := range strings.SplitSeq(s, ",") {
			n, ok := spanKinds[strings.TrimSpace(k)]
			if !ok {
				q.bad["spanKind"] = "must be internal, server, client, producer or consumer (comma-separated)"
			}
			kinds = append(kinds, n)
		}
		cond += " AND " + t + ".kind = ANY(" + a.add(kinds) + "::smallint[])"
	}
	return cond, cond != ""
}

// statusCond is the status filter (error|ok) on spans of alias t.
func (q *query) statusCond(t string) string {
	switch q.qs.Get("status") {
	case "":
	case "error":
		return " AND " + t + ".status_code = 2"
	case "ok":
		return " AND " + t + ".status_code <> 2"
	default:
		q.bad["status"] = "must be error or ok"
	}
	return ""
}

// spanFilter is the WHERE condition on spans t matched span by span (span alert rules,
// /spans/top): service, status, minDuration, q (span name contains), spanName, spanKind, attr,
// root (true: root spans only, one per trace with its root, as the trace list counts them;
// false: child spans only).
func (q *query) spanFilter(a *args) string {
	cond := q.base(a, "start_time")
	if s := q.qs.Get("service"); s != "" {
		cond += " AND t.service = " + a.add(s)
	}
	switch q.qs.Get("root") {
	case "":
	case "true":
		cond += " AND t.parent_span_id IS NULL"
	case "false":
		cond += " AND t.parent_span_id IS NOT NULL"
	default:
		q.bad["root"] = "must be true or false"
	}
	span, _ := q.spanConds(a, "t")
	return cond + q.statusCond("t") + q.durationName(a) + span + q.attrConds(a, "t")
}

// durationName is the condition of minDuration (ms) and q (name contains) on span t.
func (q *query) durationName(a *args) string {
	cond := ""
	if s := q.qs.Get("minDuration"); s != "" {
		ms, err := strconv.ParseFloat(s, 64)
		if err != nil || !(ms >= 0 && ms <= 1e12) {
			q.bad["minDuration"] = "must be a number of milliseconds"
		}
		cond += " AND t.duration_ns >= " + a.add(int64(ms*1e6))
	}
	if s := q.qs.Get("q"); s != "" {
		cond += " AND t.name ILIKE " + a.add(db.Contains(s))
	}
	return cond
}

// traceFilter is the WHERE condition of the trace list on root spans t (queryTraces adds which
// spans are roots). With spanName or spanKind, one span of the trace must match them together
// with service, status and attr (the counts of Services and their operations link here);
// without, each of service, status and attr may match a different span.
func (q *query) traceFilter(a *args) string {
	cond := q.base(a, "start_time")
	if span, set := q.spanConds(a, "s"); set {
		if s := q.qs.Get("service"); s != "" {
			span += " AND s.service = " + a.add(s)
		}
		span += q.statusCond("s") + q.attrConds(a, "s")
		cond += " AND EXISTS (SELECT 1 FROM observe.spans s WHERE " + q.spansOf(a) + span + ")"
	} else {
		if s := q.qs.Get("service"); s != "" {
			cond += " AND EXISTS (SELECT 1 FROM observe.spans s WHERE " + q.spansOf(a) + " AND s.service = " + a.add(s) + ")"
		}
		if st := q.statusCond("s"); st != "" {
			// Driven by the (few) error spans of the range, widened like spansOf: a semi or anti join
			// instead of one probe per root span.
			in := " IN "
			if q.qs.Get("status") == "ok" {
				in = " NOT IN "
			}
			cond += " AND t.trace_id" + in + "(SELECT s.trace_id FROM observe.spans s WHERE s.project_id = ANY(" + a.add(q.projects) + "::uuid[]) AND s.status_code = 2" +
				" AND s.start_time >= " + a.add(q.from.Add(-time.Hour)) + " AND s.start_time < " + a.add(q.to.Add(time.Hour)) + ")"
		}
		if len(q.qs["attr"]) > 0 {
			cond += " AND EXISTS (SELECT 1 FROM observe.spans s WHERE " + q.spansOf(a) + q.attrConds(a, "s") + ")"
		}
	}
	return cond + q.durationName(a)
}

// traceStats fills span and error counts and services of the listed traces.
func (m *Module) traceStats(ctx context.Context, projects []string, traces []TraceSummary) error {
	if len(traces) == 0 {
		return nil
	}
	ids := make([][]byte, len(traces))
	lo, hi := traces[0].Start, traces[0].Start
	for i, t := range traces {
		ids[i], _ = hex.DecodeString(t.TraceID)
		if t.Start.Before(lo) {
			lo = t.Start
		}
		hi = maxTime(hi, t.Start.Add(time.Duration(t.DurationMs*1e6)))
	}
	rows, _ := m.db(ctx).Query(ctx, `SELECT encode(trace_id, 'hex'), count(*), count(*) FILTER (WHERE status_code = 2),
			array_agg(DISTINCT service ORDER BY service)
		FROM observe.spans WHERE project_id = ANY($1::uuid[]) AND trace_id = ANY($2) AND start_time >= $3 AND start_time <= $4 GROUP BY 1`,
		projects, ids, lo.Add(-time.Hour), hi.Add(time.Hour))
	idx := make(map[string][]int, len(traces)) // a trace with several root spans is listed once per root
	for i, t := range traces {
		idx[t.TraceID] = append(idx[t.TraceID], i)
	}
	var id string
	var n, e int64
	var svc []string
	_, err := pgx.ForEachRow(rows, []any{&id, &n, &e, &svc}, func() error {
		for _, i := range idx[id] {
			traces[i].SpanCount, traces[i].ErrorCount, traces[i].Services = n, e, svc
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("trace stats: %w", err)
	}
	return nil
}

// clientSQL selects the client address and user agent of row t (semantic conventions, then
// their older names) for client().
const clientSQL = `COALESCE(t.attributes->>'client.address', t.attributes->>'source.address', t.attributes->>'http.client_ip', ''),
	COALESCE(t.attributes->>'user_agent.original', t.attributes->>'http.user_agent', '')`

// client looks up geolocation and the parsed user agent; nil when neither is known.
// ponytail: at query time, per listed row (LRU-cached user agents, in-memory geo databases); store
// it at ingest if lists ever need to filter by country.
func client(ip, ua string) *clientinfo.Info {
	if ip == "" && ua == "" {
		return nil
	}
	addr, _ := netip.ParseAddr(ip) // host names and "ip:port" stay without geo
	info := clientinfo.Lookup(addr, ua)
	if info == (clientinfo.Info{}) {
		return nil
	}
	return &info
}

const maxTraceSpans = 10000

var errTraceNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Trace not found.")

func (m *Module) trace(w http.ResponseWriter, r *http.Request) error {
	s := r.PathValue("traceId")
	if !hex32Re.MatchString(s) {
		return errTraceNotFound
	}
	id, _ := hex.DecodeString(s)
	ctx := r.Context()
	qs, bad := r.URL.Query(), map[string]string{}
	a := args{kernel.ProjectIDs(ctx), id}
	cond := ""
	if v := qs.Get("status"); v == "error" {
		cond += " AND status_code = 2"
	} else if v != "" {
		bad["status"] = "must be error"
	}
	if v := qs.Get("service"); v != "" {
		cond += " AND service = " + a.add(v)
	}
	if v := qs.Get("spanName"); v != "" {
		cond += " AND name = " + a.add(v)
	}
	limit := maxTraceSpans
	if v := qs.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxTraceSpans {
			bad["limit"] = fmt.Sprintf("must be between 1 and %d", maxTraceSpans)
		}
		limit = n
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	rows, _ := m.db(ctx).Query(ctx, `SELECT project_id::text, encode(trace_id, 'hex'), encode(span_id, 'hex'), COALESCE(encode(parent_span_id, 'hex'), ''),
			name, kind, start_time, end_time, duration_ns / 1e6::float8, status_code, status_message, service, environment, scope,
			resource, attributes, events, links, `+clientSQL+`
		FROM observe.spans t WHERE project_id = ANY($1::uuid[]) AND trace_id = $2`+cond+` ORDER BY start_time, span_id LIMIT `+a.add(limit), a...)
	spans, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Span])
	if err != nil {
		return fmt.Errorf("query trace: %w", err)
	}
	total := len(spans)
	if cond != "" || total == limit {
		if err := m.db(ctx).QueryRow(ctx, `SELECT count(*) FROM observe.spans WHERE project_id = ANY($1::uuid[]) AND trace_id = $2`, a[0], id).Scan(&total); err != nil {
			return fmt.Errorf("count trace spans: %w", err)
		}
	}
	if total == 0 {
		return errTraceNotFound
	}
	slugs := kernel.ProjectSlugs(ctx)
	for i := range spans {
		spans[i].Project = slugs[spans[i].ProjectID]
		spans[i].Client = client(spans[i].ClientIP, spans[i].UserAgent)
	}
	if spans == nil {
		spans = []Span{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"traceId": s, "spans": spans, "total": total})
	return nil
}

const metricColumnsSQL = "name, type, unit, description, temporality, monotonic, services, attribute_keys, last_seen"

// catalog lists the metric catalog of projects merged by name (name "" = all metrics): type,
// unit and description of the most recently seen project, services and attribute keys united.
func (m *Module) catalog(ctx context.Context, projects []string, slugs map[string]string, name string) ([]MetricInfo, error) {
	return m.catalogWhere(ctx, projects, slugs, name, "", "")
}

// catalogWhere is catalog narrowed to names containing search and metrics reported by service.
func (m *Module) catalogWhere(ctx context.Context, projects []string, slugs map[string]string, name, search, service string) ([]MetricInfo, error) {
	pattern := ""
	if search != "" {
		pattern = db.Contains(search)
	}
	rows, _ := m.db(ctx).Query(ctx, "SELECT project_id::text, "+metricColumnsSQL+` FROM observe.metrics
		WHERE project_id = ANY($1::uuid[]) AND ($2 = '' OR name = $2) AND ($3 = '' OR name ILIKE $3) AND ($4 = '' OR $4 = ANY(services))
		ORDER BY name, last_seen DESC LIMIT 20000`, projects, name, pattern, service)
	var out []MetricInfo
	var pid string
	var mi MetricInfo
	_, err := pgx.ForEachRow(rows, []any{&pid, &mi.Name, &mi.Type, &mi.Unit, &mi.Description, &mi.Temporality, &mi.Monotonic, &mi.Services, &mi.AttributeKeys, &mi.LastSeen}, func() error {
		if n := len(out); n > 0 && out[n-1].Name == mi.Name {
			last := &out[n-1]
			last.Services = union(last.Services, mi.Services)
			last.AttributeKeys = union(last.AttributeKeys, mi.AttributeKeys)
			last.Projects = append(last.Projects, slugs[pid])
			return nil
		}
		mi.Projects = []string{slugs[pid]}
		out = append(out, mi)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("query metrics: %w", err)
	}
	for i := range out {
		out[i].Aggs = aggsFor(out[i])
	}
	return out, nil
}

// union merges sorted string sets, keeping at most 50 (like the catalog columns).
func union(a, b []string) []string {
	out := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(a), b...))))
	return out[:min(len(out), 50)]
}

func (m *Module) listMetrics(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	list, err := m.catalogWhere(r.Context(), kernel.ProjectIDs(r.Context()), kernel.ProjectSlugs(r.Context()), "", qs.Get("q"), qs.Get("service"))
	if err != nil {
		return err
	}
	if list == nil {
		list = []MetricInfo{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"metrics": list})
	return nil
}

var errMetricNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Metric not found.")

// aggsFor lists the aggregations a metric offers, the default first. Monotonic sums default to
// rate; rate and increase are computed from deltas, so cumulative series are converted (per
// series, resets detected by a new start time or a falling value).
func aggsFor(mi MetricInfo) []string {
	switch mi.Type {
	case "histogram", "exponential_histogram":
		return []string{"avg", "p50", "p95", "p99", "count", "rate", "sum", "min", "max"}
	case "summary":
		return []string{"avg", "p50", "p95", "p99", "count", "rate", "sum"}
	case "sum":
		if mi.Monotonic {
			return []string{"rate", "increase", "avg", "sum", "min", "max"}
		}
		if mi.Temporality == "delta" {
			return []string{"sum", "avg", "min", "max"}
		}
	}
	return []string{"avg", "sum", "min", "max"}
}

const (
	maxGroups     = 10
	allGroups     = math.MaxInt
	maxMetricRows = 200000 // result rows of a metric query: groups x buckets x histogram buckets
)

var errMetricTooLarge = kernel.Errorf(http.StatusUnprocessableEntity, "query_too_large", "Too many groups in this range: narrow the time range, add filters or group by another attribute.")

func (m *Module) queryMetric(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := parseQuery(r, time.Now())
	name := q.qs.Get("name")
	if name == "" {
		q.bad["name"] = "is required"
	}
	if err := q.err(); err != nil {
		return err
	}
	list, err := m.catalog(ctx, q.projects, q.slugs, name)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errMetricNotFound
	}
	compare := q.qs.Get("compare")
	if compare != "" && compare != "previous" {
		q.bad["compare"] = "must be previous"
		return q.err()
	}
	out, err := m.metricSeries(ctx, q, list[0], q.qs.Get("agg"), q.qs.Get("groupBy"), q.qs.Get("service"), q.qs["attr"])
	if err != nil {
		return err
	}
	if compare != "" {
		if err := m.comparePrevious(ctx, q, list[0], out); err != nil {
			return err
		}
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

const maxCompare = 5

// comparePrevious fills out.Previous: the same query over the range of equal length before q's,
// bucketed on the current buckets shifted back (so the points line up after shifting forward).
// ponytail: a group outside the previous range's top maxGroups gets an empty series.
func (m *Module) comparePrevious(ctx context.Context, q *query, info MetricInfo, out *MetricSeries) error {
	d := q.to.Sub(q.from)
	prev := *q
	prev.noEx = true
	prev.from, prev.to = q.from.Add(-d), q.to.Add(-d)
	prev.origin = q.from.Truncate(q.step).Add(-d)
	if !q.origin.IsZero() {
		prev.origin = q.origin.Add(-d)
	}
	ps, err := m.metricSeries(ctx, &prev, info, out.Agg, out.GroupBy, q.qs.Get("service"), q.qs["attr"])
	if err != nil {
		return err
	}
	out.Previous = []Series{}
	for _, s := range out.Series[:min(len(out.Series), maxCompare)] {
		p := Series{Group: s.Group, Points: make([]Point, len(s.Points))}
		for j := range p.Points {
			p.Points[j].T = s.Points[j].T
		}
		for _, x := range ps.Series {
			if (x.Group == nil) != (s.Group == nil) || (x.Group != nil && *x.Group != *s.Group) {
				continue
			}
			for j, pt := range x.Points {
				if j < len(p.Points) {
					p.Points[j].Value = pt.Value
				}
			}
		}
		out.Previous = append(out.Previous, p)
	}
	return nil
}

// Exemplar is a sample of a metric point linked to the trace that produced it.
type Exemplar struct {
	Time       time.Time       `json:"time"`
	Value      *float64        `json:"value"`
	TraceID    string          `json:"traceId"`
	SpanID     string          `json:"spanId"`
	Attributes json.RawMessage `json:"attributes"`
	Service    string          `json:"service"`
	ProjectID  string          `json:"-"`
	Project    string          `json:"project" db:"-"`
}

const maxExemplarRows = 50

// metricSeries aggregates metric info over q's range in q's buckets. Invalid parameters are
// returned as a 422.
func (m *Module) metricSeries(ctx context.Context, q *query, info MetricInfo, agg, groupBy, service string, attrFilters []string) (*MetricSeries, error) {
	aggs := aggsFor(info)
	if agg == "" {
		agg = aggs[0]
	}
	if !slices.Contains(aggs, agg) {
		q.bad["agg"] = "must be one of " + strings.Join(aggs, ", ") + " for this metric"
	}
	// Per point (r.cum below): senders of one metric may differ. The catalog's temporality is the last
	// sender's and only stands in for points stored without their own.
	cum := "COALESCE(t.cumulative, " + strconv.FormatBool(info.Temporality == "cumulative") + ")"
	// Cumulative series need the point before the range to turn the first one into a delta.
	from := q.from
	if info.Type != "gauge" {
		q.from = from.Add(-max(q.step, 5*time.Minute))
	}
	var a args
	cond := q.base(&a, "time") + " AND t.name = " + a.add(info.Name)
	q.from = from
	if service != "" {
		cond += " AND t.service = " + a.add(service)
	}
	attrs := func(a *args) (cond string) {
		for _, f := range attrFilters {
			op := " = "
			k, v, ok := strings.Cut(f, "=")
			if strings.HasSuffix(k, "!") {
				k, op = k[:len(k)-1], " IS DISTINCT FROM "
			}
			if !ok || k == "" {
				q.bad["attr"] = "must be key=value or key!=value"
				continue
			}
			cond += " AND t.attributes->>" + a.add(k) + op + a.add(v)
		}
		return cond
	}
	cond += attrs(&a)
	group := "NULL::text"
	switch groupBy {
	case "":
	case "service.name":
		group = "t.service"
	default:
		group = "t.attributes->>" + a.add(groupBy)
	}
	if groupBy != "" && q.groups == allGroups {
		group = "left(" + group + ", 200)" // like the groups of log and span rules: the key of observe.alert_groups is indexed
	}
	if err := q.err(); err != nil {
		return nil, err
	}
	if q.only != nil {
		cond += " AND array_position(" + a.add(q.only) + "::text[], " + group + ") IS NOT NULL"
	}
	groupArgs := slices.Clone(a)
	// delta is the increase of col since the previous point of its series (cumulative), or col.
	delta := func(col, prev, reset string) string {
		return "CASE WHEN NOT r.cum THEN " + col + " WHEN " + prev + " IS NULL THEN NULL WHEN r.restart OR " + reset + " THEN " + col + " ELSE " + col + " - " + prev + " END"
	}
	dv, dc, ds := delta("r.value", "r.pv", "r.value < r.pv"), delta("r.count", "r.pc", "r.count < r.pc"), delta("r.sum", "r.ps", "r.count < r.pc")
	// rate divides each delta by the bucket's length, or by the time the delta covers when that is
	// longer (a 60 s export in a 30 s bucket).
	perSec := " / GREATEST(" + strconv.FormatFloat(q.step.Seconds(), 'f', -1, 64) + "::float8, extract(epoch FROM r.time - CASE WHEN r.cum THEN r.pt ELSE r.start_time END)::float8)"
	inner := `SELECT t.time, ` + group + ` AS g, t.value, t.count, t.sum, t.min, t.max, t.bucket_counts, t.explicit_bounds, t.quantiles, t.start_time, ` + cum + ` AS cum,
			lag(t.time) OVER w AS pt, lag(t.explicit_bounds) OVER w AS pbounds, lag(t.value) OVER w AS pv, lag(t.count) OVER w AS pc, lag(t.sum) OVER w AS ps, lag(t.bucket_counts) OVER w AS pb,
			lag(t.start_time) OVER w IS DISTINCT FROM t.start_time AS restart
		FROM observe.metric_points t WHERE ` + cond + ` WINDOW w AS (PARTITION BY t.project_id, t.service, t.environment, t.attributes, ` + cum + ` ORDER BY t.time)`
	bin := q.bin(&a, "r.time")
	inRange := " WHERE r.time >= " + a.add(from)
	pct := map[string]float64{"p50": 0.5, "p95": 0.95, "p99": 0.99}[agg]
	hist := info.Type == "histogram" || info.Type == "exponential_histogram"
	var sql string
	switch {
	case pct > 0 && hist:
		// Bounds that moved (an exponential histogram that grew) have no matching previous buckets: that one interval is left out.
		bucket := "CASE WHEN NOT r.cum THEN u.c WHEN r.pc IS NULL THEN NULL WHEN r.restart OR r.count < r.pc THEN u.c WHEN r.pbounds IS DISTINCT FROM r.explicit_bounds THEN NULL ELSE u.c - COALESCE(r.pb[u.i], 0) END"
		// Per bucket layout: senders of one metric may use different bounds (merged in mergeBuckets).
		// A layout is keyed by its hash; its bounds come once, with bucket 1, not on every row.
		sql = "SELECT " + bin + ", r.g, u.i, sum(" + bucket + ")::float8, md5(r.explicit_bounds::text), CASE WHEN u.i = 1 THEN r.explicit_bounds END" +
			" FROM (" + inner + ") r, unnest(r.bucket_counts) WITH ORDINALITY u(c, i)" + inRange + " GROUP BY 1, 2, 3, r.explicit_bounds"
	default:
		expr := map[string]string{
			"avg": "avg(r.value)", "sum": "sum(r.value)", "min": "min(r.value)", "max": "max(r.value)",
			"rate": "sum((" + dv + ")" + perSec + ")", "increase": "sum(" + dv + ")",
		}[agg]
		if hist || info.Type == "summary" {
			expr = map[string]string{
				"avg": "sum(" + ds + ") / NULLIF(sum(" + dc + "), 0)", "sum": "sum(" + ds + ")", "count": "sum(" + dc + ")::float8",
				"rate": "sum((" + dc + ")" + perSec + ")", "min": "min(r.min)", "max": "max(r.max)",
				"p50": "avg((r.quantiles->>'0.5')::float8)", "p95": "avg((r.quantiles->>'0.95')::float8)", "p99": "avg((r.quantiles->>'0.99')::float8)",
			}[agg]
		}
		sql = "SELECT " + bin + ", r.g, 0::bigint, (" + expr + ")::float8, NULL::text, NULL::float8[] FROM (" + inner + ") r" + inRange + " GROUP BY 1, 2"
	}
	sql += " LIMIT " + strconv.Itoa(maxMetricRows+1)
	type key struct {
		t int64
		g string
	}
	vals := map[key]float64{}
	hists := map[key]map[string]*bucketSet{} // per bucket layout
	weight := map[string]int{}
	isNull := map[string]bool{}
	var t time.Time
	var g *string
	var i int64
	var v *float64
	var layout *string
	var bounds []float64
	n := 0
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	_, err := pgx.ForEachRow(rows, []any{&t, &g, &i, &v, &layout, &bounds}, func() error {
		if n++; n > maxMetricRows {
			return errMetricTooLarge
		}
		gs := ""
		if g != nil {
			gs = *g
		} else {
			isNull[gs] = true
		}
		weight[gs]++
		k := key{t.Unix(), gs}
		if i > 0 { // histogram bucket i (1-based) count
			if hists[k] == nil {
				hists[k] = map[string]*bucketSet{}
			}
			bk := ""
			if layout != nil {
				bk = *layout
			}
			h := hists[k][bk]
			if h == nil {
				h = &bucketSet{}
				hists[k][bk] = h
			}
			if i == 1 {
				h.bounds = bounds
			}
			for int64(len(h.counts)) < i {
				h.counts = append(h.counts, 0)
			}
			if v != nil {
				h.counts[i-1] = *v
			}
			return nil
		}
		if v != nil {
			vals[k] = *v
		}
		return nil
	})
	if errors.Is(err, errMetricTooLarge) && groupBy != "" && q.groups != allGroups && q.only == nil {
		// Too many groups to read them all: only the ones with the most points.
		gq := *q
		rows, _ := m.db(ctx).Query(ctx, "SELECT "+group+" FROM observe.metric_points t WHERE "+cond+" GROUP BY 1 ORDER BY count(*) DESC, 1 LIMIT "+
			strconv.Itoa(cmp.Or(q.groups, maxGroups)), groupArgs...)
		if gq.only, err = pgx.CollectRows(rows, pgx.RowTo[*string]); err != nil {
			return nil, fmt.Errorf("query metric groups: %w", err)
		}
		return m.metricSeries(ctx, &gq, info, agg, groupBy, service, attrFilters)
	}
	if errors.Is(err, errMetricTooLarge) {
		return nil, errMetricTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("query metric points: %w", err)
	}
	for k, sets := range hists {
		counts, bounds := mergeBuckets(slices.Collect(maps.Values(sets)))
		if p, ok := percentile(counts, bounds, pct); ok {
			vals[k] = p
		}
	}
	groups := slices.SortedFunc(maps.Keys(weight), func(x, y string) int {
		return cmp.Or(cmp.Compare(weight[y], weight[x]), strings.Compare(x, y))
	})
	groups = groups[:min(len(groups), cmp.Or(q.groups, maxGroups))]
	bs := q.buckets()
	out := &MetricSeries{Metric: info, Agg: agg, Aggs: aggs, GroupBy: groupBy, Interval: int64(q.step.Seconds()), Series: []Series{}, Exemplars: []Exemplar{}}
	for _, g := range groups {
		s := Series{Points: make([]Point, len(bs))}
		if groupBy != "" && !(g == "" && isNull[g]) { // no group: the attribute is missing
			s.Group = &g
		}
		for j, b := range bs {
			s.Points[j].T = b
			if v, ok := vals[key{b.Unix(), g}]; ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
				s.Points[j].Value = &v
			}
		}
		out.Series = append(out.Series, s)
	}
	if q.noEx {
		return out, nil
	}
	// Exemplars of the range (same filters), newest first.
	var ea args
	econd := q.base(&ea, "time") + " AND t.name = " + ea.add(info.Name) + " AND t.exemplars IS NOT NULL"
	if service != "" {
		econd += " AND t.service = " + ea.add(service)
	}
	econd += attrs(&ea)
	rows, _ = m.db(ctx).Query(ctx, `SELECT (e->>'time')::timestamptz, (e->>'value')::float8, COALESCE(e->>'traceId', ''), COALESCE(e->>'spanId', ''),
			COALESCE(e->'attributes', '{}'), t.service, t.project_id::text
		FROM observe.metric_points t, jsonb_array_elements(t.exemplars) e WHERE `+econd+` ORDER BY t.time DESC, (e->>'time')::timestamptz DESC LIMIT `+ea.add(maxExemplarRows), ea...)
	ex, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Exemplar])
	if err != nil {
		return nil, fmt.Errorf("query exemplars: %w", err)
	}
	for i := range ex {
		ex[i].Project = q.slugs[ex[i].ProjectID]
	}
	out.Exemplars = append(out.Exemplars, ex...)
	return out, nil
}

// percentile estimates the p quantile (0..1) from explicit histogram bucket counts, interpolating
// linearly inside the bucket (like Prometheus histogram_quantile). Bucket i covers
// (bounds[i-1], bounds[i]]; the first starts at 0 (or its upper bound if that is negative), the
// last (above the top bound) answers the top bound.
func percentile(counts, bounds []float64, p float64) (float64, bool) {
	var total float64
	for _, c := range counts {
		total += c
	}
	if total == 0 || len(bounds) == 0 {
		return 0, false
	}
	rank := p * total
	var cum float64
	for i, c := range counts {
		if cum+c >= rank && c > 0 {
			if i >= len(bounds) {
				return bounds[len(bounds)-1], true
			}
			lo := 0.0
			if i > 0 {
				lo = bounds[i-1]
			} else if bounds[0] < 0 {
				lo = bounds[0]
			}
			return lo + (bounds[i]-lo)*(rank-cum)/c, true
		}
		cum += c
	}
	return bounds[len(bounds)-1], true
}

// bucketSet is the bucket counts of one histogram layout (bounds); counts may stop early.
type bucketSet struct{ bounds, counts []float64 }

// maxLayouts caps the bucket layouts merged per point: senders control layouts, and merging is
// linear in each layout times the union of their bounds.
const maxLayouts = 4

// mergeBuckets combines histograms of different layouts into one over the union of their bounds.
// Each one's cumulative count is read at every union bound by interpolating linearly inside its
// buckets, as percentile does, so one layout comes back unchanged; its overflow (above its top
// bound) counts at its top bound. Layouts with unsorted bounds (invalid OTLP) are skipped; past
// maxLayouts only the ones with the most observations are merged.
func mergeBuckets(sets []*bucketSet) (counts, bounds []float64) {
	sets = slices.DeleteFunc(slices.Clone(sets), func(s *bucketSet) bool { return !slices.IsSorted(s.bounds) })
	if len(sets) == 0 {
		return nil, nil
	}
	if len(sets) == 1 {
		return sets[0].counts, sets[0].bounds
	}
	totals := make(map[*bucketSet]float64, len(sets))
	for _, s := range sets {
		for _, c := range s.counts {
			totals[s] += c
		}
	}
	if len(sets) > maxLayouts {
		slices.SortStableFunc(sets, func(x, y *bucketSet) int { return cmp.Compare(totals[y], totals[x]) })
		sets = sets[:maxLayouts]
	}
	for _, s := range sets {
		bounds = append(bounds, s.bounds...)
	}
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)
	cum := make([]float64, len(bounds)+1) // cumulative count at each union bound, then the total
	for _, s := range sets {
		cum[len(bounds)] += totals[s]
		s.addBelow(cum[:len(bounds)], bounds, totals[s])
	}
	counts = make([]float64, len(cum))
	prev := 0.0
	for j, c := range cum {
		counts[j], prev = c-prev, c
	}
	return counts, bounds
}

// addBelow adds to cum[j] the interpolated count of observations up to xs[j] (percentile's bucket
// model), in one pass: xs and s.bounds are both sorted.
func (s *bucketSet) addBelow(cum, xs []float64, total float64) {
	i, acc := 0, 0.0 // acc: the full buckets below bucket i
	for j, x := range xs {
		for i < len(s.bounds) && x >= s.bounds[i] {
			if i < len(s.counts) {
				acc += s.counts[i]
			}
			i++
		}
		if i == len(s.bounds) {
			cum[j] += total
			continue
		}
		b, lo, c := s.bounds[i], 0.0, 0.0
		if i < len(s.counts) {
			c = s.counts[i]
		}
		if i > 0 {
			lo = s.bounds[i-1]
		} else if b < 0 {
			lo = b
		}
		v := acc
		if x > lo {
			v += c * (x - lo) / (b - lo)
		}
		cum[j] += v
	}
}

// redSpans is the request condition: server and consumer spans (OTLP kinds 2 and 5).
const redSpans = " AND t.kind IN (2, 5)"

func (m *Module) listServices(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	// A service is a name within a project: the same name in two projects is two rows.
	byName := map[[2]string]*ServiceSummary{}
	get := func(pid, n string) *ServiceSummary {
		k := [2]string{pid, n}
		if byName[k] == nil {
			byName[k] = &ServiceSummary{Project: q.slugs[pid], Name: n}
		}
		return byName[k]
	}
	stats, err := m.red(ctx, q, redOpts{groups: []string{"t.project_id::text", "t.service"}, hist: true})
	if err != nil {
		return err
	}
	for k, st := range stats {
		s := get(k.g1, k.g2)
		s.Requests, s.Errors, s.P95Ms, s.Spans = st.requests, st.errors, st.p95(), st.spans
		if st.requests > 0 {
			s.ErrorRate = float64(st.errors) / float64(st.requests)
		}
		s.Rate = float64(st.requests) / q.to.Sub(q.from).Seconds()
	}
	var a args
	var pid, name string
	var n int64
	rows, _ := m.db(ctx).Query(ctx, "SELECT t.project_id::text, t.service, count(*) FROM observe.logs t WHERE "+q.base(&a, "timestamp")+" GROUP BY 1, 2 LIMIT 1000", a...)
	if _, err := pgx.ForEachRow(rows, []any{&pid, &name, &n}, func() error {
		get(pid, name).Logs = n
		return nil
	}); err != nil {
		return fmt.Errorf("query service logs: %w", err)
	}
	out := make([]ServiceSummary, 0, len(byName))
	for _, s := range byName {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(x, y ServiceSummary) int {
		if x.Requests != y.Requests {
			return int(y.Requests - x.Requests)
		}
		if x.Spans+x.Logs != y.Spans+y.Logs {
			return int((y.Spans + y.Logs) - (x.Spans + x.Logs))
		}
		return cmp.Or(strings.Compare(x.Name, y.Name), strings.Compare(x.Project, y.Project))
	})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"services": out})
	return nil
}

func (m *Module) service(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	name := r.PathValue("name")
	cond := func(a *args) string { return redSpans + " AND t.service = " + a.add(name) }
	stats, err := m.red(ctx, q, redOpts{bin: true, hist: true, extra: cond})
	if err != nil {
		return err
	}
	d := ServiceDetail{Name: name, Interval: int64(q.step.Seconds()), Operations: []Operation{}}
	for _, t := range q.buckets() {
		b := REDBucket{T: t}
		if st := stats[redKey{t: t.Unix()}]; st != nil && st.requests > 0 {
			b.Requests, b.Errors = st.requests, st.errors
			p := st.p95()
			b.P95Ms = &p
		}
		d.Buckets = append(d.Buckets, b)
	}
	// The top 20 operations by requests, then their histograms.
	byName, err := m.red(ctx, q, redOpts{groups: []string{"t.name"}, top: 20, extra: cond})
	if err != nil {
		return err
	}
	for k, st := range byName {
		d.Operations = append(d.Operations, Operation{Name: k.g1, Requests: st.requests, Errors: st.errors})
	}
	slices.SortFunc(d.Operations, func(x, y Operation) int {
		return cmp.Or(cmp.Compare(y.Requests, x.Requests), strings.Compare(x.Name, y.Name))
	})
	top := make([]string, len(d.Operations))
	for i, o := range d.Operations {
		top[i] = o.Name
	}
	hists, err := m.red(ctx, q, redOpts{groups: []string{"t.name"}, hist: true, extra: func(a *args) string { return cond(a) + " AND t.name = ANY(" + a.add(top) + "::text[])" }})
	if err != nil {
		return err
	}
	for i := range d.Operations {
		if st := hists[redKey{g1: d.Operations[i].Name}]; st != nil {
			d.Operations[i].P95Ms = st.p95()
		}
	}
	kernel.WriteJSON(w, http.StatusOK, d)
	return nil
}
