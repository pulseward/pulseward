// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Built-in dashboards: templates shipped with the binary (dashboards/*.json), shown when their
// metrics arrive. No stored state and no query language: every panel is a list of candidate
// metric queries (OTel conventions old and new, Prometheus exporters), the first one present wins,
// and its data comes from GET /metrics/query. A template applies where one of its sources (a
// metric plus the attribute naming an instance: a host, a service) has data.
//
//	GET /dashboards[?service=]  -> {dashboards: [{id, title, description, instance, instances: DashInstance[]}]}
//	    instances seen in the last hour of the range (at most 200 per template), each with its
//	    summary figures over the last 5 minutes; service= keeps service-keyed instances of that service.
//	GET /dashboards/{id}?key=&value= -> DashDetail: the panels resolved for one instance
//	    (key = its attribute, value = its name; project= narrows to its project).

//go:embed dashboards/*.json
var dashboardFiles embed.FS

type dashTemplate struct {
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Instance    string        `json:"instance"` // what one instance is called, e.g. "Host"
	Sources     []dashSource  `json:"sources"`
	Summary     []dashSummary `json:"summary"`
	Panels      []dashPanel   `json:"panels"`
	Setup       string        `json:"setup"` // shown when panels miss their metrics
}

// dashSource names an instance: values of attribute (service.name = the service) on metric.
type dashSource struct {
	Metric    string `json:"metric"`
	Attribute string `json:"attribute"`
}

type dashSummary struct {
	Label   string       `json:"label"`
	Unit    string       `json:"unit"`
	Warn    *float64     `json:"warn"`
	Danger  *float64     `json:"danger"`
	Metrics []dashMetric `json:"metrics"`
	// Max: candidates of the capacity behind the figure (bytes), e.g. a host's total memory or a
	// container's memory limit; the card then shows "used of max".
	Max []dashMetric `json:"max"`
}

type dashPanel struct {
	ID      string       `json:"id"`
	Title   string       `json:"title"`
	Kind    string       `json:"kind"` // line | stacked
	Hint    string       `json:"hint"` // shown when none of the metrics arrive
	Metrics []dashMetric `json:"metrics"`
}

// dashMetric is one candidate query: metric name, aggregation, optional group by and attribute
// filters (key=value, key!=value), the display unit (for summaries: overrides the figure's unit)
// and, for summaries, invert (1 - value).
type dashMetric struct {
	Name    string   `json:"name"`
	Agg     string   `json:"agg"`
	GroupBy string   `json:"groupBy"`
	Where   []string `json:"where"`
	Unit    string   `json:"unit"`
	Label   string   `json:"label"` // replaces the panel title for this candidate
	Invert  bool     `json:"invert"`
}

var (
	dashKinds = []string{"line", "stacked"}
	// dashUnits are the display units the web formats (percent: a 0..1 value).
	dashUnits = []string{"percent", "cores", "bytes", "bytes/s", "s", "ms", "/s", "count"}
)

// dashboards are the templates in file name order.
var dashboards = func() []dashTemplate {
	files, err := dashboardFiles.ReadDir("dashboards")
	if err != nil {
		panic(err)
	}
	var out []dashTemplate
	for _, f := range files {
		b, err := dashboardFiles.ReadFile("dashboards/" + f.Name())
		if err != nil {
			panic(err)
		}
		var t dashTemplate
		if err := json.Unmarshal(b, &t); err != nil {
			panic(fmt.Sprintf("dashboard %s: %v", f.Name(), err))
		}
		out = append(out, t)
	}
	return out
}()

func dashboardByID(id string) (dashTemplate, bool) {
	i := slices.IndexFunc(dashboards, func(t dashTemplate) bool { return t.ID == id })
	if i < 0 {
		return dashTemplate{}, false
	}
	return dashboards[i], true
}

// keys are the attributes the candidate needs besides the instance attribute.
func (c dashMetric) keys() []string {
	var out []string
	if c.GroupBy != "" {
		out = append(out, c.GroupBy)
	}
	for _, w := range c.Where {
		k, _, _ := strings.Cut(w, "=")
		out = append(out, strings.TrimSuffix(k, "!"))
	}
	return out
}

