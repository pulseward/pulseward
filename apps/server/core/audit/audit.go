// Package audit is the core audit log module. It implements kernel.Auditor.
//
// STUB: writes audit events to the log only until implemented.
package audit

import (
	"context"
	"io/fs"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

type Module struct {
	deps  kernel.Deps
	users kernel.Directory
}

// SetDirectory wires the user directory (auth); called once at startup.
func (m *Module) SetDirectory(d kernel.Directory) { m.users = d }

func New(deps kernel.Deps) *Module { return &Module{deps: deps} }

func (m *Module) Info() kernel.Info                { return kernel.Info{ID: "audit", Label: "Audit log", Core: true} }
func (m *Module) Migrations() fs.FS                { return nil }
func (m *Module) Permissions() []kernel.Permission { return nil }
func (m *Module) Register(r *kernel.Router) error  { return nil }

func (m *Module) Record(ctx context.Context, e kernel.AuditEvent) {
	m.deps.Log.Info("audit", "action", e.Action, "org", e.OrgID, "project", e.ProjectID, "target", e.TargetType, "target_id", e.TargetID)
}
