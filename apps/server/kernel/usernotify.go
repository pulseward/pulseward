// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// Personal notifications: besides alert rules (Notifier, org channels), a module can put a
// notification into the in-app inbox of specific users (the bell in the top bar; core/notifications):
// an issue assigned to them, a comment on their issue, an @mention. Account notifications (org nil)
// go to the user alone.

// Categories of personal notifications; each user can switch a category off.
const (
	CategoryAssigned = "assigned" // something was assigned to you
	CategoryComments = "comments" // a comment on something assigned to you
	CategoryMentions = "mentions" // someone @mentioned you
	CategoryAccount  = "account"  // security changes of your account
)

// UserNotifier is implemented by core/notifications.
type UserNotifier interface {
	// NotifyUsers puts n into the inboxes of users. With an org, n.Project is required and every
	// recipient must hold "<n.Source>.overview.view" in it (checked here, without the org's session
	// policies: the item only links); the acting user (Principal in ctx) is skipped. With org nil
	// (account notifications) nobody is skipped. Users who switched the category off get nothing;
	// an unread item with the same n.DedupKey is updated (count, title, time) instead of adding one.
	// Only the path and query of n.URL are kept. Call it after commit; it never blocks on delivery.
	NotifyUsers(ctx context.Context, org *Org, users []string, category string, n Notification) error
	// Mentioned returns the members of org named by @handles in text: a handle matches a member's
	// name without spaces, their first name or the local part of their email address, ignoring
	// case, and only when exactly one member matches. NotifyUsers still checks their permission.
	Mentioned(ctx context.Context, org Org, text string) ([]string, error)
}

// NopUserNotifier drops everything; for tests and unwired setups.
type NopUserNotifier struct{}

func (NopUserNotifier) NotifyUsers(context.Context, *Org, []string, string, Notification) error {
	return nil
}
func (NopUserNotifier) Mentioned(context.Context, Org, string) ([]string, error) { return nil, nil }
