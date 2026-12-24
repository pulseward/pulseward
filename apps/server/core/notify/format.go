// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Channel types. "webhook" is the Generic webhook (always called that in the UI and docs).
// "email" sends through core/mail (formatEmail) instead of an HTTP request; pagerduty, ntfy and
// telegram are built in vendors.go, claude, grok and github in agents.go. "push" goes to members' devices through core/notifications.
var channelTypes = []string{"slack", "discord", "teams", "googlechat", "webhook", "alphorn", "email", "pagerduty", "ntfy", "telegram", "push", "claude", "grok", "github"}

var typeLabels = map[string]string{"slack": "Slack", "discord": "Discord", "teams": "Microsoft Teams", "googlechat": "Google Chat",
	"webhook": "Generic webhook", "alphorn": "Alphorn", "email": "Email",
	"pagerduty": "PagerDuty", "ntfy": "ntfy", "telegram": "Telegram", "push": "Push",
	"claude": "Claude Code", "grok": "Grok Build", "github": "GitHub Actions"}

func validType(t string) bool { return slices.Contains(channelTypes, t) }

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Generic webhook body (documented in AGENTS.md "Notifications"). Stable: only ever add fields.
type webhookBody struct {
	ID        string         `json:"id"` // delivery ID, the same on every retry: use it to deduplicate
	Event     string         `json:"event"`
	Severity  string         `json:"severity"`
	Title     string         `json:"title"`
	Body      string         `json:"body"`
	URL       string         `json:"url"`
	Fields    []field        `json:"fields"`
	Project   *tenant        `json:"project"` // null for org-wide subjects
	Org       tenant         `json:"org"`
	Source    string         `json:"source"` // module ID, e.g. "errors"
	Data      map[string]any `json:"data"`
	Timestamp time.Time      `json:"timestamp"`
	Text      string         `json:"text"` // all of it as plain text, for receivers that read one field
}

type field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type tenant struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// alphornBody is Alphorn's native inbound message (title, message, priority 1-5, tags), so its
// routing, filters, priority mapping and tag rules work without templates; the rest of the body is
// kept by Alphorn as the message payload, for payload filters (payload.project.slug, ...).
type alphornBody struct {
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags"`
	// Source is always "pulseward"; Module is the Pulseward module that sent it.
	Source    string         `json:"source"`
	Module    string         `json:"module"`
	ID        string         `json:"id"`
	Event     string         `json:"event"`
	Severity  string         `json:"severity"`
	URL       string         `json:"url"`
	Fields    []field        `json:"fields"`
	Project   *tenant        `json:"project"`
	Org       tenant         `json:"org"`
	Data      map[string]any `json:"data"`
	Timestamp time.Time      `json:"timestamp"`
}

// alphornPriority maps a severity onto Alphorn's 1-5 scale (Min, Low, Default, High, Urgent), like
// Alphorn's own Sentry source maps levels.
func alphornPriority(s kernel.Severity) int {
	switch s {
	case kernel.SeverityCritical:
		return 5
	case kernel.SeverityError:
		return 4
	case kernel.SeverityWarning:
		return 3
	}
	return 2
}

func severityColor(s kernel.Severity) int {
	switch s {
	case kernel.SeverityCritical, kernel.SeverityError:
		return 0xE5484D
	case kernel.SeverityWarning:
		return 0xF5A623
	case kernel.SeverityResolved:
		return 0x30A46C
	}
	return 0x8B8D98
}

