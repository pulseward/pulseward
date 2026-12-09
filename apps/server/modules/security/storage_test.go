// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"testing"
	"time"
)

// TestStoredSQL runs every kind's count and delete against the real schema.
func TestStoredSQL(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const project = "0190f3a0-0000-7000-8000-000000000001"
	list, err := e.mod.Stored(ctx, project)
	if err != nil || len(list) != len(stored) {
		t.Fatalf("stored = %v %v", list, err)
	}
	for _, k := range stored {
		for _, before := range []time.Time{time.Now(), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)} {
			if _, err := e.mod.Purge(ctx, project, k.Kind, before); err != nil {
				t.Fatalf("purge %s: %v", k.Kind, err)
			}
		}
	}
}
