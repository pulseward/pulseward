// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// Heartbeats is implemented by Uptime and handed to Errors (cmd/pulseward): a Sentry Crons
// check-in arriving over the Sentry protocol becomes a ping of the project's heartbeat monitor
// whose name matches the check-in's monitor slug.
type Heartbeats interface {
	// CheckIn records the check-in on project's matching heartbeat monitor. Without one it creates
	// the monitor from in.Schedule (when given, within the project's and org's monitor limits);
	// found is false when no monitor took the check-in.
	CheckIn(ctx context.Context, org Org, project Project, in CheckIn) (found bool, err error)
}

// CheckIn is one Sentry Crons check-in.
type CheckIn struct {
	Slug       string   // monitor_slug
	Status     string   // in_progress | ok | error
	DurationMs *int     // duration reported by the SDK, if any
	Schedule   *CronJob // monitor_config, if sent (upsert)
}

// CronJob is a check-in's monitor_config: a crontab (in Timezone) or an interval, plus how late a
// check-in may arrive.
type CronJob struct {
	Crontab       string // 5-field cron expression; "" with an interval
	Timezone      string // IANA name; "" = UTC
	IntervalS     int    // seconds; 0 with a crontab
	MarginMinutes int    // checkin_margin
}