// footer names where and when a notification comes from: "Pulseward · Acme · web · 2026-11-22 11:00 UTC".
func footer(m *message) string {
	parts := []string{"Pulseward", m.Org.Name}
	if m.Project != nil {
		parts = append(parts, m.Project.Slug)
	}
	if !m.Time.IsZero() {
		parts = append(parts, m.Time.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

// severityEmoji makes the state readable at a glance in chat and mail previews.
func severityEmoji(s kernel.Severity) string {
	switch s {
	case kernel.SeverityCritical:
		return "🚨"
	case kernel.SeverityError:
		return "🔴"
	case kernel.SeverityWarning:
		return "🟠"
	case kernel.SeverityResolved:
		return "🟢"
	}
	return "🔵"
}

// headline is the title people read first: "🔴 [Web] Down: API health", security findings marked
// "🔴 🛡️ [Web] ..." next to their severity. Alphorn shows it too; the Generic webhook keeps the plain
// title (and Alphorn the plain values in its payload: severity, project, tags).
func headline(m *message) string {
	h := severityEmoji(m.Severity) + " "
	if m.Source == "security" {
		h += "🛡️ "
	}
	if m.Project != nil {
		name := m.Project.Name
		if name == "" {
			name = m.Project.Slug // ponytail: modules that only know the slug send it; resolve names here when it matters
		}
		h += "[" + name + "] "
	}
	return h + m.Title
}

func fields(m *message) []field {
	out := []field{}
	for _, f := range m.Fields {
		if f[1] != "" {
			out = append(out, field{f[0], f[1]})
		}
	}
	return out
}

func project(m *message) *tenant {
	if m.Project == nil {
		return nil
	}
	return &tenant{m.Project.Slug, m.Project.Name}
}

// format renders m as the request body for a channel type. id is the delivery ID.
var (
	// escapeAngle escapes &, < and > for Slack mrkdwn and Google Chat text.
	escapeAngle = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	// escapeMarkdown escapes markdown for Teams TextBlocks.
	escapeMarkdown = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "*", `\*`, "_", `\_`,
		"`", "\\`", "#", `\#`, "<", "&lt;", ">", "&gt;").Replace
	// escapeDiscord escapes markdown for Discord embeds, which decode no HTML entities.
	escapeDiscord = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "*", `\*`, "_", `\_`,
		"`", "\\`", "#", `\#`, "<", `\<`, ">", `\>`, "~", `\~`, "|", `\|`).Replace
)

func format(typ string, m *message, id string) ([]byte, error) {
	fs := fields(m)
	var v any
	switch typ {
	case "webhook":
		v = webhookBody{ID: id, Event: m.Event, Severity: string(m.Severity), Title: m.Title, Body: m.Body, URL: m.URL, Fields: fs,
			Project: project(m), Org: tenant{m.Org.Slug, m.Org.Name}, Source: m.Source, Data: m.Data, Timestamp: m.Time, Text: plainText(m)}
	case "alphorn":
		lines := []string{}
		if m.Body != "" {
			lines = append(lines, m.Body)
		}
		for _, f := range fs {
			lines = append(lines, f.Name+": "+f.Value)
		}
		if m.URL != "" {
			lines = append(lines, m.URL)
		}
		tags := []string{"pulseward", "source:" + m.Source, "event:" + m.Event, "severity:" + string(m.Severity)}
		if m.Project != nil {
			tags = append(tags, "project:"+m.Project.Slug)
		}
		v = alphornBody{Title: headline(m), Message: strings.Join(lines, "\n"), Priority: alphornPriority(m.Severity), Tags: tags,
			Source: "pulseward", Module: m.Source, ID: id, Event: m.Event, Severity: string(m.Severity), URL: m.URL, Fields: fs,
			Project: project(m), Org: tenant{m.Org.Slug, m.Org.Name}, Data: m.Data, Timestamp: m.Time}
	case "slack":
		// mrkdwn: escape &, < and > so notification text cannot add links or mentions (<!channel>).
		title := "*" + escapeAngle(headline(m)) + "*"
		if m.URL != "" {
			title = "*<" + m.URL + "|" + escapeAngle(headline(m)) + ">*"
		}
		text := title
		if m.Body != "" {
			text += "\n" + escapeAngle(m.Body)
		}
		blocks := []any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": cut(text, 3000)}}}
		if len(fs) > 0 {
			var sf []any
			for _, f := range fs[:min(len(fs), 10)] {
				sf = append(sf, map[string]any{"type": "mrkdwn", "text": cut("*"+escapeAngle(f.Name)+"*\n"+escapeAngle(f.Value), 2000)})
			}
			blocks = append(blocks, map[string]any{"type": "section", "fields": sf})
		}
		blocks = append(blocks, map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": escapeAngle(footer(m))}}})
		v = map[string]any{"text": escapeAngle(headline(m)), "blocks": blocks}
	case "discord":
		// Titles, descriptions and fields render markdown, masked links too: escape it, like for Teams
		// (titles, shown in push previews, only where a link would start).
		var df []any
		for _, f := range fs[:min(len(fs), 25)] {
			df = append(df, map[string]any{"name": cut(escapeDiscord(f.Name), 256), "value": cut(escapeDiscord(f.Value), 1024), "inline": true})
		}
		embed := map[string]any{"title": cut(strings.ReplaceAll(headline(m), "](", `]\(`), 256), "description": cut(escapeDiscord(m.Body), 4096), "color": severityColor(m.Severity),
			"fields": df, "footer": map[string]any{"text": cut(footer(m), 2048)}, "timestamp": m.Time.UTC().Format(time.RFC3339)}
		if m.URL != "" {
			embed["url"] = m.URL
		}
		v = map[string]any{"embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "teams":
		// An Adaptive Card in a message, the format of Teams Workflows ("Post to a channel when a
		// webhook request is received"); the retired Office 365 connectors took MessageCards.
		// TextBlocks render markdown: escape it so notification text cannot add links or formatting.
		var facts []any
		for _, f := range fs {
			facts = append(facts, map[string]any{"title": escapeMarkdown(f.Name), "value": escapeMarkdown(f.Value)})
		}
		body := []any{map[string]any{"type": "TextBlock", "text": escapeMarkdown(headline(m)), "weight": "Bolder", "size": "Medium", "wrap": true}}
		if m.Body != "" {
			body = append(body, map[string]any{"type": "TextBlock", "text": escapeMarkdown(m.Body), "wrap": true})
		}
		if len(facts) > 0 {
			body = append(body, map[string]any{"type": "FactSet", "facts": facts})
		}
		body = append(body, map[string]any{"type": "TextBlock", "text": escapeMarkdown(footer(m)), "isSubtle": true, "size": "Small", "wrap": true})
		card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4", "body": body}
		if m.URL != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in Pulseward", "url": m.URL}}
		}
		v = map[string]any{"type": "message", "attachments": []any{
			map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card},
		}}
	case "googlechat":
		// Google Chat incoming webhook: text with *bold* and <url|label> links; escape <, > and & so
		// notification text cannot add links or mentions (<users/all>).
		lines := []string{"*" + escapeAngle(headline(m)) + "*"}
		if m.URL != "" {
			lines[0] = "<" + m.URL + "|" + escapeAngle(headline(m)) + ">"
		}
		if m.Body != "" {
			lines = append(lines, escapeAngle(m.Body))
		}
		var facts []string
		for _, f := range fs {
			facts = append(facts, escapeAngle(f.Name)+": "+escapeAngle(f.Value))
		}
		if len(facts) > 0 {
			lines = append(lines, strings.Join(facts, " · "))
		}
		lines = append(lines, escapeAngle(footer(m)))
		v = map[string]any{"text": cut(strings.Join(lines, "\n"), 4000)}
	default:
		return nil, fmt.Errorf("unknown channel type %q", typ)
	}
	return json.Marshal(v)
}

// signature is the Generic webhook's X-Pulseward-Signature header value: "t=<unix seconds>,v1=<hex
// HMAC-SHA256 of "<t>.<body>" keyed with the channel's signing secret>". Receivers recompute it
// over the raw body, compare in constant time and reject old timestamps (replays).
func signature(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(ts + "."))
	h.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(h.Sum(nil))
}

