// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// registerAPI mounts the channel API under /api/v1/orgs/{org}/notify (web: core/settings/
// notifications.tsx; product alert pages read the plain list). URLs and secrets are write-only.
//
//	GET    /notify/channels                -> {channels: [{id, name, type, enabled}]}  notify.channels.view (viewer: for alert rule pickers)
//	GET    /notify/channels/details        -> {channels: Channel[], mailEnabled} (+ host, hasSecret, recipients, stats)  manage
//	POST   /notify/channels  Input         -> 201 {channel}               manage, audit notify.channel.created
//	PUT    /notify/channels/{id} Input     -> {channel}                   manage, audit notify.channel.updated
//	DELETE /notify/channels/{id}           -> 204                         manage, audit notify.channel.deleted
//	POST   /notify/channels/{id}/test      -> {ok, error?, deliveryId}    manage, audit notify.channel.tested
//	GET    /notify/deliveries?channel=&status=&source=  -> {deliveries} (newest 100) manage
//	/notify/silences...                                  silences.go
//
// Input is {name, type, enabled?, url?, secret?, recipients?}: url is required on create and kept when
// empty on update; secret (Generic webhook signing secret, Alphorn API key) is kept when absent,
// removed when "", and must be sent again (or cleared) when the URL changes. Email channels take
// recipients (1-20 addresses, kept when absent on update) instead of url, and only while SMTP is
// configured; recipients are personal data: only in the manage routes, counted in audit meta.
// PagerDuty takes region (us|eu) and no url, its routing key as required secret; Telegram takes the
// bot token as required secret, chatId and an optional topicId (forum topic, 0 = none); ntfy's url
// is the topic URL (https://ntfy.sh/<topic>) with an optional access token as secret. Push takes
// members (1-20 user IDs of the org, kept when absent on update) and no url. A Generic webhook takes
// headers ({name: value}, at most 10, values write-only, kept when absent on update, {} removes them;
// sent again when the URL changes). claude, grok and github take their trigger's url and a required
// token as secret (agents.go). Changing the
// type needs the secret again: to a type with an optional secret, an update without secret while one
// is stored answers 422 on secret (send it again or "" to clear it).
func (m *Module) registerAPI(r *kernel.Router) {
	const view, manage = "notify.channels.view", "notify.channels.manage"
	r.Org("GET", "/notify/channels", view, m.listChannelNames)
	r.Org("GET", "/notify/channels/details", manage, m.listChannels)
	r.Org("POST", "/notify/channels", manage, m.saveChannel)
	r.Org("PUT", "/notify/channels/{id}", manage, m.saveChannel)
	r.Org("DELETE", "/notify/channels/{id}", manage, m.deleteChannel)
	r.Org("POST", "/notify/channels/{id}/test", manage, m.testChannel)
	r.Org("GET", "/notify/deliveries", manage, m.listDeliveries)
	const silences = "notify.silences.manage"
	r.Org("GET", "/notify/silences", view, m.listSilences)
	r.Org("POST", "/notify/silences", silences, m.createSilence)
	r.Org("POST", "/notify/silences/{id}/end", silences, m.endSilence)
	r.Org("DELETE", "/notify/silences/{id}", silences, m.deleteSilence)
}