// resolve lists the candidates whose metric is in the catalog with the aggregation and every
// attribute it needs, including the instance attribute key, in template order; for
// service-keyed instances the metric must have been reported by service (catalog services, at
// most 50 per metric). The catalog is merged across senders, so which of them an instance's
// points match is decided against the points (hasData, summaries).
func resolve(cands []dashMetric, cat map[string]MetricInfo, key, service string) []dashMetric {
	var out []dashMetric
	for _, c := range cands {
		mi, ok := cat[c.Name]
		if !ok || !slices.Contains(aggsFor(mi), c.Agg) {
			continue
		}
		need := c.keys()
		if key == "service.name" {
			if service != "" && !slices.Contains(mi.Services, service) {
				continue
			}
		} else {
			need = append(need, key)
		}
		if !slices.ContainsFunc(need, func(k string) bool { return !slices.Contains(mi.AttributeKeys, k) }) {
			out = append(out, c)
		}
	}
	return out
}

// hasData says whether candidate c has points of the instance (key = value) with every attribute
// it needs in the last hour of q's range.
func (m *Module) hasData(ctx context.Context, q *query, c dashMetric, key, value string) (bool, error) {
	var a args
	from := q.from
	if q.to.Sub(from) > instanceWindow {
		from = q.to.Add(-instanceWindow)
	}
	cond := "t.project_id = ANY(" + a.add(q.projects) + "::uuid[]) AND t.time >= " + a.add(from) + " AND t.time < " + a.add(q.to) + " AND t.name = " + a.add(c.Name)
	if q.env != "" {
		cond += " AND t.environment = " + a.add(q.env)
	}
	if key == "service.name" {
		cond += " AND t.service = " + a.add(value)
	} else {
		cond += " AND t.attributes->>" + a.add(key) + " = " + a.add(value)
	}
	for _, k := range c.keys() {
		cond += " AND t.attributes ? " + a.add(k)
	}
	table, err := m.metricTable(ctx, from)
	if err != nil {
		return false, err
	}
	var ok bool
	if err := m.db(ctx).QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" t WHERE "+cond+")", a...).Scan(&ok); err != nil {
		return false, fmt.Errorf("query dashboard candidate: %w", err)
	}
	return ok, nil
}

// DashInstance is one host, service, ... a template shows.
type DashInstance struct {
	Project string       `json:"project"`
	Key     string       `json:"key"`
	Value   string       `json:"value"`
	Summary []DashFigure `json:"summary"`
	pid     string
}

// DashFigure is a summary value; Value is nil without data. Tone is ok, warn or danger where the
// template sets thresholds. Trend is the figure over the last hour (trendStep buckets, nil = no
// data), Max the capacity behind it in bytes (template `max`), when known.
type DashFigure struct {
	Label string     `json:"label"`
	Unit  string     `json:"unit"`
	Value *float64   `json:"value"`
	Tone  string     `json:"tone,omitempty"`
	Trend []*float64 `json:"trend,omitempty"`
	Max   *float64   `json:"max,omitempty"`
}

const (
	maxDashInstances = 200
	instanceWindow   = time.Hour
	trendWindow      = time.Hour
	trendStep        = 2 * time.Minute
)

func (m *Module) metricCatalog(ctx context.Context, projects []string) (map[string]MetricInfo, error) {
	list, err := m.catalog(ctx, projects, nil, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]MetricInfo, len(list))
	for _, mi := range list {
		out[mi.Name] = mi
	}
	return out, nil
}

func (m *Module) listDashboards(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := parseRange(r, time.Now(), maxMetricRange)
	if err := q.err(); err != nil {
		return err
	}
	service := q.qs.Get("service")
	cat, err := m.metricCatalog(ctx, q.projects)
	if err != nil {
		return err
	}
	type item struct {
		ID          string         `json:"id"`
		Title       string         `json:"title"`
		Description string         `json:"description"`
		Instance    string         `json:"instance"`
		Instances   []DashInstance `json:"instances"`
	}
	out := []item{}
	for _, t := range dashboards {
		var metrics, keys []string
		for _, s := range t.Sources {
			if _, ok := cat[s.Metric]; ok && (service == "" || s.Attribute == "service.name") {
				metrics, keys = append(metrics, s.Metric), append(keys, s.Attribute)
			}
		}
		if len(metrics) == 0 {
			continue
		}
		inst, err := m.instances(ctx, q, metrics, keys, service)
		if err != nil {
			return err
		}
		if len(inst) == 0 {
			continue
		}
		if err := m.summaries(ctx, q, t, cat, inst); err != nil {
			return err
		}
		out = append(out, item{t.ID, t.Title, t.Description, t.Instance, inst})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"dashboards": out})
	return nil
}

