// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// On-call and push channels: PagerDuty (Events API v2), ntfy and Telegram (Bot API sendMessage).
// Unlike the webhook types, their request needs parts of the sealed settings (routing key, chat ID,
// topic), and PagerDuty resolves what it opened: a notification with severity "resolved" and a
// DedupKey resolves the incident of that key.

// vendorType: posts to the vendor's own API at a fixed host (the user enters no URL) and needs its
// secret (routing key, bot token).
func vendorType(t string) bool { return t == "pagerduty" || t == "telegram" }

// usesSecret: types with a secret (signing secret, API key, routing key, bot token, access token).
func usesSecret(t string) bool {
	return t == "webhook" || t == "alphorn" || t == "ntfy" || vendorType(t) || agentType(t)
}

// vendorURL is the API of a vendor type; PagerDuty's region ("us" or "eu") picks the host.
func vendorURL(typ, region string) string {
	switch {
	case typ == "pagerduty" && region == "eu":
		return "https://events.eu.pagerduty.com/v2/enqueue"
	case typ == "pagerduty":
		return "https://events.pagerduty.com/v2/enqueue"
	case typ == "telegram":
		return "https://api.telegram.org"
	}
	return ""
}

// regionOf names the region of a PagerDuty channel by its host.
func regionOf(typ, host string) string {
	switch {
	case typ != "pagerduty":
		return ""
	case host == "events.eu.pagerduty.com":
		return "eu"
	}
	return "us"
}

var (
	pagerDutyKeyRe = regexp.MustCompile(`^[A-Za-z0-9]{32}$`)
	// The bot token goes into the request path: nothing but its own characters may pass
	// (<bot ID>:<secret>, the secret 35 characters today).
	telegramTokenRe = regexp.MustCompile(`^[0-9]{3,20}:[A-Za-z0-9_-]{30,64}$`)
	ntfyTokenRe     = regexp.MustCompile(`^[!-~]{1,200}$`) // a header value
	// A user or group ID (groups negative, supergroups and channels -100...; at most 52 bits, so
	// 16 digits) or a public channel's or supergroup's @username (5-32 characters, 4 for some).
	telegramChatRe = regexp.MustCompile(`^(-?[1-9][0-9]{0,15}|@[A-Za-z][A-Za-z0-9_]{3,31})$`)
	ntfyTopicRe    = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
)

// maxTopicID bounds a Telegram forum topic ID (message_thread_id, a message ID).
const maxTopicID = 1<<31 - 1

// checkSecret returns a validation message for a non-empty secret of type t, or "".
func checkSecret(t, s string) string {
	switch {
	case t == "pagerduty" && !pagerDutyKeyRe.MatchString(s):
		return "must be the 32-character integration key of a PagerDuty service (Events API v2 integration)"
	case t == "telegram" && !telegramTokenRe.MatchString(s):
		return "must be a bot token from @BotFather, like 123456789:AAH…"
	case t == "ntfy" && !ntfyTokenRe.MatchString(s):
		return "must be an ntfy access token (tk_…) without spaces"
	case t == "claude" && !strings.HasPrefix(s, "sk-ant-oat"):
		return "must be the token of the task's API trigger (sk-ant-oat…), not an Anthropic API key"
	case agentType(t) && !agentTokenRe.MatchString(s):
		return "must be the token alone, without spaces"
	}
	return ""
}

// ntfyTopic splits an ntfy topic URL (https://ntfy.sh/<topic>, or a self-hosted server with a path
// prefix) into the server's publish URL and the topic, or returns a validation message.
func ntfyTopic(raw string) (publish, topic, msg string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "is not a valid URL"
	}
	path := strings.TrimSuffix(u.Path, "/")
	i := strings.LastIndex(path, "/")
	if i < 0 || !ntfyTopicRe.MatchString(path[i+1:]) || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "must be the topic URL: the server and the topic, like https://ntfy.sh/pulseward-alerts-x7f3 (topic: letters, digits, - and _, at most 64)"
	}
	u.Path = path[:i+1]
	return u.String(), path[i+1:], ""
}

