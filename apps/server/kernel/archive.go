// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"errors"
	"io"
	"time"
)

// Archive (core/archive) copies data of an organization to its own storage, one file per UTC day.
// A module whose data can be archived implements Archiver, and asks Held before its retention
// deletes a day.
type Archive interface {
	// Held returns the projects whose data of module of that UTC day must stay for now: their
	// organization archives it and the upload is still due. projects nil = every project. Asking
	// is what schedules the upload, so ask only for days that no longer take data.
	Held(ctx context.Context, module string, day time.Time, projects []string) ([]string, error)
}

// ErrNotYet from ArchiveDay: the day is not ready, ask again later. It does not count as a failure.
var ErrNotYet = errors.New("not ready to be archived yet")

// Archiver is implemented by modules with data an organization may archive.
type Archiver interface {
	ArchiveKinds() []ArchiveKind
	// ArchiveDay writes the rows of a kind (ArchiveKind.ID) of a UTC day as JSON lines and returns
	// their number. projectID is empty for kinds of the organization.
	ArchiveDay(ctx context.Context, orgID, projectID, kind string, day time.Time, w io.Writer) (int64, error)
}

type ArchiveKind struct {
	ID    string // e.g. "logs"; persisted and part of the file names
	Label string
	// Since returns the day of the organization's oldest data (zero = none). Set for data of the
	// organization, archived the night after each day; nil for data of a project, archived when Held
	// is asked for its day.
	Since func(ctx context.Context, orgID string) (time.Time, error)
}
