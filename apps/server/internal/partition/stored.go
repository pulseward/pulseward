// SPDX-License-Identifier: AGPL-3.0-only

package partition

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Data is one kind of a module's per-project data, for kernel.Storer (Stored and Purge below).
type Data struct {
	kernel.Stored                        // Kind, Label, Note; Rows and Bytes are filled by Stored
	Table         string                 // schema-qualified, counted
	Scope         string                 // SQL condition on Table whose $1 is the project ID
	With          []Rows                 // what deleting the kind also removes: in its size, not in its row count
	Time          string                 // column Purge compares with its cutoff ($2); empty: Scope uses $2 itself; unused with Set
	Set           *Set                   // day-partitioned: Purge deletes through DeleteRows (Scope as its filter)
	Batch         int                    // rows per DELETE, default 10000 (smaller when rows cascade)
	After         func(projectID string) // after a purge, e.g. dropping a cache
}

// Rows are a project's rows of one table, like Data's Table and Scope.
type Rows struct{ Table, Scope string }

// Stored counts each kind's rows of the project and estimates their size.
// ponytail: exact count(*) per kind; slow on projects with hundreds of millions of rows, switch to estimates then.
func Stored(ctx context.Context, pool *pgxpool.Pool, kinds []Data, projectID string) ([]kernel.Stored, error) {
	out := make([]kernel.Stored, len(kinds))
	for i, k := range kinds {
		out[i] = k.Stored
		var err error
		if out[i].Rows, out[i].Bytes, err = measure(ctx, pool, Rows{k.Table, k.Scope}, projectID); err != nil {
			return nil, err
		}
		for _, w := range k.With {
			_, n, err := measure(ctx, pool, w, projectID)
			if err != nil {
				return nil, err
			}
			out[i].Bytes += n
		}
	}
	return out, nil
}

const (
	sampleRows  = 5000 // per table, spread evenly over its partitions
	rowOverhead = 32   // tuple header, line pointer and alignment, which pg_column_size leaves out
)

// measure counts the project's rows of a table and estimates their bytes on disk: the average stored
// size of a sample of the project's own rows (pg_column_size per column reads no TOAST data), times
// the table's ratio of total size to size without indexes. Table-wide averages would be cheaper, but
// wrong where projects differ, unknown on a never-analyzed table, and based on other tenants' rows.
// shortcut: the sample is whatever rows Postgres finds first, so sizes that change over time within a
// table without partitions skew it; sample randomly when that matters.
func measure(ctx context.Context, pool *pgxpool.Pool, r Rows, projectID string) (rows, bytes int64, err error) {
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+r.Table+" WHERE "+r.Scope, projectID).Scan(&rows); err != nil {
		return 0, 0, fmt.Errorf("count %s: %w", r.Table, err)
	}
	if rows == 0 {
		return 0, 0, nil
	}
	var width string
	var leaves []string // the table itself without partitions
	var withIndexes float64
	if err := pool.QueryRow(ctx, `SELECT
			(SELECT string_agg(format('coalesce(pg_column_size(%I), 0)', attname), ' + ') FROM pg_attribute
				WHERE attrelid = $1::text::regclass AND attnum > 0 AND NOT attisdropped),
			array_agg(oid::regclass::text),
			coalesce(sum(pg_total_relation_size(oid))::float8 / nullif(sum(pg_table_size(oid)), 0)::float8, 1)
		FROM pg_class WHERE relkind = 'r' AND (oid = $1::text::regclass
			OR oid IN (SELECT inhrelid FROM pg_inherits WHERE inhparent = $1::text::regclass))`, r.Table).Scan(&width, &leaves, &withIndexes); err != nil {
		return 0, 0, fmt.Errorf("size of %s: %w", r.Table, err)
	}
	samples := make([]string, len(leaves))
	for i, leaf := range leaves {
		samples[i] = "(SELECT " + width + " AS n FROM " + leaf + " WHERE " + r.Scope + " LIMIT $2)"
	}
	var avg float64
	if err := pool.QueryRow(ctx, "SELECT coalesce(avg(n), 0)::float8 FROM ("+strings.Join(samples, " UNION ALL ")+") s",
		projectID, max(sampleRows/len(leaves), 10)).Scan(&avg); err != nil {
		return 0, 0, fmt.Errorf("sample %s: %w", r.Table, err)
	}
	return rows, int64(float64(rows) * (avg + rowOverhead) * withIndexes), nil
}

// Purge deletes the project's rows of kind before cutoff, in batches. Unknown kind: kernel.ErrNotFound.
func Purge(ctx context.Context, pool *pgxpool.Pool, kinds []Data, projectID, kind string, before time.Time) (int64, error) {
	for _, k := range kinds {
		if k.Kind != kind {
			continue
		}
		batch := k.Batch
		if batch == 0 {
			batch = retentionBatch
		}
		var total int64
		var err error
		if k.Set != nil {
			total, err = k.Set.DeleteRows(ctx, pool, k.Scope, projectID, before, batch)
		} else {
			where := k.Scope
			if k.Time != "" {
				where += " AND " + k.Time + " < $2"
			}
			sql := "DELETE FROM " + k.Table + " WHERE ctid = ANY(ARRAY(SELECT ctid FROM " + k.Table + " WHERE " + where + " LIMIT $3))"
			for {
				tag, e := pool.Exec(ctx, sql, projectID, before, batch)
				if e != nil {
					err = fmt.Errorf("purge %s: %w", k.Table, e)
					break
				}
				total += tag.RowsAffected()
				if tag.RowsAffected() < int64(batch) {
					break
				}
			}
		}
		if k.After != nil && total > 0 {
			k.After(projectID)
		}
		return total, err
	}
	return 0, kernel.ErrNotFound
}
