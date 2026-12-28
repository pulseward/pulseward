// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakeArchive struct {
	held []string
	err  error
}

func (f *fakeArchive) Held(_ context.Context, _ string, _ time.Time, projects []string) ([]string, error) {
	if projects == nil {
		return f.held, f.err
	}
	return slices.DeleteFunc(slices.Clone(projects), func(p string) bool { return !slices.Contains(f.held, p) }), f.err
}

func TestArchive(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	old := time.Now().UTC().AddDate(0, 0, -5)
	for _, x := range []proj{p, other} {
		key := e.key(x, "observe")
		e.export("/v1/logs", key, logsOf("api", "prod", logRecord(old, 9, "to keep", nil), logRecord(old, 9, "second", nil)))
	}
	var buf bytes.Buffer
	n, err := e.mod.ArchiveDay(t.Context(), "", p.id, "logs", day(old), &buf)
	var row struct {
		Body      string         `json:"body"`
		ProjectID string         `json:"project_id"`
		Resource  map[string]any `json:"resource"`
	}
	line, _, _ := bytes.Cut(buf.Bytes(), []byte("\n"))
	if err != nil || n != 2 || bytes.Count(buf.Bytes(), []byte("\n")) != 2 || json.Unmarshal(line, &row) != nil || row.ProjectID != p.id || row.Resource["service.name"] != "api" || strings.Contains(string(line), "resource_id") {
		t.Fatal(n, err, buf.String())
	}
	for _, kind := range []string{"traces", "metrics"} {
		if n, err := e.mod.ArchiveDay(t.Context(), "", p.id, kind, day(old), &buf); n != 0 || err != nil {
			t.Fatal(kind, n, err)
		}
	}
	if _, err := e.pool.Exec(t.Context(), `WITH c AS (INSERT INTO observe.metrics (project_id, name, type, unit, last_seen) VALUES ($1, 'db.size', 'gauge', 'By', now())),
			s AS (INSERT INTO observe.metric_series (project_id, key, name, service, environment, attributes, last_day)
				VALUES ($1, gen_random_uuid(), 'db.size', 'api', '', '{"db": "a"}', $2::timestamptz::date) RETURNING id)
		INSERT INTO observe.metric_points (series_id, time, value) SELECT id, $2, 7 FROM s`, p.id, old); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if n, err := e.mod.ArchiveDay(t.Context(), "", p.id, "metrics", day(old), &buf); n != 1 || err != nil || !strings.Contains(buf.String(), `"unit": "By"`) ||
		!strings.Contains(buf.String(), `"attributes": {"db": "a"}`) || !strings.Contains(buf.String(), p.id) || strings.Contains(buf.String(), "series_id") {
		t.Fatal(n, err, buf.String())
	}
	if n, err := e.mod.ArchiveDay(t.Context(), "", p.id, "logs", day(old).AddDate(-5, 0, 0), &buf); n != 0 || err != nil {
		t.Fatal("day without a partition:", n, err)
	}

	// Retention leaves what is still to be archived, per organization and for whole days.
	arc := &fakeArchive{held: []string{p.id}}
	e.mod.deps.Archive = arc
	logs := func(x proj) int64 {
		return int64(e.count(`SELECT count(*) FROM observe.logs WHERE project_id = $1`, x.id))
	}
	fu := &fakeUsage{rules: []kernel.Retention{{Days: 3, ProjectIDs: []string{p.id, other.id}}}}
	retain := func() error {
		s := e.mod.partitions()
		s.Tables = orgRows[0].tables
		_, err := s.OrgRetention(t.Context(), e.pool, fu, "observe", e.mod.retention.Get(), orgRows[0].filter, time.Now())
		return err
	}
	if err := retain(); err != nil || logs(p) != 2 || logs(other) != 0 {
		t.Fatal(err, logs(p), logs(other))
	}
	later := day(old).AddDate(0, 0, e.mod.retention.Get()+1) // old's day is past the retention
	exists := func() bool {
		return e.count(`SELECT count(*) FROM pg_class WHERE oid = to_regclass($1)`, "observe."+partition.Name("logs", old)) == 1
	}
	if _, err := e.mod.dropPartitions(t.Context(), later); err != nil || !exists() {
		t.Fatal("dropped a held day", err)
	}
	arc.held, arc.err = nil, errors.New("unknown")
	if _, err := e.mod.dropPartitions(t.Context(), later); err == nil || !exists() {
		t.Fatal("dropped a day nobody could tell about", err)
	}
	arc.err = nil
	if err := retain(); err != nil || logs(p) != 0 {
		t.Fatal(err, logs(p))
	}
	if _, err := e.mod.dropPartitions(t.Context(), later); err != nil || exists() {
		t.Fatal("kept a day that may go", err)
	}
	if _, err := e.mod.ensurePartitions(t.Context(), time.Now()); err != nil { // for the other tests
		t.Fatal(err)
	}
}
