// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// Notifications: an organization defines notification channels once (Slack, Discord, Microsoft
// Teams, Google Chat, Generic webhook, Alphorn, ...; core/notify owns them, their secrets and the
// delivery). Product modules keep their own alert rules and store the IDs of the channels a rule
// notifies; when a rule fires they call Notifier.Notify. Delivery is asynchronous, retried and
// bounded; Notify only validates and enqueues, so it is safe inside an ingest transaction's
// aftermath (call it after commit).

// Severity of a notification, also used for formatting (colour, priority).
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityError    Severity = "error"
	SeverityCritical Severity = "critical"
	SeverityResolved Severity = "resolved" // a problem ended (monitor up again, finding resolved)
)

// Notification is channel-independent; core/notify formats it per channel type.
type Notification struct {
	Source   string   // module ID, e.g. "errors"
	Event    string   // machine name, e.g. "issue.new", "monitor.down", "finding.opened", "test"
	Severity Severity //
	Title    string   // one line
	Body     string   // plain text, a few lines at most
	URL      string   // absolute dashboard link to the subject, if any
	Fields   [][2]string
	Project  *Project // the project the subject belongs to, nil for org-wide subjects
	// Data is the structured subject for machine consumers (Generic webhook, Alphorn): e.g. the
	// issue. Never secrets or raw payloads with personal data beyond what the dashboard shows.
	Data map[string]any
	// DedupKey lets channels collapse repeats (same issue, same monitor); optional.
	DedupKey string
}

// Notifier is implemented by core/notify.
type Notifier interface {
	// Notify enqueues n for each of the org's channels in channelIDs. Unknown or disabled channels
	// are skipped. It never blocks on delivery, and enqueues also when ctx is already cancelled.
	Notify(ctx context.Context, org Org, channelIDs []string, n Notification) error
	// ValidChannels reports which of ids are not channels of org (for 422 field errors when a rule
	// is saved).
	ValidChannels(ctx context.Context, org Org, ids []string) (unknown []string, err error)
}

// NopNotifier drops everything; the default until core/notify is wired.
type NopNotifier struct{}

func (NopNotifier) Notify(context.Context, Org, []string, Notification) error { return nil }
func (NopNotifier) ValidChannels(_ context.Context, _ Org, ids []string) ([]string, error) {
	return ids, nil
}

// ChannelImporter is implemented by core/notify alongside Notifier, for one-off migrations of
// webhook targets a module stored itself before channels existed: it creates a channel of org and
// returns its ID. Check for it with a type assertion on Deps.Notify.
type ChannelImporter interface {
	ImportWebhook(ctx context.Context, org Org, name, typ, url string) (id string, err error)
}