// listChannelNames is what alert rule editors of every module need: names and types, nothing about
// where a channel points.
func (m *Module) listChannelNames(w http.ResponseWriter, r *http.Request) error {
	type name struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Type    string `json:"type"`
		Enabled bool   `json:"enabled"`
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, name, type, enabled FROM notify.channels WHERE org_id = $1 ORDER BY lower(name), id`,
		kernel.OrgFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[name])
	if err != nil {
		return fmt.Errorf("list channels: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"channels": list})
	return nil
}

type stats struct {
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Pending int `json:"pending"`
}

type channelJSON struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Enabled   bool   `json:"enabled"`
	Host      string `json:"host"`
	HasSecret bool   `json:"hasSecret"`
	// Recipients of an Email channel (personal data: manage routes only).
	Recipients []string  `json:"recipients,omitempty"`
	Members    []string  `json:"members,omitempty"` // Push: user IDs (manage routes only)
	ChatID     string    `json:"chatId,omitempty"`  // Telegram (manage routes only)
	TopicID    int64     `json:"topicId,omitempty"` // Telegram forum topic (manage routes only)
	Region     string    `json:"region,omitempty"`  // PagerDuty: "us" or "eu"
	Headers    []string  `json:"headers,omitempty"` // Generic webhook: names only, values are write-only (manage routes only)
	CreatedBy  *string   `json:"createdBy"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	Stats      stats     `json:"stats"` // deliveries of the last 7 days
	sealed     string
}

const channelCols = `c.id::text, c.name, c.type, c.enabled, c.host, c.has_secret, c.created_by::text, c.created_at, c.updated_at,
	(SELECT count(*) FROM notify.deliveries d WHERE d.channel_id = c.id AND d.status = 'sent'),
	(SELECT count(*) FROM notify.deliveries d WHERE d.channel_id = c.id AND d.status = 'failed'),
	(SELECT count(*) FROM notify.deliveries d WHERE d.channel_id = c.id AND d.status = 'pending'), c.secret`

func scanChannel(row pgx.CollectableRow) (channelJSON, error) {
	var c channelJSON
	err := row.Scan(&c.ID, &c.Name, &c.Type, &c.Enabled, &c.Host, &c.HasSecret, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt,
		&c.Stats.Sent, &c.Stats.Failed, &c.Stats.Pending, &c.sealed)
	return c, err
}

var errNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Notification channel not found.")

func (m *Module) loadChannel(ctx context.Context, id string) (channelJSON, error) {
	if !uuidRe.MatchString(id) {
		return channelJSON{}, errNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+channelCols+` FROM notify.channels c WHERE c.org_id = $1 AND c.id = $2`, kernel.OrgFrom(ctx).ID, id)
	c, err := pgx.CollectExactlyOneRow(rows, scanChannel)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errNotFound
	}
	if err != nil {
		return c, fmt.Errorf("load channel: %w", err)
	}
	m.addDetails(&c)
	return c, nil
}

// addDetails fills an Email channel's recipients, a Push channel's members and a Telegram channel's chat and topic from the
// sealed settings, and the region of PagerDuty channels.
func (m *Module) addDetails(c *channelJSON) {
	c.Region = regionOf(c.Type, c.Host)
	if c.Type != "email" && c.Type != "telegram" && c.Type != "push" && c.Type != "webhook" {
		return
	}
	if sec, err := m.open(c.sealed); err == nil {
		c.Headers = slices.Sorted(maps.Keys(sec.Headers))
		c.Recipients, c.Members, c.ChatID, c.TopicID = sec.Recipients, sec.Members, sec.ChatID, sec.TopicID
	}
}

func (m *Module) listChannels(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+channelCols+` FROM notify.channels c WHERE c.org_id = $1 ORDER BY lower(c.name), c.id`,
		kernel.OrgFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, scanChannel)
	if err != nil {
		return fmt.Errorf("list channels: %w", err)
	}
	for i := range list {
		m.addDetails(&list[i])
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"channels": list, "mailEnabled": m.mailEnabled()})
	return nil
}

type channelInput struct {
	Name       string    `json:"name"`
	Type       string    `json:"type"`
	Enabled    *bool     `json:"enabled"`
	URL        string    `json:"url"`
	Secret     *string   `json:"secret"`
	Recipients *[]string `json:"recipients"`
	Members    *[]string `json:"members"` // Push: user IDs
	Region     string    `json:"region"`  // PagerDuty: "us" (default) or "eu"; kept when absent on update
	ChatID     *string   `json:"chatId"`  // Telegram
	TopicID    *int64    `json:"topicId"` // Telegram: 0 = none; kept when absent on update
	// Generic webhook: request headers; kept when absent on update, {} removes them.
	Headers *map[string]string `json:"headers"`
}

