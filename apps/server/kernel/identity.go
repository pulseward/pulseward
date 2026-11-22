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
	// TwoFactor: the user has two-factor authentication enabled (and therefore passed it to get this session).
	TwoFactor bool
	// Method is how the session signed in: "password" or "oauth:<provider>" ("" for sessions from
	// before methods were recorded). Orgs may restrict it (Tenancy.Can returns ErrSignInMethod).
	Method string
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
	// ErrTwoFactorRequired: the org requires 2FA and the user has not enabled it. Tenancy.Can returns it;
	// the router answers 403 "two_factor_required" so the dashboard can send the user to enable 2FA.
	ErrTwoFactorRequired = errors.New("two-factor authentication required")
	// ErrSignInMethod: the org only allows other sign-in methods than the session used. Tenancy.Can
	// returns it; the router answers 403 "sign_in_method_required".
	ErrSignInMethod = errors.New("sign-in method not allowed")
)

// UserInfo is the public profile of a user.
type UserInfo struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	TwoFactor bool   `json:"twoFactorEnabled"`
}

// Directory is implemented by the auth module: how other modules look up users without reading auth tables.
type Directory interface {
	// Users returns the users with the given IDs; unknown IDs are missing from the map.
	Users(ctx context.Context, ids []string) (map[string]UserInfo, error)
}

// Authenticator is implemented by the auth module.
type Authenticator interface {
	// Authenticate returns the signed-in user of a dashboard request, or ErrUnauthenticated.
	Authenticate(r *http.Request) (Principal, error)
}

// KeyAuthenticator is implemented by the tenancy module (it owns project API keys).
// KeyKind says what a project API key may do. Ingest keys can end up in public places (a Sentry
// DSN in a browser bundle), so they only send data. Upload keys are secret (CI, sentry-cli) and
// may write artifacts such as source maps.
type KeyKind string

const (
	KeyIngest KeyKind = "ingest"
	KeyUpload KeyKind = "upload"
)

type KeyAuthenticator interface {
	// ResolveKey resolves a raw project API key issued for module and kind to its project, or returns
	// ErrUnauthenticated. A key only opens the ingest routes of its own module: a public Sentry DSN
	// key must not be able to feed the security module.
	// Where the key sits in the request is the router's (or the ingest route's) business.
	ResolveKey(ctx context.Context, module string, kind KeyKind, raw string) (Principal, Org, Project, error)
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
	// ProjectsWith lists org's projects on which p holds the project-scoped perm (by role or
	// grant), ordered by name. Empty for non-members; ErrTwoFactorRequired like Can.
	ProjectsWith(ctx context.Context, p Principal, perm string, org Org) ([]Project, error)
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
	keyProjects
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

// ProjectsFrom returns the projects an OrgWide route covers: those the user may see with the
// route's permission, narrowed by ?project=<slug> (repeatable). Never empty inside a handler.
func ProjectsFrom(ctx context.Context) []Project {
	p, _ := ctx.Value(keyProjects).([]Project)
	return p
}

// ProjectIDs is ProjectsFrom as IDs, for `WHERE project_id = ANY($1)`.
func ProjectIDs(ctx context.Context) []string {
	ps := ProjectsFrom(ctx)
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	return ids
}

func MetaFrom(ctx context.Context) RequestMeta { m, _ := ctx.Value(keyMeta).(RequestMeta); return m }

func WithMeta(ctx context.Context, m RequestMeta) context.Context {
	return context.WithValue(ctx, keyMeta, m)
}
