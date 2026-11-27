package observe

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Log context, exports and counts by field.
//
//	GET /logs/context?id=&at=&before=&after= -> LogContext: the record (id and timestamp from a
//	    LogRecord) and up to before/after (0..100, default 25) records of the same source around
//	    it, oldest first. Same source = same project and service and, from the resource,
//	    service.instance.id, else host.name and container.name where set. Only records within
//	    contextWindow of the record are read; more* says whether more exist there. A record of a
//	    project outside the request's scope answers 404. Filters (env, q, ...) do not apply.
//	GET /logs/export?format=csv|json (the /logs filters)   -> attachment, newest first, at most maxExport
//	GET /traces/export?format=csv|json (the /traces filters) -> attachment, likewise
//	    JSON: {logs|traces, truncated}. CSV cells starting with = + - @ get a leading '.
//	GET /logs/top?field= (the /logs filters)  -> TopField
//	GET /spans/top?field= (span filters: service, status error|ok, minDuration, q = span name,
//	    attr; each matched span by span, unlike the trace list) -> TopField
//	    field: an attribute key (record attribute, else resource), or a built-in: service.name,
//	    severity (logs), name and status (spans). Exact counts of the topN values over the range
//	    (a missing attribute is the value null), the rest summed as other, and per bucket.

const (
	contextWindow  = time.Hour
	contextDefault = 25
	maxContext     = 100
	maxExport      = 10000
	topN           = 10
	maxFieldLen    = 200
)

var errLogNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Log record not found.")

type LogContext struct {
	Log        LogRecord   `json:"log"`
	Before     []LogRecord `json:"before"`
	After      []LogRecord `json:"after"`
	MoreBefore bool        `json:"moreBefore"`
	MoreAfter  bool        `json:"moreAfter"`
	Window     int64       `json:"window"` // seconds read on each side of the record
}

// instanceKeys name a source's instance in the resource: the first, else the others together.
var instanceKeys = []string{"service.instance.id", "host.name", "container.name"}

func (m *Module) logContext(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	qs := r.URL.Query()
	bad := map[string]string{}
	id, err := strconv.ParseInt(qs.Get("id"), 10, 64)
	if err != nil {
		bad["id"] = "must be a log record id"
	}
	at, err := time.Parse(time.RFC3339Nano, qs.Get("at"))
	if err != nil {
		bad["at"] = "must be the record's RFC 3339 timestamp"
	}
	count := func(k string) int {
		s := qs.Get(k)
		if s == "" {
			return contextDefault
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > maxContext {
			bad[k] = fmt.Sprintf("must be between 0 and %d", maxContext)
		}
		return n
	}
	before, after := count("before"), count("after")
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	slugs := kernel.ProjectSlugs(ctx)
	var a args
	recs, err := m.queryLogs(ctx, slugs, logSelectSQL+"t.project_id = ANY("+a.add(kernel.ProjectIDs(ctx))+"::uuid[]) AND t.timestamp = "+a.add(at)+
		" AND t.id = "+a.add(id), a)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return errLogNotFound
	}
	out := LogContext{Log: recs[0], Before: []LogRecord{}, After: []LogRecord{}, Window: int64(contextWindow.Seconds())}
	rec := out.Log
	a = nil
	src := "t.project_id = " + a.add(rec.ProjectID) + "::uuid AND t.service = " + a.add(rec.Service)
	var res map[string]any
	_ = json.Unmarshal(rec.Resource, &res)
	for i, k := range instanceKeys {
		v, ok := res[k].(string)
		if !ok || v == "" {
			continue
		}
		b, _ := json.Marshal(map[string]string{k: v})
		src += " AND t.resource @> " + a.add(string(b)) + "::jsonb"
		if i == 0 {
			break
		}
	}
	// side reads up to n records before (<, newest first) or after (>, oldest first) the record.
	side := func(n int, cmp, order string) ([]LogRecord, bool, error) {
		if n == 0 {
			return []LogRecord{}, false, nil
		}
		b := slices.Clone(a)
		sql := logSelectSQL + src + " AND (t.timestamp, t.id) " + cmp + " (" + b.add(at) + ", " + b.add(id) + ") AND t.timestamp >= " + b.add(at.Add(-contextWindow)) +
			" AND t.timestamp <= " + b.add(at.Add(contextWindow)) + " ORDER BY t.timestamp " + order + ", t.id " + order + " LIMIT " + b.add(n+1)
		logs, err := m.queryLogs(ctx, slugs, sql, b)
		if err != nil {
			return nil, false, err
		}
		more := len(logs) > n
		return logs[:min(len(logs), n)], more, nil
	}
	if out.Before, out.MoreBefore, err = side(before, "<", "DESC"); err != nil {
		return err
	}
	slices.Reverse(out.Before)
	if out.After, out.MoreAfter, err = side(after, ">", "ASC"); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// exportFormat reads format (csv or json).
func (q *query) exportFormat() string {
	f := q.qs.Get("format")
	if f != "csv" && f != "json" {
		q.bad["format"] = "must be csv or json"
	}
	return f
}

// attachment names the download <what>-<org>-<time>.<format>.
func attachment(w http.ResponseWriter, r *http.Request, what, format string) {
	name := fmt.Sprintf("%s-%s-%s.%s", what, kernel.OrgFrom(r.Context()).Slug, time.Now().UTC().Format("20060102-150405"), format)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	}
}