// request is what send posts.
type request struct {
	url    string
	body   []byte
	header map[string]string
}

// resolves: the notification ends what an earlier one with the same DedupKey opened.
func resolves(m *message) bool { return m.Severity == kernel.SeverityResolved && m.DedupKey != "" }

// dedupKey groups a notification's alerts at the vendor: the module's DedupKey, else the delivery.
func dedupKey(m *message, id string) string {
	if m.DedupKey != "" {
		return cut(m.DedupKey, 255)
	}
	return id
}

// subject is the headline without the severity emoji, for ntfy, which shows the emoji as a tag.
func subject(m *message) string {
	_, rest, _ := strings.Cut(headline(m), " ")
	return rest
}

// lines is a notification as plain text: body, "name: value" fields and the link.
func lines(m *message) []string {
	out := []string{}
	if m.Body != "" {
		out = append(out, m.Body)
	}
	for _, f := range fields(m) {
		out = append(out, f.Name+": "+f.Value)
	}
	if link := webLink(m); link != "" {
		out = append(out, link)
	}
	return out
}

// plainText is the whole notification as text: headline, body, fields, link.
func plainText(m *message) string {
	return cutBytes(strings.Join(append([]string{headline(m)}, lines(m)...), "\n"), 20_000)
}

// webLink is the dashboard URL when it is a web link (never javascript: or the like).
func webLink(m *message) string {
	if strings.HasPrefix(m.URL, "https://") || strings.HasPrefix(m.URL, "http://") {
		return m.URL
	}
	return ""
}

// build renders the request for a channel. sec are the channel's opened settings, id the delivery ID.
func build(typ string, sec secrets, m *message, id string) (request, error) {
	switch typ {
	case "pagerduty":
		return request{url: sec.URL, body: pagerDuty(sec.Secret, m, id)}, nil
	case "ntfy":
		publish, topic, msg := ntfyTopic(sec.URL)
		if msg != "" {
			return request{}, errors.New("invalid topic URL")
		}
		rq := request{url: publish, body: ntfy(topic, m)}
		if sec.Secret != "" {
			rq.header = map[string]string{"Authorization": "Bearer " + sec.Secret}
		}
		return rq, nil
	case "telegram":
		if !telegramTokenRe.MatchString(sec.Secret) || !telegramChatRe.MatchString(sec.ChatID) {
			return request{}, errors.New("invalid bot token or chat ID")
		}
		return request{url: sec.URL + "/bot" + sec.Secret + "/sendMessage", body: telegram(sec.ChatID, sec.TopicID, m)}, nil
	}
	if agentType(typ) {
		post, msg := agentURL(typ, sec.URL)
		if msg != "" {
			return request{}, errors.New("invalid URL")
		}
		return agentRequest(typ, post, sec.Secret, m, id), nil
	}
	b, err := format(typ, m, id)
	return request{url: sec.URL, body: b, header: sec.Headers}, err
}

