// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// Principal is who is making a request.
type Principal struct {
	Kind          PrincipalKind
	UserID        string // set for PrincipalUser
	SessionID     string // set for PrincipalUser
	KeyID         string // set for PrincipalKey
	InstanceAdmin bool
	// TwoFactor: this session (or the token's creating session) passed two-factor authentication,
	// and 2FA is still enabled. A session from before the user enabled 2FA does not count.
	TwoFactor bool
	// Method is how the session signed in: "password", "passkey" or "oauth:<provider>" ("" for
	// sessions from before methods were recorded). Orgs may restrict it (Tenancy.Can returns ErrSignInMethod).
	Method string
	// TokenID is set when a personal API token authenticated the request (Kind stays PrincipalUser:
	// the token acts as its user). Scopes and TokenOrg then narrow what the user may do; see TokenAllows.
	TokenID string
	// Scopes are the token's permission patterns (see ScopeMatch). Unused without TokenID.
	Scopes []string
	// TokenOrg restricts the token to one organization (ID); "" = every org of the user.
	TokenOrg string
}

// TokenAllows reports whether the principal's API token (if any) covers perm in the org orgID.
// Sessions are not narrowed. Tenancy.Can applies it on top of roles and grants: a token never adds.
func (p Principal) TokenAllows(perm, orgID string) bool {
	if p.TokenID == "" {
		return true
	}
	if p.TokenOrg != "" && p.TokenOrg != orgID {
		return false
	}
	for _, s := range p.Scopes {
		if ScopeMatch(s, perm) {
			return true
		}
	}
	return false
}

// ScopeMatch reports whether the scope pattern covers the permission key. Patterns are dot-separated
// like keys; "*" matches one segment, a trailing "*" every remaining segment: "*" (everything),
// "uptime.*" (one module), "*.*.view" (read-only), or an exact key.
func ScopeMatch(pattern, perm string) bool {
	ps, ks := strings.Split(pattern, "."), strings.Split(perm, ".")
	for i, seg := range ps {
		if i >= len(ks) {
			return false
		}
		if seg == "*" && i == len(ps)-1 {
			return true
		}
		if seg != "*" && seg != ks[i] {
			return false
		}
	}
	return len(ps) == len(ks)
}

type PrincipalKind string

const (
	PrincipalUser PrincipalKind = "user" // dashboard session (cookie) or personal API token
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
	// ErrTwoFactorRequired: the org requires 2FA and the session has not passed it. Tenancy.Can returns it;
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

// Person is another user as module data shows them (assignee, comment author, who acted). No email:
// viewers cannot see the member list. Former: no longer able to see the project (left the org, lost
// access); name and avatar are withheld.
type Person struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	Former    bool   `json:"former,omitempty"`
}

// Directory is implemented by the auth module: how other modules look up users without reading auth tables.
type Directory interface {
	// Users returns the users with the given IDs; unknown IDs are missing from the map.
	Users(ctx context.Context, ids []string) (map[string]UserInfo, error)
}

// Authenticator is implemented by the auth module.
type Authenticator interface {
	// Authenticate returns the signed-in user of a request, or ErrUnauthenticated: from
	// "Authorization: Bearer <personal API token>" when that header is present (cookies are then
	// ignored), else from the dashboard session cookie.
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
	// UserCan is Can for a user who is not making the request (an assignee, a comment author, a
	// recipient): roles and grants only, without the org's session policies (2FA, sign-in methods),
	// which only a session can pass. Never use it to authorize a request.
	UserCan(ctx context.Context, userID, perm string, org Org, project *Project) (bool, error)
	// ProjectsWith lists org's projects on which p holds the project-scoped perm (by role or
	// grant), ordered by name. Empty for non-members; ErrTwoFactorRequired like Can.
	ProjectsWith(ctx context.Context, p Principal, perm string, org Org) ([]Project, error)
	// InvitationEmail returns the invited email for a pending, unexpired invitation token,
	// or ErrNotFound. Auth uses it to allow invite-only sign-up.
	InvitationEmail(ctx context.Context, token string) (string, error)
}

// KeyActivity is optionally implemented by the Tenancy: whether an ingest key of module in one of
// the projects was ever used. An app that connected counts as set up before it sends data (the
// Sentry SDK's sessions, the security SDK's policy fetch), so products check it beside their own data.
type KeyActivity interface {
	IngestKeyUsed(ctx context.Context, projectIDs []string, module string) (bool, error)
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

// ProjectSlugs maps the IDs of ProjectsFrom to their slugs, for rows from several projects.
func ProjectSlugs(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, p := range ProjectsFrom(ctx) {
		out[p.ID] = p.Slug
	}
	return out
}

// ShortID is how a numbered entity is shown and addressed: the upper-case project slug, a tag naming
// the kind and the entity's number in its project, e.g. WEB-SEC-12 (a security finding). The project
// in the ID lets an OrgWide route find it among ProjectsFrom, so hidden projects answer 404.
func ShortID(projectSlug, tag string, n int64) string {
	return strings.ToUpper(projectSlug) + "-" + tag + "-" + strconv.FormatInt(n, 10)
}

// ResolveShortID finds the project and number of a ShortID with tag (case-insensitive) among
// projects; ok is false for anything else, e.g. a UUID or a project not among them.
func ResolveShortID(s, tag string, projects []Project) (Project, int64, bool) {
	i := strings.LastIndexByte(s, '-')
	if i < 1 || len(s)-i-1 > 18 || strings.Trim(s[i+1:], "0123456789") != "" {
		return Project{}, 0, false
	}
	n, err := strconv.ParseInt(s[i+1:], 10, 64)
	suffix := "-" + tag
	head := s[:i]
	if err != nil || n < 1 || len(head) <= len(suffix) || !strings.EqualFold(head[len(head)-len(suffix):], suffix) {
		return Project{}, 0, false
	}
	slug := strings.ToLower(head[:len(head)-len(suffix)])
	for _, p := range projects {
		if p.Slug == slug {
			return p, n, true
		}
	}
	return Project{}, 0, false
}

func MetaFrom(ctx context.Context) RequestMeta { m, _ := ctx.Value(keyMeta).(RequestMeta); return m }

func WithMeta(ctx context.Context, m RequestMeta) context.Context {
	return context.WithValue(ctx, keyMeta, m)
}
