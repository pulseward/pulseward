package kernel

import (
	"context"
	"errors"
	"net/http"
)

// Principal is who is making a request.
type Principal struct {
	Kind          PrincipalKind
	UserID        string // set for PrincipalUser
	SessionID     string // set for PrincipalUser
	KeyID         string // set for PrincipalKey
	InstanceAdmin bool
}

type PrincipalKind string

const (
	PrincipalUser PrincipalKind = "user" // dashboard session (cookie)
	PrincipalKey  PrincipalKind = "key"  // project API / ingestion key
)

type Org struct {
	ID, Slug, Name string
}

type Project struct {
	ID, OrgID, Slug, Name string
}

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrNotFound        = errors.New("not found")
)

// Authenticator is implemented by the auth module.
type Authenticator interface {
	// Authenticate returns the signed-in user of a dashboard request, or ErrUnauthenticated.
	Authenticate(r *http.Request) (Principal, error)
}

// KeyAuthenticator is implemented by the tenancy module (it owns project API keys).
type KeyAuthenticator interface {
	// AuthenticateKey resolves the request's API key (Authorization: Bearer <key>) to its project,
	// or returns ErrUnauthenticated.
	AuthenticateKey(r *http.Request) (Principal, Org, Project, error)
}

// Tenancy is implemented by the tenancy module: tenants and the single permission check.
type Tenancy interface {
	// Org resolves an organization by slug; ErrNotFound if missing.
	Org(ctx context.Context, slug string) (Org, error)
	// Project resolves a project of org by slug; ErrNotFound if missing.
	Project(ctx context.Context, org Org, slug string) (Project, error)
	// Can is THE permission check. project nil = org-wide permission.
	// It must return false (not an error) for non-members, so callers can answer 404.
	Can(ctx context.Context, p Principal, perm string, org Org, project *Project) (bool, error)
	// InvitationEmail returns the invited email for a pending, unexpired invitation token,
	// or ErrNotFound. Auth uses it to allow invite-only sign-up.
	InvitationEmail(ctx context.Context, token string) (string, error)
}

// Request-scoped values, set by the Router before a handler runs.
type ctxKey int

const (
	keyPrincipal ctxKey = iota
	keyOrg
	keyProject
	keyMeta
)

// RequestMeta is the request's origin, for audit and security events.
type RequestMeta struct {
	IP        string
	UserAgent string
	RequestID string
}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, keyPrincipal, p)
}

// PrincipalFrom returns the request's principal; ok is false on public routes.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(keyPrincipal).(Principal)
	return p, ok
}

// OrgFrom returns the organization resolved from the route ({org}); zero value outside org routes.
func OrgFrom(ctx context.Context) Org { o, _ := ctx.Value(keyOrg).(Org); return o }

// ProjectFrom returns the project resolved from the route ({project}) or the API key.
func ProjectFrom(ctx context.Context) Project { p, _ := ctx.Value(keyProject).(Project); return p }

func MetaFrom(ctx context.Context) RequestMeta { m, _ := ctx.Value(keyMeta).(RequestMeta); return m }

func WithMeta(ctx context.Context, m RequestMeta) context.Context {
	return context.WithValue(ctx, keyMeta, m)
}
