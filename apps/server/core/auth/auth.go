// Package auth is the core authentication module: users, sessions, passwords, OAuth/OIDC sign-in,
// two-factor authentication. It implements kernel.Authenticator and kernel.Directory.
//
// STUB: Authenticate denies every request until implemented. Users (kernel.Directory) is real.
package auth

import (
	"context"
	"embed"
	"io/fs"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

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
func (m *Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}
func (m *Module) Permissions() []kernel.Permission { return nil }
func (m *Module) Register(r *kernel.Router) error  { return nil }

func (m *Module) Authenticate(*http.Request) (kernel.Principal, error) {
	return kernel.Principal{}, kernel.ErrUnauthenticated
}

// Users implements kernel.Directory.
func (m *Module) Users(ctx context.Context, ids []string) (map[string]kernel.UserInfo, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, email, name, coalesce(avatar_url, ''), false
		FROM auth.users WHERE id::text = ANY($1)`, ids)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[kernel.UserInfo])
	if err != nil {
		return nil, err
	}
	out := make(map[string]kernel.UserInfo, len(list))
	for _, u := range list {
		out[u.ID] = u
	}
	return out, nil
}
