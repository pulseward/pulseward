// SPDX-License-Identifier: AGPL-3.0-only

// Package notifications is the core module for personal in-app notifications: every user has an
// inbox (the bell in the top bar) that modules fill through kernel.UserNotifier (an issue assigned
// to you, a comment on it, an @mention, a security change of your account). Recipients must hold
// the source's view permission at send time, and the inbox re-checks it whenever it is read, so an
// item of a project the user can no longer see disappears. Routes are session-only: an API token
// never reads a user's notifications. Alert rules keep using org channels (core/notify). Users can
// have both pushed to their devices (push.go).
package notifications

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	maxRecipients = 100  // users per NotifyUsers call
	maxMentions   = 20   // handles per text
	hourlyCap     = 100  // new or updated items per user per hour; beyond, items are dropped (account items exempt)
	keepItems     = 2000 // per user
	retention     = 90 * 24 * time.Hour
	maxTitle      = 300  // runes
	maxBody       = 1000 // runes
	pruneEvery    = time.Hour
)

// tenancyCore is what the inbox needs of core/tenancy (wired by SetCore in cmd/pulseward).
type tenancyCore interface {
	Can(ctx context.Context, p kernel.Principal, perm string, org kernel.Org, project *kernel.Project) (bool, error)
	ProjectsWith(ctx context.Context, p kernel.Principal, perm string, org kernel.Org) ([]kernel.Project, error)
	UserCan(ctx context.Context, userID, perm string, org kernel.Org, project *kernel.Project) (bool, error)
	MembersSince(ctx context.Context, orgID string) (map[string]time.Time, error)
	OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error)
}

// authCore is what this module needs of core/auth: users for mention handles, and the live sessions
// behind push devices.
type authCore interface {
	kernel.Directory
	SessionPrincipals(ctx context.Context, ids []string) (map[string]kernel.Principal, error)
}

type Module struct {
	deps    kernel.Deps
	auth    authCore
	ten     tenancyCore
	push    pusher
	pushes  *ratelimit.Window // personal pushes and tests per user
	baseURL string            // PULSEWARD_BASE_URL: the contact push services see
}

func New(deps kernel.Deps) *Module {
	return &Module{deps: deps, push: newPusher(), pushes: ratelimit.NewWindow(), baseURL: config.BaseURL()}
}

// SetCore wires auth and tenancy (permission checks); called once at startup. Without it
// NotifyUsers only delivers account notifications.
func (m *Module) SetCore(auth authCore, ten tenancyCore) { m.auth, m.ten = auth, ten }

func (*Module) Info() kernel.Info {
	return kernel.Info{ID: "notifications", Label: "Personal notifications", Core: true}
}

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

// Permissions: none. Every signed-in user has an inbox; what lands in it is checked per item.
func (*Module) Permissions() []kernel.Permission { return nil }

type category struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var categories = []category{
	{kernel.CategoryAssigned, "Assignments", "Someone else assigned an issue, incident or finding to you."},
	{kernel.CategoryComments, "Comments", "Someone commented on an issue assigned to you."},
	{kernel.CategoryMentions, "Mentions", "Someone mentioned you with @ in a comment."},
	{kernel.CategoryAccount, "Account security", "Your password was changed, two-factor authentication was turned off, a passkey was added or removed, or an API token was created."},
}