const maxRecipients = 20

const maxHeaders = 10

var (
	headerNameRe  = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)
	headerValueRe = regexp.MustCompile(`^[ -~]+$`)
	// Set by Pulseward or the HTTP client.
	reservedHeaders = []string{"Host", "Content-Type", "Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer", "User-Agent"}
)

// cleanHeaders canonicalizes the names of a Generic webhook's headers and returns a validation
// message, or "". Messages name a header, never its value.
func cleanHeaders(in map[string]string) (map[string]string, string) {
	if len(in) > maxHeaders {
		return nil, fmt.Sprintf("at most %d headers", maxHeaders)
	}
	out := map[string]string{}
	for name, value := range in {
		if !headerNameRe.MatchString(name) {
			return nil, "names may only contain letters, digits and -"
		}
		name, value = http.CanonicalHeaderKey(name), strings.TrimSpace(value)
		if _, dup := out[name]; dup {
			return nil, name + " is given twice"
		}
		if slices.Contains(reservedHeaders, name) || strings.HasPrefix(name, "X-Pulseward-") {
			return nil, name + " is set by Pulseward"
		}
		if len(value) > 4000 || !headerValueRe.MatchString(value) {
			return nil, "the value of " + name + " must be 1 to 4000 printable ASCII characters"
		}
		out[name] = value
	}
	return out, ""
}

// meta is the audit meta of a channel: never the URL, the secret or recipient addresses.
func meta(c *channelJSON) map[string]any {
	am := map[string]any{"name": c.Name, "type": c.Type, "host": c.Host, "enabled": c.Enabled, "hasSecret": c.HasSecret}
	if c.Type == "email" {
		am["recipients"] = len(c.Recipients)
	}
	if c.Type == "push" {
		am["members"] = len(c.Members)
	}
	if len(c.Headers) > 0 {
		am["headers"] = c.Headers // names only
	}
	return am
}

// cleanRecipients trims and dedupes addresses (case-insensitively) and returns a validation
// message, or "".
func cleanRecipients(list []string) ([]string, string) {
	out := []string{}
	seen := map[string]bool{}
	for _, a := range list {
		a = strings.TrimSpace(a)
		if a == "" || seen[strings.ToLower(a)] {
			continue
		}
		if p, err := mail.ParseAddress(a); err != nil || p.Address != a || len(a) > 254 {
			return nil, fmt.Sprintf("%q is not a valid email address", cut(a, 60))
		}
		seen[strings.ToLower(a)] = true
		out = append(out, a)
	}
	switch {
	case len(out) == 0:
		return nil, "add at least one address"
	case len(out) > maxRecipients:
		return nil, fmt.Sprintf("at most %d addresses", maxRecipients)
	}
	return out, ""
}

