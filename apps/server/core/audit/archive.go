// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// ArchiveKinds implements kernel.Archiver.
func (m *Module) ArchiveKinds() []kernel.ArchiveKind {
	return []kernel.ArchiveKind{{ID: "log", Label: "Audit log", Since: func(ctx context.Context, orgID string) (time.Time, error) {
		first, err := m.query(ctx, orgID, filter{sort: "time", asc: true}, 1) // what ArchiveDay writes, members' account events included
		if err != nil || len(first) == 0 {
			return time.Time{}, err
		}
		return first[0].CreatedAt, nil
	}}}
}

// ArchiveDay implements kernel.Archiver: what the org's log and its export show for the day, oldest first.
func (m *Module) ArchiveDay(ctx context.Context, orgID, _, _ string, day time.Time, w io.Writer) (int64, error) {
	const page = 1000
	end := day.AddDate(0, 0, 1)
	f := filter{from: &day, to: &end, sort: "time", asc: true}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var n int64
	for {
		events, err := m.query(ctx, orgID, f, page)
		if err != nil {
			return n, err
		}
		if err := m.enrich(ctx, events); err != nil {
			return n, fmt.Errorf("audit archive: directory: %w", err)
		}
		for _, e := range events {
			if err := enc.Encode(e); err != nil {
				return n, err
			}
			n++
		}
		if len(events) < page {
			if f.before == nil {
				return n, nil
			}
			// Without its cursor (deleted meanwhile, or of someone who left) a page is empty: not the end of the day.
			cursor, err := m.query(ctx, orgID, filter{id: f.before, sort: "time"}, 1)
			if err == nil && len(cursor) == 0 {
				err = errors.New("audit archive: events changed while reading")
			}
			return n, err
		}
		f.before = &events[page-1].ID
	}
}
