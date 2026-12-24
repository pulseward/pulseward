// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Groups: a monitor of type group runs no checks (next_check_at is 9999-12-31) and shows the worst
// status of its unpaused children (down > degraded > up > pending). rollup recomputes a group and
// its ancestors after a child's status, pause state or parent changed; it records no incidents,
// results or alerts for the group (the children do). Nesting is at most maxDepth levels deep.

const maxDepth = 5

// rollupGroup is rollup in a transaction of its own.
func (m *Module) rollupGroup(ctx context.Context, groupID string) error {
	return pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error { return rollup(ctx, tx, groupID) })
}

func rollup(ctx context.Context, q pgx.Tx, groupID string) error {
	for range maxDepth {
		// Locked in a statement of its own: the next one then sees what a rollup that held the lock (a
		// sibling changing at the same moment) committed.
		if _, err := q.Exec(ctx, `SELECT 1 FROM uptime.monitors WHERE id = $1 FOR UPDATE`, groupID); err != nil {
			return fmt.Errorf("lock group: %w", err)
		}
		var parent *string
		err := q.QueryRow(ctx, `UPDATE uptime.monitors g SET status = x.s, status_since = CASE WHEN g.status <> x.s THEN now() ELSE g.status_since END,
				last_check_at = now()
			FROM (SELECT CASE WHEN bool_or(status = 'down') THEN 'down' WHEN bool_or(status = 'degraded') THEN 'degraded'
					WHEN bool_or(status = 'up') THEN 'up' ELSE 'pending' END AS s
				FROM uptime.monitors WHERE parent_id = $1 AND NOT paused) x
			WHERE g.id = $1 AND g.type = 'group' RETURNING g.parent_id::text`, groupID).Scan(&parent)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && parent == nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("group rollup: %w", err)
		}
		groupID = *parent
	}
	return nil
}
