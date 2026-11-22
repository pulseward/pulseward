// Package notify formats and sends webhook notifications (Slack, Discord, Microsoft Teams, Google
// Chat, generic JSON) and seals webhook URLs at rest. Modules keep their own outbox and retries;
// this package only knows one message and one target. Requests go through the caller's client,
// which must be a safehttp client.
//
// Webhook URLs often embed a secret: they are sealed with AES-GCM under a key derived from
// PULSEWARD_SECRET_KEY and a per-module purpose, and errors returned here never contain them.
package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
)

// Types are the supported target types.
var Types = []string{"slack", "discord", "teams", "googlechat", "generic"}

// Message is one notification. Text fields are untrusted (they may come from events or checks);
// Format escapes them per target.
type Message struct {
	Head  string      `json:"head"`  // context line, e.g. "Monitor down in web"
	Title string      `json:"title"` // the subject, e.g. "API health"
	Text  string      `json:"text,omitempty"`
	URL   string      `json:"url,omitempty"` // dashboard link; "" without PULSEWARD_BASE_URL
	Facts [][2]string `json:"facts,omitempty"`
	Tone  string      `json:"tone"` // danger | warn | ok | info: the colour where the target has one
	Time  time.Time   `json:"time"`
	// Generic is the body sent to "generic" targets (the module's own JSON contract).
	Generic json.RawMessage `json:"generic"`
}

// Format renders m as the request body for a target type.
func Format(typ string, m Message) ([]byte, error) {
	var v any
	switch typ {
	case "generic":
		return m.Generic, nil
	case "slack":
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		link := "*" + esc(m.Title) + "*"
		if m.URL != "" {
			link = "*<" + m.URL + "|" + esc(m.Title) + ">*"
		}
		text := link
		if m.Text != "" {
			text += "\n" + esc(m.Text)
		}
		blocks := []any{
			map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": esc(m.Head)}},
			map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": Cut(text, 3000)}},
		}
		if fs := facts(m, esc); fs != "" {
			blocks = append(blocks, map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": fs}}})
		}
		v = map[string]any{"text": esc(m.Head + ": " + m.Title), "blocks": blocks}
	case "discord":
		var fields []any
		for _, f := range m.Facts {
			if f[1] != "" {
				fields = append(fields, map[string]any{"name": f[0], "value": Cut(f[1], 1024), "inline": true})
			}
		}
		embed := map[string]any{"title": Cut(m.Title, 256), "description": Cut(m.Text, 4096), "color": color(m.Tone),
			"fields": fields, "footer": map[string]any{"text": Cut(m.Head, 2048)}}
		if m.URL != "" {
			embed["url"] = m.URL
		}
		if !m.Time.IsZero() {
			embed["timestamp"] = m.Time.UTC().Format(time.RFC3339)
		}
		v = map[string]any{"content": Cut(m.Head, 2000), "embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "teams":
		// An Adaptive Card in a message, the format of Teams Workflows ("Post to a channel when a
		// webhook request is received"). TextBlocks render markdown: escape it.
		md := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "*", `\*`, "_", `\_`,
			"`", "\\`", "#", `\#`, "<", "&lt;", ">", "&gt;").Replace
		var fs []any
		for _, f := range m.Facts {
			if f[1] != "" {
				fs = append(fs, map[string]any{"title": f[0], "value": md(f[1])})
			}
		}
		card := map[string]any{
			"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4",
			"body": []any{
				map[string]any{"type": "TextBlock", "text": md(m.Head), "isSubtle": true, "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(m.Title), "weight": "Bolder", "size": "Medium", "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(m.Text), "wrap": true},
				map[string]any{"type": "FactSet", "facts": fs},
			},
		}
		if m.URL != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in Pulseward", "url": m.URL}}
		}
		v = map[string]any{"type": "message", "attachments": []any{
			map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card},
		}}
	case "googlechat":
		// Google Chat incoming webhook: *bold* and <url|label> links; escape <, > and & so message
		// text cannot add links or mentions (<users/all>).
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		title := "*" + esc(m.Title) + "*"
		if m.URL != "" {
			title = "<" + m.URL + "|" + esc(m.Title) + ">"
		}
		lines := []string{esc(m.Head), title}
		if m.Text != "" {
			lines = append(lines, esc(m.Text))
		}
		if fs := facts(m, esc); fs != "" {
			lines = append(lines, fs)
		}
		v = map[string]any{"text": Cut(strings.Join(lines, "\n"), 4000)}
	default:
		return nil, fmt.Errorf("unknown target type %q", typ)
	}
	return json.Marshal(v)
}

func facts(m Message, esc func(string) string) string {
	var out []string
	for _, f := range m.Facts {
		if f[1] != "" {
			out = append(out, f[0]+": "+esc(f[1]))
		}
	}
	return strings.Join(out, " · ")
}

func color(tone string) int {
	switch tone {
	case "danger":
		return 0xE5484D
	case "warn":
		return 0xF5A623
	case "ok":
		return 0x30A46C
	}
	return 0x8B8D98
}

// Cut shortens s to at most n runes, ending with an ellipsis.
func Cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// ErrPermanent marks failures a retry cannot fix.
var ErrPermanent = errors.New("permanent")

// Send posts m to a webhook URL (plain, already opened) of type typ. Errors never contain the URL.
func Send(ctx context.Context, client *http.Client, typ, rawURL string, m Message) error {
	body, err := Format(typ, m)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPermanent, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: invalid webhook URL", ErrPermanent)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pulseward-Alerts/1")
	res, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error.Error() includes the URL
		}
		switch {
		case errors.Is(err, safehttp.ErrBlocked):
			return fmt.Errorf("%w: the webhook resolves to a private or local address", ErrPermanent)
		case ue != nil && ue.Timeout():
			return errors.New("timed out")
		}
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	// The body is not kept: an error page may echo the request path, which can hold the secret.
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return nil
}

// ErrText is err as a short message for a delivery history.
func ErrText(err error) string {
	return Cut(strings.TrimPrefix(err.Error(), ErrPermanent.Error()+": "), 300)
}

// ErrNoSecretKey is returned by Seal and Open when PULSEWARD_SECRET_KEY is missing or invalid.
var ErrNoSecretKey = errors.New("PULSEWARD_SECRET_KEY is not set")

// Sealer encrypts webhook URLs (and other reversible secrets of a module) with AES-GCM.
type Sealer struct{ key []byte }

// NewSealer derives the key for purpose (e.g. "pulseward/uptime/webhook-url") from
// PULSEWARD_SECRET_KEY. Without a valid key Seal and Open return ErrNoSecretKey.
func NewSealer(purpose string) Sealer {
	// ponytail: read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	if err != nil || len(master) != 32 {
		return Sealer{}
	}
	h := hmac.New(sha256.New, master)
	h.Write([]byte(purpose))
	return Sealer{key: h.Sum(nil)}
}

func (s Sealer) gcm() (cipher.AEAD, error) {
	if s.key == nil {
		return nil, ErrNoSecretKey
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s Sealer) Seal(plain string) (string, error) {
	g, err := s.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s Sealer) Open(sealed string) (string, error) {
	g, err := s.gcm()
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	if len(b) < g.NonceSize() {
		return "", errors.New("sealed value too short")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	return string(plain), err
}
