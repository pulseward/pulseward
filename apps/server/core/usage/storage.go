// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	maxAdminTables = 15
	storageDays    = 90 // days of the per-day chart
	historyDays    = 365
	measureEvery   = time.Hour
)

// measure stores what every schema and the rest of the database ("pg_catalog") occupy as today's row
// of usage.storage_daily; the last measurement of a day stays. Several instances write the same.
func (m *Module) measure(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, flushEvery) // a table locked elsewhere must not hold up the flushes
	defer cancel()
	_, err := m.deps.Pool.Exec(ctx, `WITH s AS (
			SELECT n.nspname::text AS module, coalesce(sum(pg_total_relation_size(c.oid)), 0)::bigint AS bytes
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'r' AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'pg\_%' GROUP BY 1),
		old AS (DELETE FROM usage.storage_daily WHERE day <= (now() AT TIME ZONE 'UTC')::date - $1::int)
		INSERT INTO usage.storage_daily (day, module, bytes)
		SELECT (now() AT TIME ZONE 'UTC')::date, x.module, x.bytes FROM (SELECT * FROM s
			UNION ALL SELECT 'pg_catalog', greatest(pg_database_size(current_database()) - (SELECT sum(bytes) FROM s), 0)::bigint) x
		ON CONFLICT (day, module) DO UPDATE SET bytes = EXCLUDED.bytes`, historyDays)
	if err != nil && ctx.Err() != context.Canceled {
		m.deps.Log.Error("database size", "err", err)
	}
}

// adminStorage: GET /usage/admin/storage - what the whole database occupies on disk, from the
// Postgres catalog (indexes and TOAST included, no table is read): the total, per module (its
// schema), the biggest tables (day partitions summed up), per UTC day and module the partitions
// of the last storageDays days, and the recorded history (measure). Instance-wide, so instance admins only.
func (m *Module) adminStorage(w http.ResponseWriter, r *http.Request) error {
	if err := requireInstanceAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	type moduleJSON struct {
		ID    string `json:"id"` // the schema
		Label string `json:"label"`
		Bytes int64  `json:"bytes"`
	}
	type tableJSON struct {
		Name  string `json:"name"` // schema-qualified
		Bytes int64  `json:"bytes"`
	}
	type dayJSON struct {
		Day    string `json:"day"` // YYYY-MM-DD
		Module string `json:"module"`
		Bytes  int64  `json:"bytes"`
	}
	var database int64
	if err := m.deps.Pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&database); err != nil {
		return fmt.Errorf("database size: %w", err)
	}
	labels := map[string]string{}
	for _, mod := range m.modules {
		labels[mod.Info().ID] = mod.Info().Label
	}
	now := time.Now().UTC()
	first, today := now.AddDate(0, 0, 1-storageDays).Format(time.DateOnly), now.Format(time.DateOnly)
	modules, tables, days := []moduleJSON{}, []tableJSON{}, []dayJSON{}
	// The size is NULL for a partition dropped meanwhile.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT n.nspname, coalesce(p.relname, c.relname),
			coalesce(to_char(to_date(substring(c.relname FROM '_p(\d{8})$'), 'YYYYMMDD'), 'YYYY-MM-DD'), ''),
			coalesce(sum(pg_total_relation_size(c.oid)), 0)::bigint
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_inherits i ON i.inhrelid = c.oid LEFT JOIN pg_class p ON p.oid = i.inhparent
		WHERE c.relkind = 'r' AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'pg\_%'
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`)
	var schema, table, day string
	var bytes int64
	if _, err := pgx.ForEachRow(rows, []any{&schema, &table, &day, &bytes}, func() error {
		if len(modules) == 0 || modules[len(modules)-1].ID != schema {
			modules = append(modules, moduleJSON{ID: schema, Label: cmp.Or(labels[schema], schema)})
		}
		modules[len(modules)-1].Bytes += bytes
		name := schema + "." + table
		if len(tables) == 0 || tables[len(tables)-1].Name != name {
			tables = append(tables, tableJSON{Name: name})
		}
		tables[len(tables)-1].Bytes += bytes
		if day < first || day > today { // also tables without days; partitions of the days ahead are empty
			return nil
		}
		// Several tables of a schema share a day.
		if k := slices.IndexFunc(days, func(d dayJSON) bool { return d.Day == day && d.Module == schema }); k >= 0 {
			days[k].Bytes += bytes
		} else {
			days = append(days, dayJSON{day, schema, bytes})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("table sizes: %w", err)
	}
	slices.SortFunc(modules, func(a, b moduleJSON) int { return cmp.Compare(b.Bytes, a.Bytes) })
	slices.SortFunc(tables, func(a, b tableJSON) int { return cmp.Compare(b.Bytes, a.Bytes) })
	slices.SortFunc(days, func(a, b dayJSON) int { return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Module, b.Module)) })
	history := []dayJSON{}
	rows, _ = m.deps.Pool.Query(ctx, `SELECT to_char(day, 'YYYY-MM-DD'), module, bytes FROM usage.storage_daily ORDER BY 1, 2`)
	if _, err := pgx.ForEachRow(rows, []any{&day, &schema, &bytes}, func() error {
		history = append(history, dayJSON{day, schema, bytes})
		return nil
	}); err != nil {
		return fmt.Errorf("size history: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"database": database, "modules": modules,
		"tables": tables[:min(len(tables), maxAdminTables)], "days": days, "history": history})
	return nil
}
