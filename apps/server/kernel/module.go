// SPDX-License-Identifier: AGPL-3.0-only

// Package kernel is the contract between the platform core and the modules. Every module
// (core or product) implements Module and talks to the rest of the system only through the
// types in this package. Keep it small and stable: a change here touches every module.
package kernel

import (
	"context"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Info identifies a module.
type Info struct {
	// ID is the URL segment, the Postgres schema and the permission key prefix, e.g. "security".
	// Lowercase letters only.
	ID    string
	Label string
	// Core modules (auth, tenancy, audit) mount their routes directly under /api/v1.
	// Product modules are mounted under their ID (see Router).
	Core bool
}

// Module is one independently developed part of the platform.
//
// Isolation rules:
//   - A module owns the Postgres schema named after its ID and creates it in its first migration.
//     It never reads or writes another module's schema. Foreign keys to tenancy.organizations,
//     tenancy.projects, tenancy.environments and auth.users are the only allowed cross-schema references.
//   - Cross-module needs go through the interfaces in this package, never through another module's package.
type Module interface {
	Info() Info
	// Migrations returns the module's SQL migrations (NNNN_name.sql), or nil.
	Migrations() fs.FS
	// Permissions returns every permission the module checks. Keys are persisted: only ever add.
	Permissions() []Permission
	// Register mounts the module's routes. Called once at startup, after all migrations ran.
	Register(r *Router) error
}

// Runner is implemented by modules with background work. Run blocks until ctx is done.
type Runner interface {
	Run(ctx context.Context) error
}

// Deps are the shared services handed to every module.
type Deps struct {
	Pool  *pgxpool.Pool
	Log   *slog.Logger
	Audit Auditor
	// Notify delivers alerts to the org's notification channels (core/notify). Never nil: main
	// sets kernel.NopNotifier until a real one is wired.
	Notify Notifier
	// UserNotify puts personal notifications into users' in-app inboxes (core/notifications). May be
	// nil in tests: check before use, or set kernel.NopUserNotifier{}.
	UserNotify UserNotifier
	// Mail sends email through the instance's SMTP server (core/mail). Never nil: main sets
	// kernel.NopMailer until a real one is wired; check Enabled before offering email features.
	Mail Mailer
	// Usage meters ingest and enforces per-org quotas and retention (core/usage). May be nil in
	// tests: modules set kernel.NopUsage{} in New then.
	Usage Usage
	// Archive copies data to organizations' own storage (core/archive); nil = nothing is archived.
	Archive Archive
}