// checkMembers dedupes a Push channel's user IDs and returns a validation message, or "". Someone in
// keep may have left the org since: saving again must not fail on them (they get nothing anyway).
func (m *Module) checkMembers(ctx context.Context, org kernel.Org, ids, keep []string) ([]string, string, error) {
	if m.orgs == nil {
		return nil, "are not available", nil
	}
	members, err := m.orgs.MembersSince(ctx, org.ID)
	if err != nil {
		return nil, "", fmt.Errorf("check members: %w", err)
	}
	out := []string{}
	for _, id := range ids {
		if _, ok := members[id]; !ok && !slices.Contains(keep, id) {
			return nil, "must be members of the organization", nil
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	switch {
	case len(out) == 0:
		return nil, "pick at least one member", nil
	case len(out) > maxRecipients:
		return nil, fmt.Sprintf("at most %d members", maxRecipients), nil
	}
	return out, "", nil
}

// saveChannel creates a channel (POST) or replaces channel {id} (PUT).
func (m *Module) saveChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var cur channelJSON
	if id := r.PathValue("id"); id != "" {
		var err error
		if cur, err = m.loadChannel(ctx, id); err != nil {
			return err
		}
	}
	var in channelInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		bad["name"] = "is required"
	} else if utf8.RuneCountInString(in.Name) > 100 {
		bad["name"] = "must be at most 100 characters"
	}
	email, push := in.Type == "email", in.Type == "push"
	if !validType(in.Type) {
		bad["type"] = "must be slack, discord, teams, googlechat, webhook (Generic webhook), alphorn, email, pagerduty, ntfy, telegram, push, claude (Claude Code), grok (Grok Build) or github (GitHub Actions)"
	} else if email && !m.mailEnabled() && cur.Type != "email" {
		bad["type"] = "email needs an SMTP server: set PULSEWARD_SMTP_HOST (see .env.example)"
	}
	in.URL = strings.TrimSpace(in.URL)
	vendor := vendorType(in.Type)
	var recipients, members []string
	switch {
	case (email || push || vendor) && in.URL != "":
		bad["url"] = "is not used by " + typeLabels[in.Type] + " channels"
	case vendor:
		// The vendor's API at a fixed host; PagerDuty's region picks it (kept when absent on update).
		if in.Region == "" && cur.Type == in.Type {
			in.Region = cur.Region
		}
		if in.Region != "" && (in.Type != "pagerduty" || in.Region != "us" && in.Region != "eu") {
			bad["region"] = "must be us or eu (PagerDuty only)"
		}
		in.URL = vendorURL(in.Type, in.Region)
	case email && in.Recipients == nil && cur.Type != "email":
		bad["recipients"] = "add at least one address"
	case email && in.Recipients != nil:
		var msg string
		if recipients, msg = cleanRecipients(*in.Recipients); msg != "" {
			bad["recipients"] = msg
		}
	case push && in.Members == nil && cur.Type != "push":
		bad["members"] = "pick at least one member"
	case push && in.Members != nil:
		list, msg, err := m.checkMembers(ctx, kernel.OrgFrom(ctx), *in.Members, cur.Members)
		if err != nil {
			return err
		}
		if members = list; msg != "" {
			bad["members"] = msg
		}
	case email, push:
	case in.URL == "" && (cur.ID == "" || cur.Type == "email" || cur.Type == "push" || vendorType(cur.Type) || urlKind(cur.Type) != urlKind(in.Type)):
		// A webhook URL is no ntfy topic or agent trigger and the other way round; vendor and email channels had none.
		bad["url"] = "is required"
	case len(in.URL) > 2048:
		bad["url"] = "is too long"
	case in.URL != "":
		if err := safehttp.CheckURL(in.URL); err != nil {
			bad["url"] = err.Error()
		} else if in.Type == "ntfy" {
			if _, _, msg := ntfyTopic(in.URL); msg != "" {
				bad["url"] = msg
			}
		} else if _, msg := agentURL(in.Type, in.URL); msg != "" {
			bad["url"] = msg
		}
	}
	if in.Type == "telegram" {
		switch {
		case in.ChatID != nil && !telegramChatRe.MatchString(strings.TrimSpace(*in.ChatID)):
			bad["chatId"] = "must be a numeric chat ID (like -1001234567890) or a public channel's @username"
		case in.ChatID == nil && cur.Type != "telegram":
			bad["chatId"] = "is required"
		}
		if in.TopicID != nil && (*in.TopicID < 0 || *in.TopicID > maxTopicID) {
			bad["topicId"] = "must be the ID of a forum topic (a positive number), or 0 for none"
		}
	}
	var headers map[string]string
	if in.Headers != nil {
		var msg string
		if headers, msg = cleanHeaders(*in.Headers); msg != "" {
			bad["headers"] = msg
		} else if in.Type != "webhook" && len(headers) > 0 {
			bad["headers"] = "are only used by Generic webhook channels"
		}
	}
	// A secret belongs to its type: switching types needs it again.
	keepSecret := in.Secret == nil && cur.Type == in.Type && cur.HasSecret
	if in.Secret != nil {
		*in.Secret = strings.TrimSpace(*in.Secret)
		if agentType(in.Type) { // Grok Build copies the whole header line
			*in.Secret = bearerRe.ReplaceAllString(*in.Secret, "")
		}
		switch {
		case *in.Secret != "" && !usesSecret(in.Type):
			bad["secret"] = "is not used by " + typeLabels[in.Type] + " channels"
		case len(*in.Secret) > 500:
			bad["secret"] = "must be at most 500 characters"
		case in.Type == "webhook" && *in.Secret != "" && len(*in.Secret) < 16:
			bad["secret"] = "must be at least 16 characters"
		case *in.Secret != "":
			if msg := checkSecret(in.Type, *in.Secret); msg != "" {
				bad["secret"] = msg
			}
		}
	}
	// Switching to another type that takes an optional secret: never drop the stored one silently.
	if cur.ID != "" && cur.Type != in.Type && cur.HasSecret && in.Secret == nil && usesSecret(in.Type) && !vendorType(in.Type) {
		bad["secret"] = "enter the secret again (or clear it): the type changed"
	}
	if (vendorType(in.Type) || agentType(in.Type)) && !keepSecret && (in.Secret == nil || *in.Secret == "") && bad["secret"] == "" {
		bad["secret"] = "is required"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}

	var sec secrets
	if cur.ID != "" {
		var err error
		if sec, err = m.open(cur.sealed); err != nil && email && recipients == nil {
			return kernel.Invalid(map[string]string{"recipients": "cannot read the saved settings (was PULSEWARD_SECRET_KEY changed?): enter the addresses again"})
		} else if err != nil && push && members == nil {
			return kernel.Invalid(map[string]string{"members": "cannot read the saved settings (was PULSEWARD_SECRET_KEY changed?): pick the members again"})
		} else if err != nil && !email && !push && (in.URL == "" || in.Secret == nil && cur.HasSecret || in.Type == "telegram" && in.ChatID == nil) {
			return kernel.Invalid(map[string]string{"url": "cannot read the saved settings (was PULSEWARD_SECRET_KEY changed?): enter the URL and secret again"})
		}
	}
	// A secret proves deliveries to the destination it was set for: moving the channel to another
	// URL must not carry it along (it would sign or authenticate requests to whoever runs the new one).
	// Vendor types keep their key on a region change: it stays with the same vendor.
	urlChanged := cur.ID != "" && !email && in.URL != "" && in.URL != sec.URL
	if urlChanged && keepSecret && !vendor {
		return kernel.Invalid(map[string]string{"secret": "enter the secret again (or clear it): the URL changed"})
	}
	// Header values are credentials of the old destination too.
	if urlChanged && in.Type == "webhook" && in.Headers == nil && len(sec.Headers) > 0 {
		return kernel.Invalid(map[string]string{"headers": "enter the headers again (or remove them): the URL changed"})
	}
	if in.Type != "webhook" {
		sec.Headers = nil
	} else if in.Headers != nil {
		sec.Headers = headers
	}
	if in.URL != "" {
		sec.URL = in.URL
	}
	if in.Secret != nil {
		sec.Secret = *in.Secret
	} else if !keepSecret {
		sec.Secret = ""
	}
	if in.Type == "telegram" {
		if in.ChatID != nil {
			sec.ChatID = strings.TrimSpace(*in.ChatID)
		}
		if in.TopicID != nil {
			sec.TopicID = *in.TopicID
		}
	} else {
		sec.ChatID, sec.TopicID = "", 0
	}
	if email || push {
		sec.URL = ""
	}
	if !email {
		sec.Recipients = nil
	} else if recipients != nil {
		sec.Recipients = recipients
	}
	if !push {
		sec.Members = nil
	} else if members != nil {
		sec.Members = members
	}
	sealed, err := m.seal(sec)
	if err != nil {
		return kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to store notification channels.")
	}
	enabled := in.Enabled == nil || *in.Enabled
	org := kernel.OrgFrom(ctx)
	var id string
	action, status := "notify.channel.created", http.StatusCreated
	if cur.ID == "" {
		pr, _ := kernel.PrincipalFrom(ctx)
		err = m.deps.Pool.QueryRow(ctx, `INSERT INTO notify.channels (org_id, name, type, host, has_secret, secret, enabled, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, '')::uuid) RETURNING id::text`,
			org.ID, in.Name, in.Type, hostOf(sec.URL), sec.Secret != "", sealed, enabled, pr.UserID).Scan(&id)
	} else {
		action, status = "notify.channel.updated", http.StatusOK
		// Disabling gives up what is still waiting, so enabling it again sends no old alerts.
		err = m.deps.Pool.QueryRow(ctx, `WITH given_up AS (
				UPDATE notify.deliveries SET status = 'failed', last_error = 'the channel was disabled'
				WHERE channel_id = $2 AND org_id = $1 AND status = 'pending' AND NOT $8::boolean)
			UPDATE notify.channels SET name = $3, type = $4, host = $5, has_secret = $6, secret = $7,
			enabled = $8, updated_at = now() WHERE org_id = $1 AND id = $2 RETURNING id::text`,
			org.ID, cur.ID, in.Name, in.Type, hostOf(sec.URL), sec.Secret != "", sealed, enabled).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound // deleted meanwhile
	}
	if err != nil {
		return fmt.Errorf("save channel: %w", err)
	}
	c, err := m.loadChannel(ctx, id)
	if err != nil {
		return err
	}
	am := meta(&c)
	if email && cur.Type == "email" && recipients != nil && !slices.Equal(recipients, cur.Recipients) {
		am["recipientsChanged"] = true
	}
	if push && cur.Type == "push" && members != nil && !slices.Equal(members, cur.Members) {
		am["membersChanged"] = true
	}
	if urlChanged {
		am["urlChanged"], am["previousHost"] = true, cur.Host
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: org.ID, TargetType: "notification_channel", TargetID: id, Meta: am})
	kernel.WriteJSON(w, status, map[string]any{"channel": c})
	return nil
}

