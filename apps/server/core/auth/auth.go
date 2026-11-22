// Package auth is the core authentication module: users, sessions, passwords, OAuth/OIDC sign-in,
// two-factor authentication. It implements kernel.Authenticator.
//
// STUB: denies every request until implemented.
package auth

import (
	"io/fs"
	"net/http"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

type Module struct {
	deps    kernel.Deps
	tenancy kernel.Tenancy
}

func New(deps kernel.Deps, tenancy kernel.Tenancy) *Module {
	return &Module{deps: deps, tenancy: tenancy}
}

func (m *Module) Info() kernel.Info {
	return kernel.Info{ID: "auth", Label: "Authentication", Core: true}
}
func (m *Module) Migrations() fs.FS                { return nil }
func (m *Module) Permissions() []kernel.Permission { return nil }
func (m *Module) Register(r *kernel.Router) error  { return nil }

func (m *Module) Authenticate(*http.Request) (kernel.Principal, error) {
	return kernel.Principal{}, kernel.ErrUnauthenticated
}
