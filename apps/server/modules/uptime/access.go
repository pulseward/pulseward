// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/password"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Who may see a published status page: status_pages.access is public, password or members. Every
// public route that shows something of a page (JSON, history, feed, subscribe) resolves it with
// visiblePage. A page that is not public answers
//
//	403 password_required   until POST .../unlock {password} set the page's cookie
//	403 sign_in_required    members page without a session (dashboard address only, so no custom domain)
//	404                     members page for a user without uptime.overview.view in its project
//
// and names neither title nor content before that. The unlock cookie is an HMAC over the page, its
// expiry and the password hash: a new password locks everyone out again, and nothing is stored.
//
//	POST /api/v1/uptime/public/status-pages/{slug}/unlock {password} -> 204 | 422 | 429

const (
	accessPublic   = "public"
	accessPassword = "password"
	accessMembers  = "members"

	unlockCookie   = "pulseward_page"
	unlockTTL      = 30 * 24 * time.Hour
	unlocksPerIP   = 20  // attempts per page and IP (IPv6: /64) in unlockWindow
	unlocksPerPage = 300 // attempts per page from all addresses together in unlockWindow
	unlockWindow   = 15 * time.Minute
	unlockParallel = 4 // password checks at a time: each takes 19 MiB
	minPagePass    = 8
	maxPagePass    = 200
)

type visible struct {
	id      string
	private bool // not public: never cached by proxies
}

// cache sets how long the answer may be reused; answers of pages that are not public never are.
func (v visible) cache(w http.ResponseWriter, seconds int) {
	if v.private {
		w.Header().Set("Cache-Control", "private, no-store")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(seconds))
}