// pagerDuty is an Events API v2 event: trigger, or resolve for a resolving notification.
func pagerDuty(key string, m *message, id string) []byte {
	if resolves(m) {
		b, _ := json.Marshal(map[string]any{"routing_key": key, "event_action": "resolve", "dedup_key": dedupKey(m, id)})
		return b
	}
	severity := string(m.Severity) // critical, error, warning, info: PagerDuty's values
	if m.Severity == kernel.SeverityResolved {
		severity = "info" // a resolution without a key to resolve
	}
	details := map[string]any{"org": m.Org.Name, "event": m.Event}
	if m.Body != "" {
		details["body"] = m.Body
	}
	// Fields get their own key, so a field named like a fixed key (org, event, ...) overwrites nothing.
	if fs := fields(m); len(fs) > 0 {
		named := map[string]string{}
		for _, f := range fs {
			named[f.Name] = f.Value
		}
		details["fields"] = named
	}
	payload := map[string]any{"summary": cut(headline(m), 1024), "source": "Pulseward", "severity": severity,
		"timestamp": m.Time.UTC().Format("2006-01-02T15:04:05Z"), "component": m.Source, "class": m.Event, "custom_details": details}
	if m.Project != nil {
		payload["group"] = m.Project.Slug
		details["project"] = m.Project.Slug
	}
	ev := map[string]any{"routing_key": key, "event_action": "trigger", "dedup_key": dedupKey(m, id), "payload": payload, "client": "Pulseward"}
	if link := webLink(m); link != "" {
		ev["client_url"] = link
		ev["links"] = []any{map[string]any{"href": link, "text": "Open in Pulseward"}}
	}
	b, _ := json.Marshal(ev)
	return b
}

// ntfyTag is the emoji shortcode ntfy shows in front of the title (the headline's emoji).
func ntfyTag(s kernel.Severity) string {
	switch s {
	case kernel.SeverityCritical:
		return "rotating_light"
	case kernel.SeverityError:
		return "red_circle"
	case kernel.SeverityWarning:
		return "orange_circle"
	case kernel.SeverityResolved:
		return "green_circle"
	}
	return "large_blue_circle"
}

// ntfyMaxMessage is ntfy's default message size limit in bytes (larger ones become attachments,
// or are refused where attachments are off).
const ntfyMaxMessage = 4096

// ntfy is a JSON publish request to the server's root: priority 1-5 and an emoji tag from the
// severity, a click on the notification opens the dashboard.
func ntfy(topic string, m *message) []byte {
	title := subject(m)
	tags := []string{ntfyTag(m.Severity)}
	if m.Source == "security" {
		title = strings.TrimPrefix(title, "🛡️ ")
		tags = append(tags, "shield")
	}
	tags = append(tags, "pulseward", m.Source)
	msg := map[string]any{"topic": topic, "title": cut(title, 250), "message": cutBytes(strings.Join(append(lines(m), footer(m)), "\n"), ntfyMaxMessage),
		"priority": alphornPriority(m.Severity), "tags": tags}
	if link := webLink(m); link != "" {
		msg["click"] = link
	}
	b, _ := json.Marshal(msg)
	return b
}