// formatEmail renders m as an email to the channel's recipients: the subject is the headline, the text and a simple HTML version carry the body, the fields and the dashboard link.
func formatEmail(m *message, to []string) kernel.Mail {
	link := ""
	if strings.HasPrefix(m.URL, "https://") || strings.HasPrefix(m.URL, "http://") {
		link = m.URL
	}
	fs := fields(m)

	var t strings.Builder
	t.WriteString(headline(m) + "\n")
	if m.Body != "" {
		t.WriteString("\n" + m.Body + "\n")
	}
	if len(fs) > 0 {
		t.WriteString("\n")
		for _, f := range fs {
			t.WriteString(f.Name + ": " + f.Value + "\n")
		}
	}
	if link != "" {
		t.WriteString("\nOpen in Pulseward: " + link + "\n")
	}
	t.WriteString("\n-- \n" + footer(m) + "\n")

	esc := func(s string) string { return strings.ReplaceAll(html.EscapeString(s), "\n", "<br>") }
	var h strings.Builder
	h.WriteString(`<!doctype html><html><body style="margin:0;padding:24px;font-family:-apple-system,'Segoe UI',Helvetica,Arial,sans-serif;font-size:14px;line-height:1.5;color:#1c2024">` + "\n")
	h.WriteString(`<h1 style="margin:0 0 8px;font-size:18px">` + esc(headline(m)) + "</h1>\n")
	if m.Body != "" {
		h.WriteString(`<p style="margin:0 0 16px">` + esc(m.Body) + "</p>\n")
	}
	if len(fs) > 0 {
		h.WriteString(`<table style="margin:0 0 16px;border-collapse:collapse">` + "\n")
		for _, f := range fs {
			h.WriteString(`<tr><td style="padding:2px 16px 2px 0;color:#60646c">` + esc(f.Name) + `</td><td style="padding:2px 0">` + esc(f.Value) + "</td></tr>\n")
		}
		h.WriteString("</table>\n")
	}
	if link != "" {
		h.WriteString(`<p style="margin:0 0 16px"><a href="` + html.EscapeString(link) + `" style="color:#0b68cb">Open in Pulseward</a></p>` + "\n")
	}
	h.WriteString(`<p style="margin:0;font-size:12px;color:#8b8d98">` + esc(footer(m)) + "</p>\n</body></html>\n")
	return kernel.Mail{To: to, Subject: headline(m), Text: t.String(), HTML: h.String(), Tag: "notify." + m.Source}
}