// visiblePage resolves the slug in r's path to a published page the visitor may see.
func (m *Module) visiblePage(w http.ResponseWriter, r *http.Request) (visible, error) {
	ctx := r.Context()
	var id, access, hash, orgID, projectID string
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, access, password_hash, org_id::text, project_id::text FROM uptime.status_pages
		WHERE slug = $1 AND published`, r.PathValue("slug")).Scan(&id, &access, &hash, &orgID, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return visible{}, errPageMissing
	}
	if err != nil {
		return visible{}, fmt.Errorf("find page: %w", err)
	}
	v := visible{id: id, private: access != accessPublic}
	v.cache(w, 0) // refusals of a private page are not cached either
	switch access {
	case accessPublic:
		w.Header().Del("Cache-Control") // the handler decides
		return v, nil
	case accessPassword:
		if c, err := r.Cookie(unlockCookie); err == nil && m.unlocked(c.Value, id, hash, time.Now()) {
			return v, nil
		}
		return visible{}, kernel.Errorf(http.StatusForbidden, "password_required", "This status page needs a password.")
	}
	return v, m.memberMaySee(ctx, orgID, projectID)
}

// memberMaySee is nil for a signed-in user who may see Uptime in the project.
func (m *Module) memberMaySee(ctx context.Context, orgID, projectID string) error {
	pr, ok := kernel.PrincipalFrom(ctx)
	if !ok {
		return kernel.Errorf(http.StatusForbidden, "sign_in_required", "This status page is for members only. Sign in to see it.")
	}
	if m.tenancy == nil {
		return errPageMissing
	}
	can, err := m.tenancy.Can(ctx, pr, "uptime.overview.view", kernel.Org{ID: orgID}, &kernel.Project{ID: projectID, OrgID: orgID})
	switch {
	case errors.Is(err, kernel.ErrTwoFactorRequired):
		return kernel.Errorf(http.StatusForbidden, "two_factor_required", "This organization requires two-factor authentication. Enable it, or sign in again with your code.")
	case errors.Is(err, kernel.ErrSignInMethod):
		return kernel.Errorf(http.StatusForbidden, "sign_in_method_required", "This organization does not allow the way you signed in. Sign in with a method it allows.")
	case err != nil:
		return fmt.Errorf("page access: %w", err)
	case !can:
		return errPageMissing
	}
	return nil
}

// unlockToken is the cookie value that opens page id until expires, as long as its password stays.
func (m *Module) unlockToken(id, hash string, expires time.Time) string {
	exp := strconv.FormatInt(expires.Unix(), 10)
	h := hmac.New(sha256.New, m.sealer.key)
	h.Write([]byte("page-unlock/" + id + "/" + exp + "/" + hash))
	return exp + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func (m *Module) unlocked(token, id, hash string, now time.Time) bool {
	exp, _, _ := strings.Cut(token, ".")
	at, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || m.sealer.key == nil || hash == "" || now.Unix() >= at {
		return false
	}
	return hmac.Equal([]byte(token), []byte(m.unlockToken(id, hash, time.Unix(at, 0))))
}

func (m *Module) unlockPage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	slug := r.PathValue("slug")
	var in struct {
		Password string `json:"password"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id, hash string
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, password_hash FROM uptime.status_pages WHERE slug = $1 AND published AND access = 'password'`, slug).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.sealer.key == nil) {
		return errPageMissing
	}
	if err != nil {
		return fmt.Errorf("find page: %w", err)
	}
	now := time.Now()
	// The page limit stops guessing from many addresses. It can keep new visitors out for a while;
	// whoever has the cookie stays in. Attempts refused per address do not count towards it.
	if !m.unlockIP.allow(id+" "+ipKey(kernel.MetaFrom(ctx).IP), now) || !m.unlockAll.allow(id, now) {
		w.Header().Set("Retry-After", strconv.Itoa(int(unlockWindow.Seconds())))
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again in a few minutes.")
	}
	select {
	case m.unlocks <- struct{}{}:
		defer func() { <-m.unlocks }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if len(in.Password) > maxPagePass || !password.Verify(hash, in.Password) {
		return kernel.Invalid(map[string]string{"password": "is not correct"})
	}
	http.SetCookie(w, &http.Cookie{Name: unlockCookie, Value: m.unlockToken(id, hash, now.Add(unlockTTL)), Path: "/api/v1/uptime/public/status-pages/" + slug,
		MaxAge: int(unlockTTL.Seconds()), HttpOnly: true, Secure: strings.HasPrefix(m.baseURL, "https://"), SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ipKey groups IPv6 addresses by /64 (one host usually holds the whole prefix).
func ipKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.Prefix(64)
	return p.String()
}

// checkAccess validates the page's access settings (cur nil: a new page) and fills in what the
// caller left out: access unchanged or public; subscriptions off for members, who would otherwise
// mail the page's posts to any address.
func (m *Module) checkAccess(in *pageInput, cur *pageJSON, subscribe *bool, bad map[string]string) {
	if in.Access == "" {
		in.Access = accessPublic
		if cur != nil {
			in.Access = cur.Access
		}
	}
	switch in.Access {
	case accessPublic:
	case accessPassword:
		switch {
		case m.sealer.key == nil:
			bad["access"] = "a password needs PULSEWARD_SECRET_KEY to be set"
		case in.Password == "" && (cur == nil || cur.Access != accessPassword):
			bad["password"] = "is required"
		case in.Password != "" && (len(in.Password) < minPagePass || len(in.Password) > maxPagePass):
			bad["password"] = fmt.Sprintf("must be %d to %d characters", minPagePass, maxPagePass)
		}
	case accessMembers:
		if in.Domain != "" {
			bad["domain"] = "a page for members has no domain of its own: they are only signed in on this address"
		}
		if in.Subscribe != nil && *in.Subscribe {
			bad["subscriptions"] = "must be off for a page only members may see"
		}
		*subscribe = false
	default:
		bad["access"] = "must be public, password or members"
	}
	if in.Password != "" && in.Access != accessPassword {
		bad["password"] = "only applies to access password"
	}
}
