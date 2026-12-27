// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestStoredAndPurge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	webKey, apiKey, webID, _ := e.tenant()
	for _, k := range []string{webKey, webKey, apiKey} {
		if r := e.send(envelopePath, k, envelopeOf(ev("E", "x", nil))); r.code != 200 {
			t.Fatalf("ingest: %d %s", r.code, r.body)
		}
	}
	old := time.Now().AddDate(0, 0, -10)
	if _, err := e.pool.Exec(ctx, `UPDATE errors.events SET received_at = $2 WHERE id = (SELECT id FROM errors.events WHERE project_id = $1 LIMIT 1)`, webID, old); err != nil {
		t.Fatal(err)
	}
	rows := func() map[string]int64 {
		list, err := e.mod.Stored(ctx, webID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int64{}
		for _, s := range list {
			out[s.Kind] = s.Rows
		}
		return out
	}
	if r := rows(); r["events"] != 2 || r["issues"] != 1 || r["sourcemaps"] != 0 {
		t.Fatalf("stored = %v", r)
	}
	n, err := e.mod.Purge(ctx, webID, "events", time.Now().AddDate(0, 0, -5))
	if err != nil || n != 1 {
		t.Fatalf("purge old events = %d %v", n, err)
	}
	if _, err := e.mod.Purge(ctx, webID, "nope", time.Now()); !stderrors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown kind: %v", err)
	}
	if n, err := e.mod.Purge(ctx, webID, "issues", time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil || n != 1 {
		t.Fatalf("purge issues = %d %v", n, err)
	}
	if r := rows(); r["events"] != 0 || r["issues"] != 0 {
		t.Fatalf("after purge = %v (events go with their issues)", r)
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE project_id <> $1 AND project_id IN (SELECT p.id FROM tenancy.projects p
		JOIN tenancy.projects w ON w.org_id = p.org_id WHERE w.id = $1)`, webID); n != 1 {
		t.Fatalf("other project's events = %d, want 1 kept", n)
	}
	// Source maps take the pending upload chunks along.
	if _, err := e.pool.Exec(ctx, `INSERT INTO errors.upload_chunks (project_id, checksum, data) VALUES ($1, 'c', convert_to(repeat('x', 1000), 'UTF8'))`, webID); err != nil {
		t.Fatal(err)
	}
	list, err := e.mod.Stored(ctx, webID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list { // blobs of other tables count in the size, not as rows
		if s.Kind == "sourcemaps" && (s.Rows != 0 || s.Bytes < 1000) {
			t.Fatalf("source maps with a pending chunk = %+v", s)
		}
	}
	if _, err := e.mod.Purge(ctx, webID, "sourcemaps", time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM errors.upload_chunks WHERE project_id = $1`, webID); n != 0 {
		t.Fatalf("chunks after source map purge = %d", n)
	}
	for _, k := range stored { // every kind's SQL runs
		if _, err := e.mod.Purge(ctx, webID, k.Kind, time.Now()); err != nil {
			t.Fatalf("purge %s: %v", k.Kind, err)
		}
	}
}
