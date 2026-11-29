// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"fmt"
	"regexp"
	"strings"
)

// Role is a predefined organization role. Every member holds exactly one; individual
// permissions can be granted on top (org-wide or for one project), never taken away.
type Role string

const (
	RoleViewer Role = "viewer"
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner" // holds every permission
)

// Roles in ascending order of power.
var Roles = []Role{RoleViewer, RoleMember, RoleAdmin, RoleOwner}

// Rank orders roles; -1 for an unknown role.
func (r Role) Rank() int {
	for i, x := range Roles {
		if x == r {
			return i
		}
	}
	return -1
}

type Scope string

const (
	ScopeOrg     Scope = "org"     // only grantable org-wide (settings, members, billing)
	ScopeProject Scope = "project" // grantable org-wide or for a single project
)

// Permission is one grantable capability. Modules declare theirs in Module.Permissions.
type Permission struct {
	// Key is "<module id>.<area>.<verb>" (e.g. "security.findings.view"). Persisted: only ever add, never rename.
	Key   string
	Label string // shown in the permission editor
	Scope Scope
	// MinRole is the lowest predefined role holding the permission by default (owner holds everything).
	// Empty = owner only, grantable individually.
	MinRole Role
	// Sensitive explains, for the permission editor, why granting this deserves a second look.
	Sensitive string
	// Requires lists permissions that are granted together with this one (e.g. edit requires view).
	Requires []string
}

var keyRe = regexp.MustCompile(`^[a-z]+(\.[a-z_]+)+$`)

// Registry holds every permission of every module, keyed by Key.
type Registry struct {
	byKey map[string]Permission
	order []string
}

func NewRegistry() *Registry { return &Registry{byKey: map[string]Permission{}} }

// Add registers a module's permissions. Keys must start with the module ID; duplicates are an error.
func (r *Registry) Add(moduleID string, perms []Permission) error {
	for _, p := range perms {
		if !keyRe.MatchString(p.Key) || !strings.HasPrefix(p.Key, moduleID+".") {
			return fmt.Errorf("permission %q: key must be %s.<area>.<verb>", p.Key, moduleID)
		}
		if p.Scope != ScopeOrg && p.Scope != ScopeProject {
			return fmt.Errorf("permission %q: invalid scope %q", p.Key, p.Scope)
		}
		if p.MinRole != "" && p.MinRole.Rank() < 0 {
			return fmt.Errorf("permission %q: invalid role %q", p.Key, p.MinRole)
		}
		if _, dup := r.byKey[p.Key]; dup {
			return fmt.Errorf("permission %q registered twice", p.Key)
		}
		r.byKey[p.Key] = p
		r.order = append(r.order, p.Key)
	}
	return nil
}

func (r *Registry) Get(key string) (Permission, bool) { p, ok := r.byKey[key]; return p, ok }

// All returns every permission in registration order.
func (r *Registry) All() []Permission {
	out := make([]Permission, len(r.order))
	for i, k := range r.order {
		out[i] = r.byKey[k]
	}
	return out
}

// RoleHas reports whether role holds perm by default.
func (r *Registry) RoleHas(role Role, perm string) bool {
	if role == RoleOwner {
		return true
	}
	p, ok := r.byKey[perm]
	return ok && p.MinRole != "" && role.Rank() >= p.MinRole.Rank()
}
