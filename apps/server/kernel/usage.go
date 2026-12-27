// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"time"
)

// Usage: core/usage meters what product modules ingest per organization and month (UTC), enforces
// the per-org monthly quotas an instance admin sets, and holds per-org retention. Modules call
// Admit before they ingest, Record after the commit, Limit for counted resources (uptime
// monitors) and Retention from their housekeeping. Without limits everything is unlimited.

// Usage is implemented by core/usage.
type Usage interface {
	// Admit reports whether org may ingest more for module this month. It is in-memory and cheap.
	// When not, retry is the Retry-After to send with a 429 "quota_exceeded".
	Admit(orgID, module string) (ok bool, retry time.Duration)
	// Record counts n units (e.g. "events", "logs" bytes) of module for a project. Call it after the
	// data is committed; it never blocks on the database.
	Record(orgID, projectID, module, unit string, n int64)
	// Limit returns org's quota for module (uptime: monitors); ok is false when unlimited.
	Limit(ctx context.Context, orgID, module string) (limit int64, ok bool, err error)
	// Retention lists the projects whose org keeps module's data fewer days than globalDays.
	Retention(ctx context.Context, module string, globalDays int) ([]Retention, error)
}

// Retention is a shorter retention for some projects.
type Retention struct {
	Days       int
	ProjectIDs []string
}

// Usage units (Record's unit). Observe counts uncompressed request body bytes per signal.
const (
	UnitEvents  = "events"
	UnitLogs    = "logs"
	UnitTraces  = "traces"
	UnitMetrics = "metrics"
	UnitChecks  = "checks"
)

// QuotaExceeded is the error of a refused ingest request or resource creation.
func QuotaExceeded(what string) *APIError {
	return Errorf(429, "quota_exceeded", "This organization reached its monthly %s quota. Ask the administrator of this Pulseward instance to raise it.", what)
}

// NopUsage admits everything and records nothing; the default until core/usage is wired, and for tests.
type NopUsage struct{}

func (NopUsage) Admit(string, string) (bool, time.Duration)                  { return true, 0 }
func (NopUsage) Record(string, string, string, string, int64)                {}
func (NopUsage) Retention(context.Context, string, int) ([]Retention, error) { return nil, nil }
func (NopUsage) Limit(context.Context, string, string) (int64, bool, error) {
	return 0, false, nil
}

// Gauger is optionally implemented by a module whose usage is a current amount rather than a
// counter (uptime: monitors). core/usage reads it when showing usage: project ID -> unit -> value.
type Gauger interface {
	Gauges(ctx context.Context, orgID string) (map[string]map[string]int64, error)
}

// Storer is optionally implemented by a module that stores data per project. core/usage lists it
// on a project's usage page and deletes it there (Organization settings > Usage > project).
type Storer interface {
	// Stored lists the kinds of data the module keeps for the project, with row counts and approximate sizes.
	Stored(ctx context.Context, projectID string) ([]Stored, error)
	// Purge deletes the project's data of kind dated before the given time (a UTC midnight; far in
	// the future for all of it) in batches and returns the deleted count. Unknown kind: ErrNotFound.
	Purge(ctx context.Context, projectID, kind string, before time.Time) (int64, error)
}

// Stored is one kind of a module's data for a project (Storer).
type Stored struct {
	Kind  string `json:"kind"`           // stable key, e.g. "events"
	Label string `json:"label"`          // e.g. "Events"
	Note  string `json:"note,omitempty"` // what deleting it also removes
	Rows  int64  `json:"rows"`
	Bytes int64  `json:"bytes"` // approximate size on disk with indexes and what deleting it also removes; from the project's own rows only
}