func (m *Module) deleteChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, err := m.loadChannel(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	org := kernel.OrgFrom(ctx)
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM notify.channels WHERE org_id = $1 AND id = $2`, org.ID, c.ID)
	if err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "notify.channel.deleted", OrgID: org.ID, TargetType: "notification_channel", TargetID: c.ID, Meta: meta(&c)})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// testsPerHour bounds channel tests per channel and per user.
const testsPerHour = 10

var errTestLimited = kernel.Errorf(http.StatusTooManyRequests, "rate_limited",
	"Too many test notifications: at most 10 per hour per channel and per person. Try again later.")

// testChannel sends a sample notification right away and records the delivery.
func (m *Module) testChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, err := m.loadChannel(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	// Tests send to whatever the channel points at (email addresses, webhooks): bounded per channel
	// and per user, so the button cannot be used to relay spam.
	p, _ := kernel.PrincipalFrom(ctx)
	if !m.tests.Allow("channel:"+c.ID, testsPerHour, time.Hour) || !m.tests.Allow("user:"+p.UserID, testsPerHour, time.Hour) {
		return errTestLimited
	}
	org := kernel.OrgFrom(ctx)
	msg := message{Org: org, Time: time.Now().UTC(), Notification: kernel.Notification{
		Source: "notify", Event: "test", Severity: kernel.SeverityInfo, Title: "Test notification from Pulseward",
		Body: "This is what notifications to " + c.Name + " look like.", Fields: [][2]string{{"Channel", c.Name}, {"Type", typeLabels[c.Type]}},
		Data: map[string]any{"test": true},
	}}
	if m.baseURL != "" {
		msg.URL = m.baseURL + "/" + org.Slug + "/settings/notifications"
	}
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO notify.deliveries (org_id, channel_id, source, event, severity, title, url, payload, status, attempts, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'failed', 1, now()) RETURNING id::text`,
		org.ID, c.ID, msg.Source, msg.Event, string(msg.Severity), msg.Title, msg.URL, msg).Scan(&id); err != nil {
		return fmt.Errorf("record test delivery: %w", err)
	}
	sendErr := m.send(ctx, channel{ID: c.ID, Type: c.Type, Sealed: c.sealed}, &msg, id)
	res := map[string]any{"ok": sendErr == nil, "deliveryId": id}
	var partial *partialError
	switch {
	case sendErr == nil:
		_, err = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'sent', sent_at = now() WHERE id = $1`, id)
	case errors.As(sendErr, &partial): // some recipients got it
		res["error"] = errText(sendErr)
		_, err = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'sent', sent_at = now(), last_error = $2 WHERE id = $1`, id, errText(sendErr))
	default:
		res["error"] = errText(sendErr)
		_, err = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET last_error = $2 WHERE id = $1`, id, errText(sendErr))
	}
	if err != nil {
		return fmt.Errorf("record test delivery: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "notify.channel.tested", OrgID: org.ID, TargetType: "notification_channel", TargetID: c.ID,
		Meta: map[string]any{"name": c.Name, "type": c.Type, "host": c.Host, "ok": sendErr == nil}})
	kernel.WriteJSON(w, http.StatusOK, res)
	return nil
}

type deliveryJSON struct {
	ID            string     `json:"id"`
	ChannelID     string     `json:"channelId"`
	ChannelName   string     `json:"channelName"`
	ChannelType   string     `json:"channelType"`
	Source        string     `json:"source"`
	Event         string     `json:"event"`
	Severity      string     `json:"severity"`
	Title         string     `json:"title"`
	URL           string     `json:"url"` // dashboard link to the subject
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	LastError     string     `json:"lastError"`
	CreatedAt     time.Time  `json:"createdAt"`
	SentAt        *time.Time `json:"sentAt"`
	NextAttemptAt time.Time  `json:"nextAttemptAt"`
	SilenceID     *string    `json:"silenceId"`   // status silenced: the silence that held it back
	SilenceName   *string    `json:"silenceName"` // null when that silence was deleted
}

func (m *Module) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	args := []any{kernel.OrgFrom(ctx).ID}
	sql := `SELECT d.id::text, d.channel_id::text, c.name, c.type, d.source, d.event, d.severity, d.title, d.url, d.status, d.attempts,
		d.last_error, d.created_at, d.sent_at, d.next_attempt_at, d.silence_id::text, s.name
		FROM notify.deliveries d JOIN notify.channels c ON c.id = d.channel_id LEFT JOIN notify.silences s ON s.id = d.silence_id
		WHERE d.org_id = $1`
	bad := map[string]string{}
	if v := q.Get("channel"); v != "" {
		if !uuidRe.MatchString(v) {
			bad["channel"] = "is invalid"
		}
		args = append(args, v)
		sql += fmt.Sprintf(" AND d.channel_id = $%d", len(args))
	}
	if v := q.Get("status"); v != "" {
		if v != "pending" && v != "sent" && v != "failed" && v != "silenced" {
			bad["status"] = "must be pending, sent, failed or silenced"
		}
		args = append(args, v)
		sql += fmt.Sprintf(" AND d.status = $%d", len(args))
	}
	if v := q.Get("source"); v != "" {
		args = append(args, v)
		sql += fmt.Sprintf(" AND d.source = $%d", len(args))
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	rows, _ := m.deps.Pool.Query(ctx, sql+" ORDER BY d.created_at DESC, d.id DESC LIMIT 100", args...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[deliveryJSON])
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": list})
	return nil
}
