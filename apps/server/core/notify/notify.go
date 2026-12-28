// SPDX-License-Identifier: AGPL-3.0-only

// Package notify is the core notifications module: org-wide notification channels (Slack, Discord,
// Microsoft Teams, Google Chat, Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram,
// Push to members' devices), their encrypted secrets, the delivery outbox and its worker. It implements kernel.Notifier: product
// modules keep their own alert rules, store channel IDs and call Notify; formatting per channel type
// happens only here (format.go, vendors.go).
//
// Channel URLs often embed a token (Slack, Discord, Teams, ntfy topics), signing secrets, API keys,
// routing keys and bot tokens are credentials, and email recipients are personal data: they are sealed with AES-GCM under a key derived from
// PULSEWARD_SECRET_KEY, never returned by the API, never logged and never put in audit meta.
package notify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	deps    kernel.Deps
	key     []byte       // nil when PULSEWARD_SECRET_KEY is missing: channels cannot be saved
	client  *http.Client // safehttp
	baseURL string       // PULSEWARD_BASE_URL, for links in test notifications
	mail    mailer       // core/mail, for email channels; nil = no email
	push    pusher       // core/notifications, for push channels; nil = no push
	wake    chan struct{}
	tests   *ratelimit.Window // channel tests per channel and per user (spam relay)

	// Set by SetCore, for silences: who created them, the org's projects and the product modules.
	dir      kernel.Directory
	orgs     orgLookup
	products []string
}

// orgLookup is what notify needs of tenancy beyond kernel.Tenancy: an org's projects, to validate a
// silence's project IDs, and its members, to validate a Push channel's.
type orgLookup interface {
	MembersSince(ctx context.Context, orgID string) (map[string]time.Time, error)
	OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error)
}

// SetCore wires the user directory, the org lookup and the registered modules (product module IDs
// are what silences may name as sources); called once at startup after the modules are added.
func (m *Module) SetCore(dir kernel.Directory, orgs orgLookup, mods []kernel.Module) {
	m.dir, m.orgs = dir, orgs
	for _, mod := range mods {
		if i := mod.Info(); !i.Core {
			m.products = append(m.products, i.ID)
		}
	}
}

// mailer is what email channels need of core/mail: SendEach delivers over SMTP right away (not via
// the mail outbox), one message per recipient, so the delivery log records the SMTP outcome and
// notify's own retries apply. It returns one error per recipient; errors may implement
// Permanent() bool.
type mailer interface {
	Enabled() bool
	SendEach(ctx context.Context, m kernel.Mail) []error
}

// SetMail wires core/mail; called once at startup.
func (m *Module) SetMail(ml mailer) { m.mail = ml }

// pusher sends an alert to one member's devices right away (core/notifications PushAlert), if they
// may see its subject. Errors may implement Permanent() bool.
type pusher interface {
	PushAlert(ctx context.Context, userID string, org kernel.Org, n kernel.Notification) error
}

// SetPush wires core/notifications; called once at startup.
func (m *Module) SetPush(p pusher) { m.push = p }

func (m *Module) mailEnabled() bool { return m.mail != nil && m.mail.Enabled() }

// newClient builds the outbound client. Tests replace it to reach httptest servers on loopback;
// production always uses the SSRF guard.
var newClient = func() *http.Client { return safehttp.NewClient(nil) }

func New(deps kernel.Deps) *Module {
	m := &Module{deps: deps, client: newClient(), baseURL: config.BaseURL(),
		wake: make(chan struct{}, 1), tests: ratelimit.NewWindow()}
	// ponytail: read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		h := hmac.New(sha256.New, master)
		h.Write([]byte("pulseward/notify/channel-secret"))
		m.key = h.Sum(nil)
	}
	return m
}