// csvSafe defuses spreadsheet formulas in sender-controlled cells (CSV injection).
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func writeCSV(w http.ResponseWriter, header []string, rows [][]string) error {
	cw := csv.NewWriter(w)
	_ = cw.Write(header)
	for _, row := range rows {
		for i := range row {
			row[i] = csvSafe(row[i])
		}
		_ = cw.Write(row)
	}
	cw.Flush()
	return cw.Error()
}

func (m *Module) exportLogs(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	format := q.exportFormat()
	var a args
	cond := q.logFilter(&a)
	if err := q.err(); err != nil {
		return err
	}
	logs, err := m.queryLogs(r.Context(), q.slugs, logSelectSQL+cond+" ORDER BY t.timestamp DESC, t.id DESC LIMIT "+a.add(maxExport), a)
	if err != nil {
		return err
	}
	attachment(w, r, "logs", format)
	if format == "json" {
		if logs == nil {
			logs = []LogRecord{}
		}
		kernel.WriteJSON(w, http.StatusOK, map[string]any{"logs": logs, "truncated": len(logs) == maxExport})
		return nil
	}
	rows := make([][]string, len(logs))
	for i, l := range logs {
		sev := l.SeverityText
		if sev == "" {
			sev = severityLabel(l.SeverityNumber)
		}
		rows[i] = []string{l.Timestamp.UTC().Format(time.RFC3339Nano), l.Project, l.Service, sev, l.Body, string(l.Attributes), string(l.Resource)}
	}
	return writeCSV(w, []string{"time", "project", "service", "severity", "body", "attributes", "resource"}, rows)
}

func (m *Module) exportTraces(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	format := q.exportFormat()
	var a args
	cond := q.traceFilter(&a)
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	traces, err := m.queryTraces(ctx, q, cond+" ORDER BY t.start_time DESC, t.trace_id DESC LIMIT "+a.add(maxExport), a)
	if err != nil {
		return err
	}
	if err := m.traceStats(ctx, q.projects, traces); err != nil {
		return err
	}
	attachment(w, r, "traces", format)
	if format == "json" {
		if traces == nil {
			traces = []TraceSummary{}
		}
		kernel.WriteJSON(w, http.StatusOK, map[string]any{"traces": traces, "truncated": len(traces) == maxExport})
		return nil
	}
	rows := make([][]string, len(traces))
	for i, t := range traces {
		rows[i] = []string{t.Start.UTC().Format(time.RFC3339Nano), t.Project, t.TraceID, t.RootName, t.Service,
			strconv.FormatFloat(t.DurationMs, 'f', -1, 64), strconv.FormatInt(t.SpanCount, 10), strconv.FormatInt(t.ErrorCount, 10), strings.Join(t.Services, " ")}
	}
	return writeCSV(w, []string{"time", "project", "trace_id", "root_span", "service", "duration_ms", "spans", "errors", "services"}, rows)
}

// severityLabel names an OTLP SeverityNumber's level (severitySQL in Go).
func severityLabel(n int16) string {
	if n <= 0 {
		return "unset"
	}
	return [...]string{"trace", "debug", "info", "warn", "error", "fatal"}[min(5, (n-1)/4)]
}

const severitySQL = "CASE WHEN t.severity_number <= 0 THEN 'unset' WHEN t.severity_number <= 4 THEN 'trace' WHEN t.severity_number <= 8 THEN 'debug'" +
	" WHEN t.severity_number <= 12 THEN 'info' WHEN t.severity_number <= 16 THEN 'warn' WHEN t.severity_number <= 20 THEN 'error' ELSE 'fatal' END"