// instances lists the distinct (project, attribute, value) of the sources in the last hour of q's
// range, sorted. ponytail: a DISTINCT over an hour of raw points; a per-instance catalog at ingest
// if this shows up in query times.
func (m *Module) instances(ctx context.Context, q *query, metrics, keys []string, service string) ([]DashInstance, error) {
	var a args
	from := q.from
	if q.to.Sub(from) > instanceWindow {
		from = q.to.Add(-instanceWindow)
	}
	cond := "t.project_id = ANY(" + a.add(q.projects) + "::uuid[]) AND t.time >= " + a.add(from) + " AND t.time < " + a.add(q.to)
	if q.env != "" {
		cond += " AND t.environment = " + a.add(q.env)
	}
	val := "CASE WHEN s.attr = 'service.name' THEN t.service ELSE t.attributes->>s.attr END"
	if service != "" {
		cond += " AND t.service = " + a.add(service)
	}
	table, err := m.metricTable(ctx, from)
	if err != nil {
		return nil, err
	}
	sql := "SELECT DISTINCT t.project_id::text, s.attr, " + val + " FROM " + table + " t JOIN unnest(" + a.add(metrics) + "::text[], " +
		a.add(keys) + "::text[]) s(metric, attr) ON t.name = s.metric WHERE " + cond + " AND " + val + " <> '' ORDER BY 3, 1 LIMIT " + a.add(maxDashInstances)
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	var out []DashInstance
	var d DashInstance
	if _, err := pgx.ForEachRow(rows, []any{&d.pid, &d.Key, &d.Value}, func() error {
		d.Project = q.slugs[d.pid]
		d.Summary = []DashFigure{}
		out = append(out, d)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("query dashboard instances: %w", err)
	}
	return out, nil
}

// summaries fills each instance's figures: per project, figure and instance attribute one
// metricSeries grouped by that attribute over the last hour of the range in trendStep buckets; the
// value is the newest bucket with data, the buckets are the trend.
func (m *Module) summaries(ctx context.Context, q *query, t dashTemplate, cat map[string]MetricInfo, inst []DashInstance) error {
	type scope struct{ pid, key string }
	byScope := map[scope][]int{}
	for i, d := range inst {
		byScope[scope{d.pid, d.Key}] = append(byScope[scope{d.pid, d.Key}], i)
	}
	for i := range inst {
		for _, s := range t.Summary {
			inst[i].Summary = append(inst[i].Summary, DashFigure{Label: s.Label, Unit: s.Unit})
		}
	}
	step := trendStep
	until, err := m.rolledUntil(ctx, q.to.Add(-trendWindow))
	if err != nil {
		return err
	}
	if q.to.Add(-trendWindow).Before(until) {
		step = rollupStep
	}
	// fill runs the candidates in order; each fills the instances still open (senders name
	// attributes differently, e.g. the Collector "state", the Node.js host-metrics "system.cpu.state").
	fill := func(sc scope, idx []int, cands []dashMetric, open func(i int) bool, set func(i int, c dashMetric, last float64, trend []*float64)) error {
		for _, c := range resolve(cands, cat, sc.key, "") {
			if !slices.ContainsFunc(idx, open) {
				return nil
			}
			sq := &query{qs: q.qs, projects: []string{sc.pid}, slugs: q.slugs, env: q.env, from: q.to.Add(-trendWindow), to: q.to,
				step: step, groups: maxDashInstances, noEx: true, bad: map[string]string{}}
			sq.origin = sq.from
			res, err := m.metricSeries(ctx, sq, cat[c.Name], c.Agg, sc.key, "", c.Where)
			if err != nil {
				return err
			}
			got := map[string][]*float64{}
			for _, se := range res.Series {
				if se.Group == nil {
					continue
				}
				trend := make([]*float64, len(se.Points))
				for k, pt := range se.Points {
					if pt.Value != nil {
						v := *pt.Value
						if c.Invert {
							v = 1 - v
						}
						trend[k] = &v
					}
				}
				got[*se.Group] = trend
			}
			for _, i := range idx {
				trend := got[inst[i].Value]
				for k := len(trend) - 1; k >= 0; k-- {
					if trend[k] != nil && open(i) {
						set(i, c, *trend[k], trend)
						break
					}
				}
			}
		}
		return nil
	}
	for sc, idx := range byScope {
		for j, s := range t.Summary {
			if err := fill(sc, idx, s.Metrics, func(i int) bool { return inst[i].Summary[j].Value == nil }, func(i int, c dashMetric, v float64, trend []*float64) {
				f := &inst[i].Summary[j]
				f.Value, f.Tone, f.Unit, f.Trend = &v, s.tone(v), cmp.Or(c.Unit, s.Unit), trend
			}); err != nil {
				return err
			}
			// A capacity of 0 or below means "no limit" (cAdvisor reports unlimited containers as 0).
			if err := fill(sc, idx, s.Max, func(i int) bool { return inst[i].Summary[j].Max == nil }, func(i int, _ dashMetric, v float64, _ []*float64) {
				if v > 0 {
					inst[i].Summary[j].Max = &v
				}
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s dashSummary) tone(v float64) string {
	switch {
	case s.Danger != nil && v >= *s.Danger:
		return "danger"
	case s.Warn != nil && v >= *s.Warn:
		return "warn"
	case s.Warn != nil || s.Danger != nil:
		return "ok"
	}
	return ""
}

// DashPanel is a panel resolved for one instance: the query for GET /metrics/query (name, agg,
// groupBy, service, attr), or only the hint when none of its metrics arrive (in the org, or from
// this instance while it sends others).
type DashPanel struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Kind    string   `json:"kind"`
	Unit    string   `json:"unit,omitempty"`
	Metric  string   `json:"metric,omitempty"`
	Agg     string   `json:"agg,omitempty"`
	GroupBy string   `json:"groupBy,omitempty"`
	Service string   `json:"service,omitempty"`
	Attr    []string `json:"attr"`
	Hint    string   `json:"hint,omitempty"`
}

var errDashboardNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Dashboard not found.")

func (m *Module) dashboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, ok := dashboardByID(r.PathValue("id"))
	if !ok {
		return errDashboardNotFound
	}
	q := parseRange(r, time.Now(), maxMetricRange)
	key, value := q.qs.Get("key"), q.qs.Get("value")
	if key == "" {
		q.bad["key"] = "is required"
	} else if !slices.ContainsFunc(t.Sources, func(s dashSource) bool { return s.Attribute == key }) {
		q.bad["key"] = "is not an instance attribute of this dashboard"
	}
	if value == "" {
		q.bad["value"] = "is required"
	}
	if err := q.err(); err != nil {
		return err
	}
	cat, err := m.metricCatalog(ctx, q.projects)
	if err != nil {
		return err
	}
	service := ""
	if key == "service.name" {
		service = value
	}
	// alive: the instance sent a source metric in the last hour of the range. Then a panel whose
	// metrics have no points of it shows its hint (the sender does not report them); a silent
	// instance (gone, or a past range) keeps its charts.
	alive := false
	for _, src := range t.Sources {
		if src.Attribute != key || alive {
			continue
		}
		if _, ok := cat[src.Metric]; !ok {
			continue
		}
		if alive, err = m.hasData(ctx, q, dashMetric{Name: src.Metric}, key, value); err != nil {
			return err
		}
	}
	panels := []DashPanel{}
	for _, p := range t.Panels {
		dp := DashPanel{ID: p.ID, Title: p.Title, Kind: p.Kind, Attr: []string{}}
		// The first candidate with points of this instance, else the first in the catalog (an empty chart).
		cands := resolve(p.Metrics, cat, key, service)
		if len(cands) == 0 {
			dp.Hint = p.Hint
			panels = append(panels, dp)
			continue
		}
		c, found := cands[0], false
		for _, x := range cands {
			if found, err = m.hasData(ctx, q, x, key, value); err != nil {
				return err
			}
			if found {
				c = x
				break
			}
		}
		if !found && alive {
			dp.Hint = p.Hint
			panels = append(panels, dp)
			continue
		}
		dp.Unit, dp.Metric, dp.Agg, dp.GroupBy, dp.Service = c.Unit, c.Name, c.Agg, c.GroupBy, service
		if c.Label != "" {
			dp.Title = c.Label
		}
		if service == "" {
			dp.Attr = append(dp.Attr, key+"="+value)
		}
		dp.Attr = append(dp.Attr, c.Where...)
		panels = append(panels, dp)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"id": t.ID, "title": t.Title, "description": t.Description, "instance": t.Instance, "setup": t.Setup, "panels": panels,
	})
	return nil
}