func validCategory(key string) bool {
	return slices.ContainsFunc(categories, func(c category) bool { return c.Key == key })
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// pathOf keeps the path and query of a dashboard URL (absolute with PULSEWARD_BASE_URL or a path),
// so items link inside the app whatever the base URL; anything else becomes no link.
func pathOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := u.EscapedPath()
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return ""
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// NotifyUsers implements kernel.UserNotifier.
func (m *Module) NotifyUsers(ctx context.Context, org *kernel.Org, users []string, cat string, n kernel.Notification) error {
	if !validCategory(cat) {
		return fmt.Errorf("notifications: unknown category %q", cat)
	}
	var orgID, projectID *string
	actor := ""
	if org != nil {
		if n.Project == nil || n.Project.OrgID != org.ID {
			return fmt.Errorf("notifications: %s %s needs a project of the org", n.Source, n.Event)
		}
		if m.ten == nil {
			return nil
		}
		orgID, projectID = &org.ID, &n.Project.ID
		if p, ok := kernel.PrincipalFrom(ctx); ok {
			actor = p.UserID // shown on the item; never notify people about their own action
		}
	}
	key := ""
	if n.DedupKey != "" {
		key = n.Source + ":" + n.Event + ":" + n.DedupKey
	}
	seen := map[string]bool{}
	for _, u := range users {
		if len(seen) >= maxRecipients {
			break
		}
		if seen[u] || u == actor || !uuidRe.MatchString(u) {
			continue
		}
		seen[u] = true
		if org != nil {
			ok, err := m.ten.UserCan(ctx, u, n.Source+".overview.view", *org, n.Project)
			if err != nil {
				return fmt.Errorf("notifications: permission check: %w", err)
			}
			if !ok {
				continue
			}
		}
		// Preference off and the hourly cap are checked in the same statement (account items are
		// exempt from the cap, so other members cannot crowd out a security warning); a repeat of an
		// unread item (same dedup key) bumps it instead of adding one.
		tag, err := m.deps.Pool.Exec(ctx, `INSERT INTO notifications.items
				(user_id, org_id, project_id, source, event, category, severity, title, body, path, dedup_key, actor_id)
			SELECT $1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($13, '')::uuid
			WHERE NOT EXISTS (SELECT 1 FROM notifications.preferences WHERE user_id = $1::uuid AND category = $6 AND mode = 'off')
			  AND ($6 = 'account' OR (SELECT count(*) FROM notifications.items WHERE user_id = $1::uuid AND updated_at > now() - interval '1 hour') < $12)
			ON CONFLICT (user_id, dedup_key) WHERE read_at IS NULL AND dedup_key <> '' DO UPDATE SET
				count = notifications.items.count + 1, severity = EXCLUDED.severity, title = EXCLUDED.title,
				body = EXCLUDED.body, path = EXCLUDED.path, actor_id = EXCLUDED.actor_id, updated_at = now()`,
			u, orgID, projectID, n.Source, n.Event, cat, string(n.Severity), clip(n.Title, maxTitle), clip(n.Body, maxBody),
			pathOf(n.URL), key, hourlyCap, actor)
		if err != nil {
			return fmt.Errorf("notifications: insert: %w", err)
		}
		// Repeats of one unread item do not count towards the cap above, but each would ring.
		if tag.RowsAffected() > 0 && (org == nil || m.pushes.Allow(u, hourlyCap, time.Hour)) {
			body := n.Body
			if org != nil {
				body = strings.TrimSuffix(cmp.Or(n.Project.Name, n.Project.Slug)+": "+n.Body, ": ")
			}
			m.enqueue(pushJob{user: u, org: org, proj: n.Project, perm: n.Source + ".overview.view", msg: newPush(n, body, key),
				hidden: "New notification in Pulseward", urgent: org == nil})
		}
	}
	return nil
}

// handleRe finds @handles that do not continue a word or an email address ("a@b.c" is no mention).
var handleRe = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.@+-])@([\p{L}\p{N}][\p{L}\p{N}._-]*)`)

// handles returns the distinct lower-case @handles of text, at most maxMentions.
func handles(text string) []string {
	var out []string
	for _, mm := range handleRe.FindAllStringSubmatch(text, -1) {
		h := strings.ToLower(strings.TrimRight(mm[1], ".-_"))
		if h == "" || utf8.RuneCountInString(h) > 64 || slices.Contains(out, h) {
			continue
		}
		if out = append(out, h); len(out) == maxMentions {
			break
		}
	}
	return out
}

// Mentioned implements kernel.UserNotifier.
// ponytail: loads every member of the org per comment containing "@"; a handle index if orgs grow to many thousands.
func (m *Module) Mentioned(ctx context.Context, org kernel.Org, text string) ([]string, error) {
	hs := handles(text)
	if len(hs) == 0 || m.ten == nil || m.auth == nil {
		return nil, nil
	}
	members, err := m.ten.MembersSince(ctx, org.ID)
	if err != nil {
		return nil, fmt.Errorf("mentions: members: %w", err)
	}
	users, err := m.auth.Users(ctx, slices.Collect(maps.Keys(members)))
	if err != nil {
		return nil, fmt.Errorf("mentions: users: %w", err)
	}
	byKey := map[string][]string{}
	add := func(k, id string) {
		if k = strings.ToLower(k); k != "" && !slices.Contains(byKey[k], id) {
			byKey[k] = append(byKey[k], id)
		}
	}
	for id, u := range users {
		words := strings.Fields(u.Name)
		add(strings.Join(words, ""), id)
		if len(words) > 0 {
			add(words[0], id)
		}
		if at := strings.LastIndex(u.Email, "@"); at > 0 {
			add(u.Email[:at], id)
		}
	}
	var out []string
	for _, h := range hs {
		if ids := byKey[h]; len(ids) == 1 && !slices.Contains(out, ids[0]) {
			out = append(out, ids[0])
		}
	}
	return out, nil
}

// Run sends personal pushes and prunes the inboxes: items older than the retention, and beyond
// keepItems per user.
func (m *Module) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	for range pushWorkers {
		wg.Go(func() { m.pushWorker(ctx) })
	}
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		if err := m.prune(ctx); err != nil && !errors.Is(err, context.Canceled) {
			m.deps.Log.Error("prune notifications", "err", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// ponytail: the per-user cap ranks the whole table hourly; bounded by keepItems per user.
func (m *Module) prune(ctx context.Context) error {
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM notifications.items WHERE updated_at < $1`, time.Now().Add(-retention)); err != nil {
		return err
	}
	_, err := m.deps.Pool.Exec(ctx, `DELETE FROM notifications.items i USING (
			SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY user_id ORDER BY updated_at DESC, id DESC) AS n
				FROM notifications.items) r WHERE n > $1) d
		WHERE i.id = d.id`, keepItems)
	return err
}
