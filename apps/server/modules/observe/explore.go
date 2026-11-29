// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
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
	return m.fields(w, r, "SELECT t.attributes || t.resource AS a FROM observe.logs t WHERE "+cond+" ORDER BY t.timestamp DESC LIMIT "+a.add(fieldSample), a)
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
	return m.fields(w, r, "SELECT t.attributes || t.resource AS a FROM observe.spans t WHERE "+cond+" ORDER BY t.start_time DESC LIMIT "+a.add(fieldSample), a)
}

// fields counts keys and values of the attribute objects (column a) of sample.
func (m *Module) fields(w http.ResponseWriter, r *http.Request, sample string, a args) error {
	ctx := r.Context()
	var out FieldList
	if err := m.db(ctx).QueryRow(ctx, "SELECT count(*) FROM ("+sample+") s", a...).Scan(&out.Sampled); err != nil {
		return fmt.Errorf("field sample: %w", err)
	}
	// Values longer than 200 characters are not useful facets: counted for the key, not listed.
	rows, _ := m.db(ctx).Query(ctx, `SELECT e.key, CASE WHEN length(e.value) <= 200 THEN e.value END, count(*)
		FROM (`+sample+`) s, jsonb_each_text(s.a) e GROUP BY 1, 2 LIMIT 50000`, a...)
	byKey := map[string]*Field{}
	var k string
	var v *string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&k, &v, &n}, func() error {
		f := byKey[k]
		if f == nil {
			f = &Field{Key: k, Values: []FieldValue{}}
			byKey[k] = f
		}
		f.Count += n
		if v != nil {
			f.Values = append(f.Values, FieldValue{*v, n})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("fields: %w", err)
	}
	out.Fields = make([]Field, 0, len(byKey))
	for _, f := range byKey {
		slices.SortFunc(f.Values, func(x, y FieldValue) int { return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Value, y.Value)) })
		f.Values = f.Values[:min(len(f.Values), topValues)]
		out.Fields = append(out.Fields, *f)
	}
	slices.SortFunc(out.Fields, func(x, y Field) int { return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Key, y.Key)) })
	out.Fields = out.Fields[:min(len(out.Fields), maxFields)]
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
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
	a = nil
	rows, _ = m.db(ctx).Query(ctx, `SELECT t.service, count(*) FILTER (WHERE t.kind IN (2, 5)), count(*) FILTER (WHERE t.kind IN (2, 5) AND t.status_code = 2),
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY t.duration_ns) FILTER (WHERE t.kind IN (2, 5)), 0) / 1e6
		FROM observe.spans t WHERE `+q.base(&a, "start_time")+" GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 1000", a...)
	nodes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[MapNode])
	if err != nil {
		return fmt.Errorf("service map nodes: %w", err)
	}
	if nodes == nil {
		nodes = []MapNode{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "edges": edges})
	return nil
}
