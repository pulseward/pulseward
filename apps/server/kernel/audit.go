// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// AuditEvent is one entry in the audit log. The actor (principal) and request meta (IP,
// user agent) are taken from ctx by the Auditor; callers never pass them.
type AuditEvent struct {
	// Action is "<module id>.<entity>.<verb>" in past tense, e.g. "tenancy.member.role_changed".
	Action    string
	OrgID     string // empty for instance-level events (e.g. sign-in)
	ProjectID string
	// Target names what was acted on, e.g. ("user", "<id>").
	TargetType string
	TargetID   string
	// Meta holds non-sensitive details (old/new role, key prefix). Never secrets, tokens or passwords.
	Meta map[string]any
}

// Auditor is implemented by the audit module. Call Record right after the change succeeded.
// It never returns an error: a failed write is logged by the Auditor and must not undo the change.
type Auditor interface {
	Record(ctx context.Context, e AuditEvent)
}
