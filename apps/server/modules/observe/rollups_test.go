// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// withinBucket: got lies within one histogram bucket's width (rollups.go) of want.
func withinBucket(got, want float64) bool {
	return math.Abs(got-want) <= want*(math.Exp2(1.0/rollupSub)-1)
}

func TestDurationBucket(t *testing.T) {
	for _, ns := range []int64{2, 3, 1000, 999_999, 95_050_000, 1e12} {
		i := durationBucket(ns)
		lo, hi := math.Exp2(float64(i-1)/rollupSub), math.Exp2(float64(i)/rollupSub)
		if !(float64(ns) > lo*(1-1e-12) && float64(ns) <= hi*(1+1e-12)) {
			t.Errorf("%d in bucket %d (%g, %g]", ns, i, lo, hi)
		}
	}
	if durationBucket(0) != 0 || durationBucket(1) != 0 {
		t.Error("bucket 0")
	}
	if p, ok := histQuantile(map[int16]int64{durationBucket(5e6): 1}, 0.5); !ok || !withinBucket(p, 5) {
		t.Errorf("one span: %v", p)
	}
}

// The Services list and page and the service map read rollups for the whole minutes of a range and
// raw spans for its edges: counts match the raw spans exactly, p95 within a bucket; compaction
// changes nothing; another organization's spans never show.
func TestRollups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	web := e.project()
	api := e.sibling(web, "api")
	stranger := e.project()
	setSince := func(at time.Time) {
		if _, err := e.pool.Exec(ctx, `UPDATE observe.rollup_state SET since = $1`, at); err != nil {
			t.Fatal(err)
		}
	}
	setSince(time.Now().Add(-24 * time.Hour))

	t0 := time.Now().UTC().Add(-45 * time.Minute)
	for _, p := range []proj{web, api, stranger} {
		key := e.key(p, "observe")
		// Several exports per minute and key: several rollup rows per key until compaction.
		for batch := range 3 {
			var checkout, items, internal []*tracepb.Span
			for i := range 40 {
				at := t0.Add(time.Duration(i)*time.Minute + time.Duration(batch)*7*time.Second)
				d := time.Duration(1+(i*7+batch*13)%250) * time.Millisecond
				checkout = append(checkout, span(randID(16), nil, "POST /checkout", tracepb.Span_SPAN_KIND_SERVER, at, d, i%9 == 0))
				items = append(items, span(randID(16), nil, "GET /items", tracepb.Span_SPAN_KIND_CONSUMER, at.Add(time.Second), d/3, i%4 == 0))
				internal = append(internal, span(randID(16), randID(8), "work", tracepb.Span_SPAN_KIND_INTERNAL, at, d, true))
			}
			e.export("/v1/traces", key, spansOfRes("shop", "prod", append(checkout, internal...)...))
			e.export("/v1/traces", key, spansOfRes("queue", "prod", items...))
		}
	}

	// The exact values from the raw spans of the default range (the last hour).
	type exact struct {
		requests, errors, spans int64
		p95                     float64
	}
	raw := func(p proj, service, name string) exact {
		var x exact
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind IN (2, 5)), count(*) FILTER (WHERE kind IN (2, 5) AND status_code = 2), count(*),
				COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ns) FILTER (WHERE kind IN (2, 5)), 0) / 1e6
			FROM observe.spans WHERE project_id = $1 AND service = $2 AND ($3 = '' OR name = $3) AND start_time >= now() - interval '1 hour'`,
			p.id, service, name).Scan(&x.requests, &x.errors, &x.spans, &x.p95); err != nil {
			t.Fatal(err)
		}
		return x
	}
	type services struct{ Services []ServiceSummary }
	check := func(label string) {
		t.Helper()
		got := map[string]ServiceSummary{}
		for _, s := range get[services](e, web, "/services?project=api").Services {
			got[s.Project+"/"+s.Name] = s
		}
		if len(got) != 4 {
			t.Fatalf("%s: services %+v", label, got)
		}
		for _, p := range []proj{web, api} {
			for _, svc := range []string{"shop", "queue"} {
				s, want := got[p.slug+"/"+svc], raw(p, svc, "")
				if s.Requests != want.requests || s.Errors != want.errors || s.Spans != want.spans || !withinBucket(s.P95Ms, want.p95) {
					t.Errorf("%s: %s/%s %+v, want %+v", label, p.slug, svc, s, want)
				}
			}
		}
		// The overview counts all kinds.
		o := get[Overview](e, web, "/overview")
		var spans, failed int64
		if err := e.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status_code = 2) FROM observe.spans WHERE project_id = $1`, web.id).Scan(&spans, &failed); err != nil {
			t.Fatal(err)
		}
		if o.SpanCount != spans || o.ErrorSpans != failed {
			t.Errorf("%s: overview %d spans, %d errors, want %d, %d", label, o.SpanCount, o.ErrorSpans, spans, failed)
		}
		d := get[ServiceDetail](e, web, "/services/shop")
		var req, errs int64
		for _, b := range d.Buckets {
			req += b.Requests
			errs += b.Errors
		}
		want := raw(web, "shop", "POST /checkout")
		if req != want.requests || errs != want.errors || len(d.Operations) != 1 || d.Operations[0].Requests != want.requests || !withinBucket(d.Operations[0].P95Ms, want.p95) {
			t.Errorf("%s: shop detail %d %d %+v, want %+v", label, req, errs, d.Operations, want)
		}
		sm := get[struct{ Nodes []MapNode }](e, web, "/servicemap")
		if len(sm.Nodes) != 2 || sm.Nodes[1].Name != "shop" || sm.Nodes[1].Requests != want.requests || !withinBucket(sm.Nodes[1].P95Ms, want.p95) {
			t.Errorf("%s: map nodes %+v", label, sm.Nodes)
		}
	}
	check("rollups")
	setSince(time.Now().Add(time.Hour))
	check("raw")
	setSince(time.Now().Add(-24 * time.Hour))

	// Compaction merges the rows of each key into one; the answers stay the same.
	rows := func() (n, keys int) {
		if err := e.pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT (minute, service, name, kind)) FROM observe.span_rollups WHERE project_id = $1`, web.id).Scan(&n, &keys); err != nil {
			t.Fatal(err)
		}
		return n, keys
	}
	if n, keys := rows(); n <= keys {
		t.Fatalf("rows %d keys %d before compaction", n, keys)
	}
	if _, err := e.mod.compactRollups(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, keys := rows(); n != keys {
		t.Errorf("rows %d keys %d after compaction", n, keys)
	}
	check("compacted")

	// The whole minutes come from the rollups: without the raw spans the answer stays.
	before := get[services](e, web, "/services").Services
	if _, err := e.pool.Exec(ctx, `DELETE FROM observe.spans WHERE project_id = $1 AND start_time >= date_trunc('minute', now()) - interval '50 minutes'
		AND start_time < date_trunc('minute', now())`, web.id); err != nil {
		t.Fatal(err)
	}
	if after := get[services](e, web, "/services").Services; fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("services from rollups %+v, before %+v", after, before)
	}
}