func (*Module) Info() kernel.Info {
	return kernel.Info{ID: "notify", Label: "Notifications", Core: true}
}

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		// Names and types only: anyone who may edit alert rules in some product (often a project grant
		// on top of viewer) must be able to pick channels.
		{Key: "notify.channels.view", Label: "See notification channel names (to pick them in alert rules)", Scope: kernel.ScopeOrg, MinRole: kernel.RoleViewer},
		{Key: "notify.channels.manage", Label: "Manage notification channels and see their delivery log", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Sensitive: "Decides where alerts (issue titles, monitor states) are sent", Requires: []string{"notify.channels.view"}},
		{Key: "notify.silences.manage", Label: "Silence notifications of the organization, a product or a project for a while", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Sensitive: "Can stop every alert from reaching anyone", Requires: []string{"notify.channels.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerAPI(r)
	return nil
}

// Run delivers notifications and trims the delivery history.
func (m *Module) Run(ctx context.Context) error {
	m.runWorker(ctx)
	return nil
}

var errNoSecretKey = errors.New("PULSEWARD_SECRET_KEY is not set")

// secrets is what channels.secret seals.
type secrets struct {
	URL        string   `json:"url"`
	Secret     string   `json:"secret,omitempty"`     // Generic webhook signing secret, Alphorn API key, PagerDuty routing key, Telegram bot token, ntfy access token, coding agent token
	Recipients []string `json:"recipients,omitempty"` // Email
	ChatID     string   `json:"chatId,omitempty"`     // Telegram
	TopicID    int64    `json:"topicId,omitempty"`    // Telegram forum topic (message_thread_id)
	Members    []string `json:"members,omitempty"`    // Push: user IDs
	// Generic webhook: request headers of the user's choice. Values are credentials, never returned.
	Headers map[string]string `json:"headers,omitempty"`
}

func (m *Module) gcm() (cipher.AEAD, error) {
	if m.key == nil {
		return nil, errNoSecretKey
	}
	block, err := aes.NewCipher(m.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (m *Module) seal(s secrets) (string, error) {
	gcm, err := m.gcm()
	if err != nil {
		return "", err
	}
	plain, _ := json.Marshal(s)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil)), nil
}

func (m *Module) open(sealed string) (secrets, error) {
	var s secrets
	gcm, err := m.gcm()
	if err != nil {
		return s, err
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return s, err
	}
	if len(b) < gcm.NonceSize() {
		return s, errors.New("sealed secret too short")
	}
	plain, err := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(plain, &s)
}

// message is a stored notification: what Notify got plus the org, formatted per channel when sent.
type message struct {
	kernel.Notification
	Org  kernel.Org
	Time time.Time
}

// Notify implements kernel.Notifier: one pending delivery per enabled channel of org in ids. A
// resolution leaves coding agent channels out: there is nothing to fix.
func (m *Module) Notify(ctx context.Context, org kernel.Org, ids []string, n kernel.Notification) error {
	ids = uuids(ids)
	if len(ids) == 0 {
		return nil
	}
	n.Title, n.Body = cut(n.Title, 300), cut(n.Body, 2000)
	payload, err := json.Marshal(message{Notification: n, Org: org, Time: time.Now().UTC()})
	if err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}
	var project *string
	if n.Project != nil && uuidRe.MatchString(n.Project.ID) {
		project = &n.Project.ID
	}
	// The caller has committed what this is about: a shutdown or a client gone now must not lose it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	// An active silence of the org matching the source and project turns the deliveries into
	// 'silenced' records. Checked in this statement (no cache), so a silence applies on every
	// instance at once. Tests (Event "test") are never silenced, nor is the recovery of an alert
	// sent to the channel: an incident would stay open there. (Deliveries are kept 7 days; for an
	// older alert the recovery is silenced.)
	tag, err := m.deps.Pool.Exec(ctx, `INSERT INTO notify.deliveries (org_id, channel_id, source, event, severity, title, url, payload, status, silence_id)
		SELECT c.org_id, c.id, $3, $4, $5, $6, $7, $8, CASE WHEN s.id IS NULL THEN 'pending' ELSE 'silenced' END, s.id
		FROM notify.channels c LEFT JOIN LATERAL (SELECT s.id FROM notify.silences s
			WHERE s.org_id = $1 AND $4 <> 'test' AND s.ended_at IS NULL AND s.starts_at <= now() AND s.ends_at > now()
				AND (cardinality(s.sources) = 0 OR $3 = ANY(s.sources))
				AND (cardinality(s.project_ids) = 0 OR $9::uuid = ANY(s.project_ids))
				AND NOT ($5 = 'resolved' AND $10 <> '' AND coalesce((SELECT d.severity <> 'resolved' FROM notify.deliveries d
					WHERE d.channel_id = c.id AND d.payload->>'DedupKey' = $10 AND d.source = $3 AND d.event <> 'test' AND d.status IN ('pending', 'sent')
					ORDER BY d.created_at DESC, d.id DESC LIMIT 1), false))
			ORDER BY s.starts_at, s.id LIMIT 1) s ON true
		WHERE c.org_id = $1 AND c.id = ANY($2::uuid[]) AND c.enabled AND NOT ($5 = 'resolved' AND c.type = ANY($11::text[]))`,
		org.ID, ids, n.Source, n.Event, string(n.Severity), n.Title, n.URL, payload, project, n.DedupKey, agentTypes)
	if err != nil {
		return fmt.Errorf("enqueue notification: %w", err)
	}
	if tag.RowsAffected() > 0 { // silenced rows wake the worker too, harmlessly
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

// ValidChannels implements kernel.Notifier.
func (m *Module) ValidChannels(ctx context.Context, org kernel.Org, ids []string) ([]string, error) {
	var found []string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(id::text), '{}') FROM notify.channels WHERE org_id = $1 AND id = ANY($2::uuid[])`,
		org.ID, uuids(ids)).Scan(&found); err != nil {
		return nil, fmt.Errorf("check channels: %w", err)
	}
	var unknown []string
	for _, id := range ids {
		if !slices.Contains(found, id) {
			unknown = append(unknown, id)
		}
	}
	return unknown, nil
}

// ImportWebhook implements kernel.ChannelImporter: it creates a channel of org from a module's
// legacy webhook target (one-off migrations). typ "generic" is the old name of "webhook".
func (m *Module) ImportWebhook(ctx context.Context, org kernel.Org, name, typ, url string) (string, error) {
	if typ == "generic" {
		typ = "webhook"
	}
	if !slices.Contains([]string{"slack", "discord", "teams", "googlechat", "webhook", "alphorn"}, typ) {
		return "", fmt.Errorf("unknown webhook channel type %q", typ)
	}
	if err := safehttp.CheckURL(url); err != nil {
		return "", fmt.Errorf("webhook URL %w", err)
	}
	sealed, err := m.seal(secrets{URL: url})
	if err != nil {
		return "", err
	}
	var id string
	err = m.deps.Pool.QueryRow(ctx, `INSERT INTO notify.channels (org_id, name, type, host, secret) VALUES ($1, $2, $3, $4, $5) RETURNING id::text`,
		org.ID, cut(name, 100), typ, hostOf(url), sealed).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("import channel: %w", err)
	}
	return id, nil
}

func uuids(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if uuidRe.MatchString(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
