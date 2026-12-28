// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// Rows of one export request go in with one COPY (one transaction with the catalog for metrics),
// so a request is stored whole or not at all, and answered only after the commit.

var (
	logColumns   = []string{"timestamp", "observed_at", "severity_number", "severity_text", "body", "body_json", "trace_id", "span_id", "service", "environment", "scope", "resource_id", "attributes"}
	spanColumns  = []string{"trace_id", "span_id", "parent_span_id", "name", "kind", "start_time", "end_time", "duration_ns", "status_code", "status_message", "service", "environment", "scope", "resource_id", "attributes", "events", "links"}
	pointColumns = []string{"series_id", "time", "start_time", "value", "count", "sum", "min", "max", "bucket_counts", "explicit_bounds", "quantiles", "exemplars", "cumulative"}
)

// withProject prefixes every row with the project ID (the first column).
func withProject(projectID string, rows [][]any) pgx.CopyFromSource {
	i := -1
	row := make([]any, 0, 18)
	return pgx.CopyFromFunc(func() ([]any, error) {
		if i++; i >= len(rows) {
			return nil, nil
		}
		row = append(append(row[:0], projectID), rows[i]...)
		return row, nil
	})
}

// write runs fn in a transaction; when a partition is missing it creates them and retries once.
func (m *Module) write(ctx context.Context, fn func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, m.deps.Pool, fn)
	if partition.IsMissing(err) {
		if _, perr := m.ensurePartitions(ctx, time.Now()); perr != nil {
			return perr
		}
		err = pgx.BeginFunc(ctx, m.deps.Pool, fn)
	}
	return err
}

func (m *Module) copyRows(ctx context.Context, tx pgx.Tx, table string, cols []string, projectID string, rows [][]any) error {
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"observe", table}, append([]string{"project_id"}, cols...), withProject(projectID, rows)); err != nil {
		return fmt.Errorf("copy %s: %w", table, err)
	}
	return nil
}

// internResources replaces the resource of rows (cols, with their time in column at) by its id.
func (m *Module) internResources(ctx context.Context, projectID string, rows [][]any, cols []string, at string) error {
	resource, t := slices.Index(cols, "resource_id"), slices.Index(cols, at)
	ids, err := resourceTable.intern(ctx, m, projectID, rows, func(row []any) ([]string, map[string]any, time.Time) {
		return nil, row[resource].(map[string]any), row[t].(time.Time)
	})
	for i, id := range ids {
		rows[i][resource] = id
	}
	return err
}

func (m *Module) storeLogs(r *http.Request, projectID string, b *batch) error {
	if err := m.internResources(r.Context(), projectID, b.rows, logColumns, "timestamp"); err != nil {
		return err
	}
	return m.write(r.Context(), func(tx pgx.Tx) error {
		return m.copyRows(r.Context(), tx, "logs", logColumns, projectID, b.rows)
	})
}

// storeSpans stores the spans and their RED rollups (rollups.go) in one transaction.
func (m *Module) storeSpans(r *http.Request, projectID string, b *batch) error {
	roll := rollupRows(b.rows)
	if err := m.internResources(r.Context(), projectID, b.rows, spanColumns, "start_time"); err != nil {
		return err
	}
	return m.write(r.Context(), func(tx pgx.Tx) error {
		if err := m.copyRows(r.Context(), tx, "spans", spanColumns, projectID, b.rows); err != nil {
			return err
		}
		return m.copyRows(r.Context(), tx, "span_rollups", rollupColumns, projectID, roll)
	})
}

func (m *Module) storeMetrics(r *http.Request, projectID string, b *batch) error {
	ctx := r.Context()
	names := slices.Sorted(maps.Keys(b.metrics)) // fixed order: concurrent upserts cannot deadlock
	// Rows (metricRows) are name, service, environment, time, start_time, attributes and the rest of pointColumns.
	ids, err := seriesTable.intern(ctx, m, projectID, b.rows, func(row []any) ([]string, map[string]any, time.Time) {
		return []string{row[0].(string), row[1].(string), row[2].(string)}, row[5].(map[string]any), row[3].(time.Time)
	})
	if err != nil {
		return err
	}
	for i, id := range ids {
		row := b.rows[i]
		row[3], row[4], row[5] = id, row[3], row[4]
		b.rows[i] = row[3:]
	}
	return m.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"observe", "metric_points"}, pointColumns, pgx.CopyFromRows(b.rows)); err != nil {
			return fmt.Errorf("copy metric_points: %w", err)
		}
		var q pgx.Batch
		for _, name := range names {
			mi := b.metrics[name]
			services, keys := slices.Sorted(maps.Keys(mi.services)), slices.Sorted(maps.Keys(mi.keys))
			q.Queue(`INSERT INTO observe.metrics AS m (project_id, name, type, unit, description, temporality, monotonic, services, attribute_keys, last_seen)
				VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE(($8::text[])[:50], '{}'), COALESCE(($9::text[])[:50], '{}'), $10)
				ON CONFLICT (project_id, name) DO UPDATE SET type = EXCLUDED.type, unit = EXCLUDED.unit,
					description = CASE WHEN EXCLUDED.description <> '' THEN EXCLUDED.description ELSE m.description END,
					temporality = EXCLUDED.temporality, monotonic = EXCLUDED.monotonic,
					services = ARRAY(SELECT DISTINCT unnest(m.services || EXCLUDED.services) ORDER BY 1 LIMIT 50),
					attribute_keys = ARRAY(SELECT DISTINCT unnest(m.attribute_keys || EXCLUDED.attribute_keys) ORDER BY 1 LIMIT 50),
					last_seen = GREATEST(m.last_seen, EXCLUDED.last_seen)
				-- Senders export the same metrics every few seconds: rewrite the row only for something
				-- new, or to move last_seen (it only orders the catalog) once a minute.
				WHERE m.last_seen < EXCLUDED.last_seen - interval '1 minute'
					OR (m.type, m.unit, m.temporality, m.monotonic) IS DISTINCT FROM (EXCLUDED.type, EXCLUDED.unit, EXCLUDED.temporality, EXCLUDED.monotonic)
					OR (EXCLUDED.description <> '' AND m.description <> EXCLUDED.description)
					OR NOT m.services @> EXCLUDED.services OR NOT m.attribute_keys @> EXCLUDED.attribute_keys`,
				projectID, name, mi.typ, mi.unit, mi.description, mi.temporality, mi.monotonic, services, keys, mi.lastSeen)
		}
		if err := tx.SendBatch(ctx, &q).Close(); err != nil {
			return fmt.Errorf("upsert metric catalog: %w", err)
		}
		return nil
	})
}
