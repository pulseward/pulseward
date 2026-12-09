// SPDX-License-Identifier: AGPL-3.0-only

package partition

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Data is one kind of a module's per-project data, for kernel.Storer (Stored and Purge below).
type Data struct {
	kernel.Stored                        // Kind, Label, Note; Rows is filled by Stored
	Table         string                 // schema-qualified, counted
	Scope         string                 // SQL condition on Table whose $1 is the project ID
	Time          string                 // column Purge compares with its cutoff ($2); empty: Scope uses $2 itself; unused with Set
	Set           *Set                   // day-partitioned: Purge deletes through DeleteRows (Scope as its filter)
	Batch         int                    // rows per DELETE, default 10000 (smaller when rows cascade)
	After         func(projectID string) // after a purge, e.g. dropping a cache
}

// Stored counts each kind's rows of the project.
// ponytail: exact count(*) per kind; slow on projects with hundreds of millions of rows, switch to estimates then.
func Stored(ctx context.Context, pool *pgxpool.Pool, kinds []Data, projectID string) ([]kernel.Stored, error) {
	out := make([]kernel.Stored, len(kinds))
	for i, k := range kinds {
		out[i] = k.Stored
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+k.Table+" WHERE "+k.Scope, projectID).Scan(&out[i].Rows); err != nil {
			return nil, fmt.Errorf("count %s: %w", k.Table, err)
		}
	}
	return out, nil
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