// cutBytes shortens s to at most n bytes on a character boundary, marking the cut with "…".
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n -= len("…")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Telegram's HTML style: <, > and & are the only characters text must escape; inside an attribute
// value " too (&quot; is one of the four named entities Telegram knows).
var (
	telegramText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	telegramAttr = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

// telegramLimit is sendMessage's text limit: 4096 characters after entity parsing, i.e. of the
// visible text, which Telegram counts in UTF-16 code units (an emoji counts twice).
const telegramLimit = 4096

const telegramLinkText = "Open in Pulseward"

// utf16Len is the length of s in UTF-16 code units.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// cutUTF16 shortens s to at most n UTF-16 code units on a character boundary, marking the cut with "…".
func cutUTF16(s string, n int) string {
	if utf16Len(s) <= n {
		return s
	}
	used := 1 // "…"
	for i, r := range s {
		if used+utf16.RuneLen(r) > n {
			return s[:i] + "…"
		}
		used += utf16.RuneLen(r)
	}
	return s
}

// telegram is a sendMessage request in Telegram's HTML style: a bold headline, the body, bold field
// names, the dashboard link and an italic footer. Notification text is cut before it is escaped
// (so no tag or entity is cut in half) and escaped, so it cannot add tags or links. The visible text
// stays within telegramLimit: fields go from the end while there is no room left for the body, the
// body takes the rest. topicID 0 posts to the chat itself, else to that forum topic.
func telegram(chatID string, topicID int64, m *message) []byte {
	title, foot, link := cut(headline(m), 300), footer(m), webLink(m)
	var fs []field
	for _, f := range fields(m) {
		fs = append(fs, field{cut(f.Name, 50), cut(f.Value, 200)})
	}
	// Visible length without the body: title and footer on their lines, "name: value" lines, the link.
	size := func() int {
		n := utf16Len(title) + 1 + utf16Len(foot)
		for _, f := range fs {
			n += utf16Len(f.Name) + 2 + utf16Len(f.Value) + 1
		}
		if link != "" {
			n += len(telegramLinkText) + 1
		}
		return n
	}
	for len(fs) > 0 && size() > telegramLimit-500 {
		fs = fs[:len(fs)-1]
	}
	parts := []string{"<b>" + telegramText.Replace(title) + "</b>"}
	if m.Body != "" {
		parts = append(parts, telegramText.Replace(cutUTF16(m.Body, telegramLimit-size()-1)))
	}
	for _, f := range fs {
		parts = append(parts, "<b>"+telegramText.Replace(f.Name)+":</b> "+telegramText.Replace(f.Value))
	}
	if link != "" {
		parts = append(parts, `<a href="`+telegramAttr.Replace(link)+`">`+telegramLinkText+"</a>")
	}
	parts = append(parts, "<i>"+telegramText.Replace(foot)+"</i>")
	req := map[string]any{"chat_id": telegramChat(chatID), "text": strings.Join(parts, "\n"), "parse_mode": "HTML",
		"link_preview_options": map[string]any{"is_disabled": true}}
	if topicID > 0 {
		req["message_thread_id"] = topicID
	}
	b, _ := json.Marshal(req)
	return b
}

// telegramChat is chat_id as Telegram documents it: an integer, or a string for an @username.
func telegramChat(id string) any {
	if strings.HasPrefix(id, "@") {
		return id
	}
	return json.Number(id)
}

// telegramError maps a refused sendMessage onto a fixed hint. Telegram's description can echo the
// chat, so it is matched, never shown. 429 waits for the retry_after Telegram names.
func telegramError(code int, body []byte) error {
	var r struct {
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int   `json:"retry_after"`
			MigrateTo  int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(body, &r)
	d := strings.ToLower(r.Description)
	refused := func(hint string) error { return fmt.Errorf("%w: HTTP %d (%s)", errPermanent, code, hint) }
	switch {
	case code == http.StatusTooManyRequests:
		return &retryLater{msg: "HTTP 429 (Telegram rate limit: retried later)", after: time.Duration(r.Parameters.RetryAfter) * time.Second}
	case code/100 == 5:
		return fmt.Errorf("HTTP %d", code)
	case code == http.StatusUnauthorized || code == http.StatusNotFound:
		return refused("check the bot token")
	case r.Parameters.MigrateTo != 0:
		return refused("the group became a supergroup: enter its new chat ID, which starts with -100")
	case code == http.StatusForbidden:
		return refused("the bot was blocked, removed from the chat or may not post there")
	case strings.Contains(d, "thread not found"):
		return refused("check the topic ID")
	case strings.Contains(d, "chat not found"):
		return refused("check the chat ID and that the bot is a member of the chat")
	}
	return refused("Telegram refused the message")
}

// statusHint explains a refused request of PagerDuty or ntfy, whose response bodies are not kept;
// 400 and 422 mean the request (key, topic) is wrong, which a retry cannot fix.
func statusHint(typ string, code int) (hint string, permanent bool) {
	bad := code == http.StatusBadRequest || code == http.StatusUnprocessableEntity
	if agentType(typ) {
		return agentHint(typ, code)
	}
	switch typ {
	case "pagerduty":
		if bad {
			return " (check the integration key and the region)", true
		}
	case "ntfy":
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return " (check the access token and its permission to publish to the topic)", true
		}
		if bad {
			return "", true
		}
	}
	return "", false
}
