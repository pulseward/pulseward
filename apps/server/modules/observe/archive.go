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

// kinds an organization can archive: table, the columns to_jsonb would write as Postgres bytea or
// that are in the metric catalog, and the rest of the query.
var archived = map[string]struct{ table, extra, join, order string }{
	"logs":   {"logs", "'trace_id', encode(trace_id, 'hex'), 'span_id', encode(span_id, 'hex')", "", " ORDER BY timestamp"},
	"traces": {"spans", "'trace_id', encode(trace_id, 'hex'), 'span_id', encode(span_id, 'hex'), 'parent_span_id', encode(parent_span_id, 'hex')", "", ""},
	"metrics": {"metric_points", "'type', c.type, 'unit', c.unit, 'temporality', c.temporality",
		" LEFT JOIN observe.metrics c ON c.project_id = t.project_id AND c.name = t.name", ""},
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
	var exists bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
		return 0, err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT (to_jsonb(t) || jsonb_build_object(`+k.extra+`))::text FROM `+table+` t`+k.join+` WHERE t.project_id = $1`+k.order, projectID)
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
