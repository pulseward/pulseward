// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
)

// Every shipped template is well-formed: unique IDs, known kinds and units, candidates whose
// aggregation exists for some metric type, sources naming an attribute, panels with a hint where
// a metric may be missing.
func TestDashboardTemplates(t *testing.T) {
	allAggs := []string{"avg", "sum", "min", "max", "count", "rate", "increase", "p50", "p95", "p99"}
	if len(dashboards) == 0 {
		t.Fatal("no templates")
	}
	ids := map[string]bool{}
	check := func(id string, c dashMetric, summary bool) {
		if c.Name == "" || !slices.Contains(allAggs, c.Agg) || (c.Unit != "" && !slices.Contains(dashUnits, c.Unit)) || (!summary && c.Unit == "") {
			t.Errorf("%s: candidate %+v", id, c)
		}
		if summary && c.GroupBy != "" {
			t.Errorf("%s: a summary candidate cannot group (%s)", id, c.Name)
		}
		for _, w := range c.Where {
			if k, _, ok := strings.Cut(w, "="); !ok || strings.TrimSuffix(k, "!") == "" {
				t.Errorf("%s: where %q", id, w)
			}
		}
	}
	for _, d := range dashboards {
		if d.ID == "" || ids[d.ID] || d.Title == "" || d.Instance == "" || d.Setup == "" || len(d.Sources) == 0 || len(d.Panels) == 0 {
			t.Errorf("template %+v", d.ID)
		}
		ids[d.ID] = true
		for _, s := range d.Sources {
			if s.Metric == "" || s.Attribute == "" {
				t.Errorf("%s: source %+v", d.ID, s)
			}
		}
		if len(d.Summary) > 4 {
			t.Errorf("%s: at most 4 summary figures", d.ID)
		}
		for _, s := range d.Summary {
			if s.Label == "" || !slices.Contains(dashUnits, s.Unit) || len(s.Metrics) == 0 {
				t.Errorf("%s: summary %+v", d.ID, s)
			}
			for _, c := range s.Metrics {
				check(d.ID+"/"+s.Label, c, true)
			}
			for _, c := range s.Max {
				check(d.ID+"/"+s.Label+"/max", c, true)
			}
		}
		panels := map[string]bool{}
		for _, p := range d.Panels {
			if p.ID == "" || panels[p.ID] || p.Title == "" || !slices.Contains(dashKinds, p.Kind) || len(p.Metrics) == 0 {
				t.Errorf("%s: panel %+v", d.ID, p.ID)
			}
			panels[p.ID] = true
			for _, c := range p.Metrics {
				check(d.ID+"/"+p.ID, c, false)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	cat := map[string]MetricInfo{
		"system.cpu.time":        {Name: "system.cpu.time", Type: "sum", Monotonic: true, Temporality: "cumulative", AttributeKeys: []string{"cpu", "cpu.mode", "host.name"}},
		"node_cpu_seconds_total": {Name: "node_cpu_seconds_total", Type: "sum", Monotonic: true, Temporality: "cumulative", AttributeKeys: []string{"cpu", "instance", "mode"}},
		"v8js.memory.heap.used":  {Name: "v8js.memory.heap.used", Type: "gauge", Services: []string{"web"}, AttributeKeys: []string{"v8js.heap.space.name"}},
	}
	host, _ := dashboardByID("host")
	cpu := host.Panels[slices.IndexFunc(host.Panels, func(p dashPanel) bool { return p.ID == "cpu" })]
	// v1 attribute names (cpu.mode) keep only that system.cpu.time candidate; node_exporter needs "instance".
	if c := resolve(cpu.Metrics, cat, "host.name", ""); len(c) != 1 || c[0].Name != "system.cpu.time" || c[0].GroupBy != "cpu.mode" {
		t.Errorf("host.name: %+v", c)
	}
	if c := resolve(cpu.Metrics, cat, "instance", ""); len(c) != 1 || c[0].Name != "node_cpu_seconds_total" {
		t.Errorf("instance: %+v", c)
	}
	node, _ := dashboardByID("nodejs")
	heap := node.Panels[slices.IndexFunc(node.Panels, func(p dashPanel) bool { return p.ID == "heap" })]
	if len(resolve(heap.Metrics, cat, "service.name", "web")) != 1 {
		t.Error("heap of web")
	}
	if len(resolve(heap.Metrics, cat, "service.name", "python-api")) != 0 {
		t.Error("a service that never reported the metric must not resolve")
	}
}

func TestDashboards(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Add(-time.Minute)
	gauge := func(name string, v float64, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
			{TimeUnixNano: ns(now), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: attrs}}}}}
	}
	sum := func(name string, v float64, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			DataPoints: []*metricspb.NumberDataPoint{{TimeUnixNano: ns(now), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: attrs}}}}}
	}
	counter := func(name string, v float64, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		m := sum(name, v, attrs...)
		m.GetSum().IsMonotonic = true
		return m
	}
	pgDatabase := func(name string, size float64) *metricspb.ResourceMetrics {
		res := testResource("otelcol", "prod")
		res.Attributes = append(res.Attributes, str("service.instance.id", "db:5432"), str("postgresql.database.name", name))
		return &metricspb.ResourceMetrics{Resource: res, ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			sum("postgresql.backends", 3), sum("postgresql.db_size", size)}}}}
	}
	hostRes := testResource("otelcol", "prod")
	hostRes.Attributes = append(hostRes.Attributes, str("host.name", "vm-1"))
	jsHost := testResource("api", "prod")
	jsHost.Attributes = append(jsHost.Attributes, str("host.name", "vm-2"))
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{
		{Resource: hostRes, ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			sum("system.memory.usage", 3e9, str("state", "used")),
			gauge("system.memory.utilization", 0.9, str("state", "used")),
			sum("system.memory.limit", 8e9),
			gauge("system.cpu.utilization", 0.75, str("state", "idle"), str("cpu", "cpu0")),
			gauge("system.cpu.utilization", 0.25, str("state", "user"), str("cpu", "cpu0")),
			counter("system.network.io", 100, str("direction", "receive"), str("device", "eth0")),
		}}}},
		// A second host from @opentelemetry/host-metrics names the CPU state differently.
		{Resource: jsHost, ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			sum("system.memory.usage", 1e9, str("system.memory.state", "used")),
			gauge("system.cpu.utilization", 0.4, str("system.cpu.state", "idle")),
			gauge("system.cpu.utilization", 0.6, str("system.cpu.state", "user")),
		}}}},
		{Resource: testResource("web", "prod"), ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			gauge("nodejs.eventloop.utilization", 0.2),
			gauge("v8js.memory.heap.used", 5e7, str("v8js.heap.space.name", "old_space")),
		}}}},
		// cAdvisor also reports its root cgroup, with an empty container name: not an instance.
		{Resource: testResource("cadvisor", "prod"), ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			counter("container_cpu_usage_seconds_total", 5, str("name", "")),
			counter("container_cpu_usage_seconds_total", 1, str("name", "db")),
		}}}},
		// The Collector's postgresql receiver names the database only in the resource.
		pgDatabase("shop", 2e9), pgDatabase("blog", 5e8),
	}})

	type list struct {
		Dashboards []struct {
			ID        string
			Instances []DashInstance
		}
	}
	l := get[list](e, p, "/dashboards")
	ids := []string{}
	for _, d := range l.Dashboards {
		ids = append(ids, d.ID)
	}
	if !slices.Equal(ids, []string{"host", "containers", "postgresql", "nodejs"}) {
		t.Fatalf("dashboards %v", ids)
	}
	if c := l.Dashboards[1].Instances; len(c) != 1 || c[0].Key != "name" || c[0].Value != "db" {
		t.Errorf("container instances %+v", c)
	}
	pg := l.Dashboards[2].Instances
	if len(pg) != 1 || pg[0].Value != "db:5432" {
		t.Fatalf("postgres instances %+v", pg)
	}
	if f := pg[0].Summary[3]; f.Label != "Largest database" || f.Value == nil || *f.Value != 2e9 {
		t.Errorf("largest database %+v", f)
	}
	h := l.Dashboards[0].Instances
	if len(h) != 2 || h[1].Value != "vm-2" {
		t.Fatalf("host instances %+v", h)
	}
	if f := h[1].Summary[0]; f.Label != "CPU" || f.Value == nil || math.Abs(*f.Value-0.6) > 1e-9 {
		t.Errorf("vm-2 cpu from the system.cpu.state candidate %+v", f)
	}
	if len(h) != 2 || h[0].Project != p.slug || h[0].Key != "host.name" || h[0].Value != "vm-1" || len(h[0].Summary) != 4 {
		t.Fatalf("host instances %+v", h)
	}
	fig := func(label string) DashFigure {
		return h[0].Summary[slices.IndexFunc(h[0].Summary, func(f DashFigure) bool { return f.Label == label })]
	}
	if f := fig("CPU"); f.Value == nil || math.Abs(*f.Value-0.25) > 1e-9 || f.Tone != "ok" {
		t.Errorf("cpu figure %+v", f)
	}
	if f := fig("Memory"); f.Value == nil || *f.Value != 0.9 || f.Tone != "warn" || f.Max == nil || *f.Max != 8e9 || len(f.Trend) < 25 || f.Trend[len(f.Trend)-1] == nil {
		t.Errorf("memory figure %+v", f)
	}
	if f := h[1].Summary[1]; f.Max != nil {
		t.Errorf("vm-2 memory without a limit metric %+v", f)
	}
	if f := fig("Disk"); f.Value != nil {
		t.Errorf("disk figure without data %+v", f)
	}
	if n := l.Dashboards[3].Instances; len(n) != 1 || n[0].Key != "service.name" || n[0].Value != "web" {
		t.Errorf("nodejs instances %+v", n)
	}
	if l := get[list](e, p, "/dashboards?service=web"); len(l.Dashboards) != 1 || l.Dashboards[0].ID != "nodejs" {
		t.Errorf("service filter %+v", l)
	}
	if l := get[list](e, other, "/dashboards"); len(l.Dashboards) != 0 {
		t.Errorf("other org sees %+v", l)
	}

	type detail struct{ Panels []DashPanel }
	d := get[detail](e, p, "/dashboards/host?key=host.name&value=vm-1")
	byID := func(id string) DashPanel {
		return d.Panels[slices.IndexFunc(d.Panels, func(x DashPanel) bool { return x.ID == id })]
	}
	if c := byID("cpu"); c.Metric != "system.cpu.utilization" || c.GroupBy != "state" || !slices.Equal(c.Attr, []string{"host.name=vm-1", "state!=idle"}) || c.Unit != "percent" {
		t.Errorf("cpu panel %+v", c)
	}
	if c := byID("disk"); c.Metric != "" || c.Hint == "" {
		t.Errorf("disk panel without metrics %+v", c)
	}
	// The resolved panel queries the metric endpoint: idle is filtered out.
	s := get[MetricSeries](e, p, "/metrics/query?name=system.cpu.utilization&agg=avg&groupBy=state&attr=host.name=vm-1&attr=state!%3Didle")
	if len(s.Series) != 1 || *s.Series[0].Group != "user" {
		t.Errorf("cpu series %+v", s.Series)
	}
	// Per instance, the first candidate with points of that instance wins.
	d2 := get[detail](e, p, "/dashboards/host?key=host.name&value=vm-2")
	if c := d2.Panels[0]; c.GroupBy != "system.cpu.state" || !slices.Equal(c.Attr, []string{"host.name=vm-2", "system.cpu.state!=idle"}) {
		t.Errorf("vm-2 cpu panel %+v", c)
	}
	// vm-2 sends host metrics but no network I/O: that panel is a hint. A silent instance keeps the chart.
	if c := d2.Panels[slices.IndexFunc(d2.Panels, func(x DashPanel) bool { return x.ID == "network" })]; c.Metric != "" || c.Hint == "" {
		t.Errorf("vm-2 network panel %+v", c)
	}
	d3 := get[detail](e, p, "/dashboards/host?key=host.name&value=vm-gone")
	if c := d3.Panels[slices.IndexFunc(d3.Panels, func(x DashPanel) bool { return x.ID == "network" })]; c.Metric != "system.network.io" {
		t.Errorf("silent instance network panel %+v", c)
	}
	nd := get[detail](e, p, "/dashboards/nodejs?key=service.name&value=web")
	if c := nd.Panels[slices.IndexFunc(nd.Panels, func(x DashPanel) bool { return x.ID == "utilization" })]; c.Service != "web" || len(c.Attr) != 0 {
		t.Errorf("service panel %+v", c)
	}
	for _, bad := range []string{"/dashboards/host", "/dashboards/host?key=mode&value=x", "/dashboards/host?key=host.name"} {
		if code, _, b := e.do("GET", p.api(bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	if code, _, _ := e.do("GET", p.api("/dashboards/nope?key=a&value=b"), map[string]string{"X-Test-User": p.owner}, nil); code != 404 {
		t.Errorf("unknown dashboard: %d", code)
	}
	// Another org's member resolves nothing of this org's metrics.
	if od := get[detail](e, other, "/dashboards/host?key=host.name&value=vm-1"); slices.ContainsFunc(od.Panels, func(x DashPanel) bool { return x.Metric != "" }) {
		t.Errorf("other org resolved %+v", od.Panels)
	}
}

// MySQL, Redis and nginx as the Collector's receivers (named by service.instance.id) and the
// Prometheus exporters send them: every figure has a value and every panel a query.
func TestInfrastructureDashboards(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Add(-time.Minute)
	point := func(at time.Time, v float64, attrs []*commonpb.KeyValue) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{TimeUnixNano: ns(at), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: attrs}
	}
	gauge := func(name string, v float64, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{point(now, v, attrs)}}}}
	}
	counter := func(name string, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true,
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			DataPoints:             []*metricspb.NumberDataPoint{point(now.Add(-30*time.Second), 10, attrs), point(now, 40, attrs)}}}}
	}
	server := func(instance string, metrics ...*metricspb.Metric) *metricspb.ResourceMetrics {
		res := testResource("host-metrics", "prod")
		res.Attributes = append(res.Attributes, str("service.instance.id", instance))
		return &metricspb.ResourceMetrics{Resource: res, ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: metrics}}}
	}
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{
		server("a:3306", counter("mysql.uptime"), counter("mysql.query.count"), counter("mysql.query.slow.count"),
			gauge("mysql.threads", 7, str("kind", "connected")), gauge("mysql.threads", 90, str("kind", "created")),
			counter("mysql.row_operations", str("operation", "read")), gauge("mysql.buffer_pool.usage", 2e7, str("status", "clean")),
			counter("mysql.buffer_pool.operations", str("operation", "reads"))),
		server("b:9104", gauge("mysql_up", 1), counter("mysql_global_status_queries"), counter("mysql_global_status_slow_queries"),
			gauge("mysql_global_status_threads_connected", 3), counter("mysql_global_status_innodb_row_ops_total", str("operation", "read")),
			gauge("mysql_global_status_innodb_buffer_pool_bytes_data", 2e7)),
		server("a:6379", counter("redis.uptime"), counter("redis.commands.processed"), gauge("redis.memory.used", 2e6), gauge("redis.maxmemory", 2e8),
			counter("redis.keyspace.hits"), counter("redis.keyspace.misses"), gauge("redis.clients.connected", 2), counter("redis.keys.evicted"),
			gauge("redis.db.keys", 5, str("db", "0"))),
		server("b:9121", gauge("redis_up", 1), counter("redis_commands_processed_total"), gauge("redis_memory_used_bytes", 2e6), gauge("redis_memory_max_bytes", 0),
			counter("redis_keyspace_hits_total"), counter("redis_keyspace_misses_total"), gauge("redis_connected_clients", 2), counter("redis_evicted_keys_total"),
			gauge("redis_db_keys", 5, str("db", "db0"))),
		server("a:80", counter("nginx.requests"), gauge("nginx.connections_current", 4, str("state", "active")), gauge("nginx.connections_current", 3, str("state", "waiting")),
			counter("nginx.connections_accepted"), counter("nginx.connections_handled")),
		server("b:9113", gauge("nginx_up", 1), counter("nginx_http_requests_total"), gauge("nginx_connections_active", 4),
			counter("nginx_connections_accepted"), counter("nginx_connections_handled")),
	}})

	l := get[struct {
		Dashboards []struct {
			ID        string
			Instances []DashInstance
		}
	}](e, p, "/dashboards")
	want := map[string][]string{"mysql": {"a:3306", "b:9104"}, "redis": {"a:6379", "b:9121"}, "nginx": {"a:80", "b:9113"}}
	if len(l.Dashboards) != len(want) {
		t.Fatalf("dashboards %+v", l.Dashboards)
	}
	for _, d := range l.Dashboards {
		names := []string{}
		for _, i := range d.Instances {
			names = append(names, i.Value)
			for _, f := range i.Summary {
				if f.Value == nil {
					t.Errorf("%s %s: no value for %s", d.ID, i.Value, f.Label)
				}
				if f.Label == "Connections" && i.Value == "a:3306" && f.Value != nil && *f.Value != 7 {
					t.Errorf("connections must count connected threads only: %v", *f.Value)
				}
				if f.Label == "Memory" && (f.Max != nil) != (i.Value == "a:6379") { // maxmemory 0 = no limit
					t.Errorf("%s memory max %v", i.Value, f.Max)
				}
			}
			detail := get[struct{ Panels []DashPanel }](e, p, "/dashboards/"+d.ID+"?key=service.instance.id&value="+i.Value)
			for _, x := range detail.Panels {
				// mysqld_exporter sends the pool's disk reads as a gauge, which has no rate.
				if missing := d.ID == "mysql" && x.ID == "disk_reads" && i.Value == "b:9104"; (x.Metric == "") != missing {
					t.Errorf("%s %s: panel %+v", d.ID, i.Value, x)
				}
			}
		}
		if !slices.Equal(names, want[d.ID]) {
			t.Errorf("%s instances %v", d.ID, names)
		}
	}
}
