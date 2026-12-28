// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// kinds an organization can archive: table, its column that refers to a shared value (compact.go), the columns
// to_jsonb would write as Postgres bytea or that are in other tables, the project's column and the rest of the query.
var archived = map[string]struct{ table, ref, extra, project, join, order string }{
	"logs":   {"logs", "resource_id", "'trace_id', encode(trace_id, 'hex'), 'span_id', encode(span_id, 'hex'), 'resource', " + resourceOf("t"), "t.project_id", "", " ORDER BY timestamp"},
	"traces": {"spans", "resource_id", "'trace_id', encode(trace_id, 'hex'), 'span_id', encode(span_id, 'hex'), 'parent_span_id', encode(parent_span_id, 'hex'), 'resource', " + resourceOf("t"), "t.project_id", "", ""},
	"metrics": {"metric_points", "series_id", "'project_id', s.project_id, 'name', s.name, 'service', s.service, 'environment', s.environment, 'attributes', s.attributes, 'type', c.type, 'unit', c.unit, 'temporality', c.temporality",
		"s.project_id", " JOIN observe.metric_series s ON s.id = t.series_id LEFT JOIN observe.metrics c ON c.project_id = s.project_id AND c.name = s.name", ""},
}

// ArchiveKinds implements kernel.Archiver.
func (*Module) ArchiveKinds() []kernel.ArchiveKind {
	return []kernel.ArchiveKind{{ID: "logs", Label: "Logs"}, {ID: "traces", Label: "Traces"}, {ID: "metrics", Label: "Metrics"}}
}

// ArchiveDay implements kernel.Archiver. It reads the day's partition itself: a long read of the
// parent table would keep partitions from being created and dropped.
func (m *Module) ArchiveDay(ctx context.Context, _, projectID, kind string, day time.Time, w io.Writer) (int64, error) {
	k, ok := archived[kind]
	if !ok {
		return 0, kernel.ErrNotFound
	}
	table := partitions.Schema + "." + partition.Name(k.table, day) // constants and a date, never input
	var exists, old bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL`, table, partitions.Schema+"."+partition.Name(k.table+"_old", day)).Scan(&exists, &old); err != nil {
		return 0, err
	}
	if old {
		return 0, kernel.ErrNotYet
	}
	if !exists {
		return 0, nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT ((to_jsonb(t) - '`+k.ref+`') || jsonb_build_object(`+k.extra+`))::text FROM `+table+` t`+k.join+` WHERE `+k.project+` = $1`+k.order, projectID)
	var line []byte
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&line}, func() error {
		n++
		_, err := w.Write(append(line, '\n'))
		return err
	}); err != nil {
		return n, fmt.Errorf("archive %s: %w", kind, err)
	}
	return n, nil
}