var (
	logFields  = map[string]string{"service.name": "t.service", "severity": severitySQL}
	spanFields = map[string]string{"service.name": "t.service", "name": "t.name",
		"status": "CASE t.status_code WHEN 2 THEN 'error' WHEN 1 THEN 'ok' ELSE 'unset' END"}
)

type TopValue struct {
	Value *string `json:"value"` // null: the attribute is missing
	Count int64   `json:"count"`
}

type TopBucket struct {
	T      time.Time `json:"t"`
	Counts []int64   `json:"counts"` // per value, in the order of TopField.values
	Other  int64     `json:"other"`
}

type TopField struct {
	Field    string      `json:"field"`
	Interval int64       `json:"interval"`
	Total    int64       `json:"total"`
	Values   []TopValue  `json:"values"`
	Other    int64       `json:"other"`
	Buckets  []TopBucket `json:"buckets"`
}

// fieldExpr is the SQL value of the field parameter on alias t: a built-in or an attribute key.
func (q *query) fieldExpr(a *args, builtins map[string]string) string {
	f := q.qs.Get("field")
	if expr, ok := builtins[f]; ok {
		return expr
	}
	if f == "" || len(f) > maxFieldLen || !searchKeyRe.MatchString(f) {
		q.bad["field"] = fmt.Sprintf("must be an attribute key of at most %d characters (letters, digits, _ . - / @)", maxFieldLen)
		return "NULL"
	}
	k := a.add(f)
	return "left(COALESCE(t.attributes->>" + k + ", t.resource->>" + k + "), 200)"
}

func (m *Module) topLogs(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.logFilter(&a)
	return m.top(w, r, q, "SELECT t.timestamp AS ts, "+q.fieldExpr(&a, logFields)+" AS v FROM observe.logs t WHERE "+cond, a)
}

func (m *Module) topSpans(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.base(&a, "start_time")
	if s := q.qs.Get("service"); s != "" {
		cond += " AND t.service = " + a.add(s)
	}
	switch q.qs.Get("status") {
	case "":
	case "error":
		cond += " AND t.status_code = 2"
	case "ok":
		cond += " AND t.status_code <> 2"
	default:
		q.bad["status"] = "must be error or ok"
	}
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
	cond += q.attrConds(&a, "t")
	return m.top(w, r, q, "SELECT t.start_time AS ts, "+q.fieldExpr(&a, spanFields)+" AS v FROM observe.spans t WHERE "+cond, a)
}

// top counts the values v of rows (columns ts, v): the topN overall, then per bucket.
func (m *Module) top(w http.ResponseWriter, r *http.Request, q *query, rows string, a args) error {
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	out := TopField{Field: q.qs.Get("field"), Interval: int64(q.step.Seconds()), Values: []TopValue{}}
	res, _ := m.db(ctx).Query(ctx, "SELECT v, count(*), (sum(count(*)) OVER ())::bigint FROM ("+rows+") s GROUP BY v ORDER BY 2 DESC, v NULLS LAST LIMIT "+strconv.Itoa(topN), a...)
	var v TopValue
	var listed int64
	if _, err := pgx.ForEachRow(res, []any{&v.Value, &v.Count, &out.Total}, func() error {
		out.Values = append(out.Values, v)
		listed += v.Count
		return nil
	}); err != nil {
		return fmt.Errorf("top values: %w", err)
	}
	out.Other = out.Total - listed
	vals := make([]*string, len(out.Values))
	for i, x := range out.Values {
		vals[i] = x.Value
	}
	// Index of the value among the top ones (array_position finds NULL too), 0 = other.
	sql := "SELECT " + q.bin(&a, "s.ts") + ", COALESCE(array_position(" + a.add(vals) + "::text[], s.v), 0), count(*) FROM (" + rows + ") s GROUP BY 1, 2"
	res, _ = m.db(ctx).Query(ctx, sql, a...)
	got := map[int64]*TopBucket{}
	var t time.Time
	var i, n int64
	if _, err := pgx.ForEachRow(res, []any{&t, &i, &n}, func() error {
		b := got[t.Unix()]
		if b == nil {
			b = &TopBucket{Counts: make([]int64, len(vals))}
			got[t.Unix()] = b
		}
		if i == 0 {
			b.Other += n
		} else {
			b.Counts[i-1] += n
		}
		return nil
	}); err != nil {
		return fmt.Errorf("top buckets: %w", err)
	}
	for _, bt := range q.buckets() {
		b := got[bt.Unix()]
		if b == nil {
			b = &TopBucket{Counts: make([]int64, len(vals))}
		}
		b.T = bt
		out.Buckets = append(out.Buckets, *b)
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}
