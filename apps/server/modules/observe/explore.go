// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Field list (facets) and the service map.
//
//	GET /logs/fields (log filters)  -> FieldList: attribute and resource keys of the newest
//	    fieldSample matching records, each with its record count and top values.
//	GET /spans/fields?service=      -> FieldList of spans.
//	GET /servicemap                 -> {nodes: MapNode[], edges: MapEdge[]}: calls between services,
//	    from spans whose parent span belongs to another service (same project and trace).

const (
	fieldSample = 2000
	maxFields   = 100
	topValues   = 5
)

type FieldValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

type Field struct {
	Key    string       `json:"key"`
	Count  int64        `json:"count"` // sampled records that have the key
	Values []FieldValue `json:"values"`
}

type FieldList struct {
	Sampled int64   `json:"sampled"` // records looked at (at most fieldSample)
	Fields  []Field `json:"fields"`
}

func (m *Module) logFields(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.logFilter(&a)
	if err := q.err(); err != nil {
		return err
	}
	out, err := m.fields(r.Context(), newestLogsSQL(q, &a, "SELECT t.attributes || t.resource AS a", cond, fieldSample), a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// traceSample is how many of each project's newest root spans and newest server or consumer spans
// name the traces spanFields samples.
const traceSample = 500

// newestTraces selects the traces of those spans. No index orders all spans by time, so the
// newest ones are found through their traces (spans_red_idx, spans_root_idx, then spans_trace_idx).
func (q *query) newestTraces(a *args) string {
	pick := func(cond string) string {
		c := " AND t.start_time >= " + a.add(q.from) + " AND t.start_time < " + a.add(q.to)
		return "(SELECT t.project_id, t.trace_id FROM observe.spans t WHERE t.project_id = p.id" + c + cond + " ORDER BY t.start_time DESC LIMIT " + strconv.Itoa(traceSample) + ")"
	}
	red := redSpans
	if s := q.qs.Get("service"); s != "" {
		red += " AND t.service = " + a.add(s)
	}
	return "SELECT DISTINCT x.project_id, x.trace_id FROM unnest(" + a.add(q.projects) + "::uuid[]) p(id), LATERAL (" +
		pick(red) + " UNION ALL " + pick(" AND t.parent_span_id IS NULL") + ") x"
}

func (m *Module) spanFields(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	var a args
	cond := q.base(&a, "start_time")
	if s := q.qs.Get("service"); s != "" {
		cond += " AND t.service = " + a.add(s)
	}
	cond += q.attrConds(&a, "t")
	if err := q.err(); err != nil {
		return err
	}
	// The spans of the newest traces first; when those hold no full sample (rare attributes, few
	// spans), the newest spans of the whole range.
	const cols, newest = "SELECT t.attributes || t.resource AS a FROM ", " ORDER BY t.start_time DESC LIMIT "
	ta := slices.Clone(a)
	out, err := m.fields(r.Context(), cols+"("+q.newestTraces(&ta)+") n, LATERAL (SELECT * FROM observe.spans t WHERE t.project_id = n.project_id AND t.trace_id = n.trace_id AND "+
		cond+" OFFSET 0) t"+newest+ta.add(fieldSample), ta)
	if err == nil && out.Sampled < fieldSample {
		out, err = m.fields(r.Context(), cols+"observe.spans t WHERE "+cond+newest+a.add(fieldSample), a)
	}
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// fields counts keys and values of the attribute objects (column a) of sample.
func (m *Module) fields(ctx context.Context, sample string, a args) (FieldList, error) {
	var out FieldList
	// The row without a key counts the sample.
	// Values longer than 200 characters are not useful facets: counted for the key, not listed.
	rows, _ := m.db(ctx).Query(ctx, `WITH s AS MATERIALIZED (`+sample+`) SELECT NULL::text, NULL::text, count(*) FROM s UNION ALL
		(SELECT e.key, CASE WHEN length(e.value) <= 200 THEN e.value END, count(*) FROM s, jsonb_each_text(s.a) e GROUP BY 1, 2 LIMIT 50000)`, a...)
	byKey := map[string]*Field{}
	var k, v *string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&k, &v, &n}, func() error {
		if k == nil {
			out.Sampled = n
			return nil
		}
		f := byKey[*k]
		if f == nil {
			f = &Field{Key: *k, Values: []FieldValue{}}
			byKey[*k] = f
		}
		f.Count += n
		if v != nil {
			f.Values = append(f.Values, FieldValue{*v, n})
		}
		return nil
	}); err != nil {
		return out, fmt.Errorf("fields: %w", err)
	}
	out.Fields = make([]Field, 0, len(byKey))
	for _, f := range byKey {
		slices.SortFunc(f.Values, func(x, y FieldValue) int { return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Value, y.Value)) })
		f.Values = f.Values[:min(len(f.Values), topValues)]
		out.Fields = append(out.Fields, *f)
	}
	slices.SortFunc(out.Fields, func(x, y Field) int { return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Key, y.Key)) })
	out.Fields = out.Fields[:min(len(out.Fields), maxFields)]
	return out, nil
}

type MapNode struct {
	Name     string  `json:"name"`
	Requests int64   `json:"requests"` // server and consumer spans
	Errors   int64   `json:"errors"`
	P95Ms    float64 `json:"p95Ms"`
}

type MapEdge struct {
	Source string  `json:"source"`
	Target string  `json:"target"`
	Calls  int64   `json:"calls"`
	Errors int64   `json:"errors"`
	P95Ms  float64 `json:"p95Ms"`
}

const maxEdges = 500

func (m *Module) serviceMap(w http.ResponseWriter, r *http.Request) error {
	q := parseQuery(r, time.Now())
	if err := q.err(); err != nil {
		return err
	}
	ctx := r.Context()
	var a args
	// ponytail: a join of the range's spans with their parents (index spans_trace_idx); fine for
	// millions of spans per range, add per-minute edge rollups at ingest if it gets slow.
	sql := `SELECT p.service, t.service, count(*), count(*) FILTER (WHERE t.status_code = 2),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY t.duration_ns) / 1e6
		FROM observe.spans t JOIN observe.spans p ON p.project_id = t.project_id AND p.trace_id = t.trace_id AND p.span_id = t.parent_span_id
			AND p.start_time >= t.start_time - interval '1 hour' AND p.start_time <= t.start_time
		WHERE ` + q.base(&a, "start_time") + ` AND t.parent_span_id IS NOT NULL AND p.service <> t.service
		GROUP BY 1, 2 ORDER BY 3 DESC LIMIT ` + a.add(maxEdges)
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	edges, err := pgx.CollectRows(rows, pgx.RowToStructByPos[MapEdge])
	if err != nil {
		return fmt.Errorf("service map edges: %w", err)
	}
	if edges == nil {
		edges = []MapEdge{}
	}
	stats, err := m.red(ctx, q, redOpts{groups: []string{"t.service"}, hist: true})
	if err != nil {
		return err
	}
	nodes := make([]MapNode, 0, len(stats))
	for k, st := range stats {
		nodes = append(nodes, MapNode{Name: k.g1, Requests: st.requests, Errors: st.errors, P95Ms: st.p95()})
	}
	slices.SortFunc(nodes, func(x, y MapNode) int {
		return cmp.Or(cmp.Compare(y.Requests, x.Requests), cmp.Compare(x.Name, y.Name))
	})
	nodes = nodes[:min(len(nodes), 1000)]
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "edges": edges})
	return nil
}
