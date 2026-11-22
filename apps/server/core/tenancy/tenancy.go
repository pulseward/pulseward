// Package tenancy is the core tenancy and access module: organizations, projects, environments,
// memberships with predefined roles, individual permission grants, invitations and project API keys.
// It implements kernel.Tenancy (including THE permission check, Can) and kernel.KeyAuthenticator.
//
// STUB: knows no tenants and denies everything until implemented.
package tenancy

import (
	"context"
	"io/fs"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

type Module struct {
	deps  kernel.Deps
	perms *kernel.Registry
	users kernel.Directory
}

// SetDirectory wires the user directory (auth); called once at startup.
func (m *Module) SetDirectory(d kernel.Directory) { m.users = d }

func New(deps kernel.Deps, perms *kernel.Registry) *Module {
	return &Module{deps: deps, perms: perms}
}

func (m *Module) Info() kernel.Info {
	return kernel.Info{ID: "tenancy", Label: "Organizations", Core: true}
}
func (m *Module) Migrations() fs.FS                { return nil }
func (m *Module) Permissions() []kernel.Permission { return nil }
func (m *Module) Register(r *kernel.Router) error  { return nil }

func (m *Module) Org(context.Context, string) (kernel.Org, error) {
	return kernel.Org{}, kernel.ErrNotFound
}
func (m *Module) Project(context.Context, kernel.Org, string) (kernel.Project, error) {
	return kernel.Project{}, kernel.ErrNotFound
}
func (m *Module) Can(context.Context, kernel.Principal, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
}
func (m *Module) InvitationEmail(context.Context, string) (string, error) {
	return "", kernel.ErrNotFound
}
func (m *Module) ResolveKey(context.Context, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}
