// SPDX-License-Identifier: AGPL-3.0-only

// Package mail is the core email module: the instance's SMTP configuration (PULSEWARD_SMTP_*, else
// the instance admin page's settings in mail.settings), the outbox (schema mail) and its worker. It implements kernel.Mailer: Send seals the message into the
// outbox and returns; the worker delivers it with retries. SendNow delivers right away for callers
// that report the outcome themselves (notify's email channels, the admin's test email).
//
// Messages carry reset and invitation links, so the outbox stores them sealed (AES-GCM under a key
// derived from PULSEWARD_SECRET_KEY) and wipes them once sent or failed. Logs name outbox IDs and
// tags only, never addresses, subjects or bodies.
package mail

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Config is the SMTP server, read by LoadConfig. Host "" disables email.
type Config struct {
	Host     string // PULSEWARD_SMTP_HOST
	Port     int    // PULSEWARD_SMTP_PORT, default 587
	Username string // PULSEWARD_SMTP_USERNAME
	Password string // PULSEWARD_SMTP_PASSWORD
	From     *mail.Address
	TLS      string // PULSEWARD_SMTP_TLS: starttls | tls | none
	helo     string // EHLO name: the host of PULSEWARD_BASE_URL
	httpBase bool   // PULSEWARD_BASE_URL is http: unsubscribe links may be http too
	key      []byte // outbox sealing key
	// tlsConfig overrides the TLS settings (tests trust their own certificate).
	tlsConfig *tls.Config
}

// LoadConfig reads PULSEWARD_SMTP_*. Mistakes fail startup with a message naming the variable.
func LoadConfig() (Config, error) {
	c := Config{
		Host:     strings.TrimSpace(os.Getenv("PULSEWARD_SMTP_HOST")),
		Port:     587,
		Username: os.Getenv("PULSEWARD_SMTP_USERNAME"),
		Password: os.Getenv("PULSEWARD_SMTP_PASSWORD"),
		TLS:      strings.ToLower(strings.TrimSpace(os.Getenv("PULSEWARD_SMTP_TLS"))),
	}
	baseErr := c.loadBase()
	if c.Host == "" {
		// The admin page may configure SMTP later; it needs the base (key, EHLO name) then.
		return c, nil
	}
	if v := os.Getenv("PULSEWARD_SMTP_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return c, errors.New("PULSEWARD_SMTP_PORT must be a port number (587 for STARTTLS, 465 for TLS)")
		}
		c.Port = p
	}
	from, err := mail.ParseAddress(os.Getenv("PULSEWARD_SMTP_FROM"))
	if err != nil {
		return c, errors.New(`PULSEWARD_SMTP_FROM must be a sender address ("alerts@example.com" or "Pulseward <alerts@example.com>") when PULSEWARD_SMTP_HOST is set`)
	}
	c.From = from
	switch c.TLS {
	case "":
		c.TLS = "starttls"
		if c.Port == 465 {
			c.TLS = "tls"
		}
	case "starttls", "tls", "none":
	default:
		return c, errors.New("PULSEWARD_SMTP_TLS must be starttls, tls or none")
	}
	if (c.Username == "") != (c.Password == "") {
		return c, errors.New("PULSEWARD_SMTP_USERNAME and PULSEWARD_SMTP_PASSWORD go together: set both or neither")
	}
	if c.TLS == "none" && c.Username != "" && !loopback(c.Host) {
		return c, errors.New("PULSEWARD_SMTP_TLS=none sends the password in clear text: use starttls or tls, or a relay on localhost")
	}
	return c, baseErr
}

// loadBase sets what any SMTP configuration needs from the rest of the environment: the EHLO name
// and link scheme (PULSEWARD_BASE_URL) and the sealing key (PULSEWARD_SECRET_KEY).
func (c *Config) loadBase() error {
	base, err := url.Parse(config.BaseURL())
	if err != nil || base.Hostname() == "" {
		return errors.New("PULSEWARD_BASE_URL must be set when PULSEWARD_SMTP_HOST is set: emails link to the dashboard")
	}
	c.helo = base.Hostname()
	c.httpBase = base.Scheme == "http"
	master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	if err != nil || len(master) != 32 {
		return errors.New("PULSEWARD_SECRET_KEY must be 32 bytes, base64 encoded (openssl rand -base64 32)")
	}
	h := hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/mail/outbox"))
	c.key = h.Sum(nil)
	return nil
}

// loopback names the hosts net/smtp's PLAIN auth accepts without TLS.
func loopback(host string) bool { return host == "localhost" || host == "127.0.0.1" || host == "::1" }

type Module struct {
	deps kernel.Deps
	base Config // from LoadConfig: with a host, the environment's configuration (env)
	env  bool   // PULSEWARD_SMTP_HOST is set: the admin page cannot change it
	cur  atomic.Pointer[Config]
	gcm  cipher.AEAD // nil without a valid PULSEWARD_SECRET_KEY
	wake chan struct{}
}

// New takes LoadConfig's result. With a host it is the configuration for good; without one the
// configuration comes from mail.settings (Reload).
func New(deps kernel.Deps, cfg Config) *Module {
	m := &Module{deps: deps, base: cfg, env: cfg.Host != "", wake: make(chan struct{}, 1)}
	if len(cfg.key) == 32 {
		block, _ := aes.NewCipher(cfg.key)
		m.gcm, _ = cipher.NewGCM(block)
	}
	if m.env {
		m.cur.Store(&cfg)
	}
	return m
}

// cfg is the current configuration (Host "" = disabled).
func (m *Module) cfg() Config {
	if c := m.cur.Load(); c != nil {
		return *c
	}
	return Config{}
}

func (*Module) Info() kernel.Info { return kernel.Info{ID: "mail", Label: "Email", Core: true} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission { return nil }
func (*Module) Register(*kernel.Router) error    { return nil }
func (m *Module) Run(ctx context.Context) error  { m.runWorker(ctx); return nil }
func (m *Module) Enabled() bool                  { return m.cfg().Host != "" }

// Status is what the instance admin page shows: "host:port" and the sender, "" when disabled.
func (m *Module) Status() (host, from string) {
	c := m.cfg()
	if c.Host == "" {
		return "", ""
	}
	return c.Host + ":" + strconv.Itoa(c.Port), fromString(c.From)
}

// fromString is the sender as people write it, unlike the RFC 2047 header form: the name is quoted
// only where parsing it back needs that ("Acme, Inc.").
func fromString(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	plain := a.Name + " <" + a.Address + ">"
	if b, err := mail.ParseAddress(plain); err == nil && *b == *a {
		return plain
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a.Name) + `" <` + a.Address + ">"
}

// validate checks what Send and SendNow are given; addresses must be bare (no names, no header
// tricks), as kernel.Mail promises.

func (c Config) validate(msg kernel.Mail) error {
	if len(msg.To) == 0 || len(msg.To) > 50 {
		return errors.New("mail: 1 to 50 recipients")
	}
	for _, to := range msg.To {
		if !ValidAddress(to) {
			return errors.New("mail: invalid recipient address")
		}
	}
	if strings.TrimSpace(msg.Subject) == "" || msg.Text == "" {
		return errors.New("mail: subject and text are required")
	}
	if msg.Unsubscribe != "" && !c.validUnsubscribe(msg.Unsubscribe) {
		return errors.New("mail: the unsubscribe URL must be an absolute https URL of printable ASCII")
	}
	return nil
}

// ValidAddress reports whether s is a bare email address that Send accepts (no display name, no
// header tricks). Callers validating user input before enqueueing use it, so a request never
// succeeds with an address that is then silently not mailed.
func ValidAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && len(s) <= 254
}

// validUnsubscribe: an absolute https URL (http only while PULSEWARD_BASE_URL is http, for local
// setups) that is safe inside the List-Unsubscribe header's angle brackets.
func (c Config) validUnsubscribe(s string) bool {
	if len(s) > 500 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if b := s[i]; b <= ' ' || b >= 0x7f || b == '<' || b == '>' || b == ',' || b == '"' {
			return false
		}
	}
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http" && c.httpBase)
}

// Send implements kernel.Mailer: it seals msg into the outbox. Without SMTP it drops msg.
func (m *Module) Send(ctx context.Context, msg kernel.Mail) error {
	c := m.cfg()
	if c.Host == "" {
		return nil
	}
	if err := c.validate(msg); err != nil {
		return err
	}
	plain, _ := json.Marshal(msg)
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO mail.outbox (tag, recipients, payload) VALUES ($1, $2, $3) RETURNING id::text`,
		cut(msg.Tag, 100), len(msg.To), m.seal(plain)).Scan(&id); err != nil {
		return fmt.Errorf("enqueue mail: %w", err)
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return nil
}

// SendNow delivers msg right away (all recipients in one message) and returns the outcome; errors
// with Permanent() true (5xx replies, TLS or configuration problems) do not heal by retrying.
// Error texts never contain addresses, server replies or network details, only the stage and the
// reply code or a coarse class; the detail is logged.
func (m *Module) SendNow(ctx context.Context, msg kernel.Mail) error {
	c := m.cfg()
	if err := check(c, msg); err != nil {
		return err
	}
	err := deliver(ctx, c, []outgoing{{msg.To, build(c.From, msg, time.Now())}})[0]
	m.logDetail(msg.Tag, err)
	return err
}

// SendEach delivers msg right away as one message per recipient (each sees only their own
// address in To) over one SMTP conversation, and returns one error per msg.To entry (nil =
// accepted), with the same error rules as SendNow. Email notification channels use it, so one
// rejected address does not fail the others.
func (m *Module) SendEach(ctx context.Context, msg kernel.Mail) []error {
	msgs := make([]outgoing, len(msg.To))
	c := m.cfg()
	if err := check(c, msg); err != nil {
		errs := make([]error, len(msg.To))
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	now := time.Now()
	for i, to := range msg.To {
		one := msg
		one.To = []string{to}
		msgs[i] = outgoing{one.To, build(c.From, one, now)}
	}
	errs := deliver(ctx, c, msgs)
	for i, err := range errs {
		if i == 0 || err != errs[i-1] { // a connection failure is one error for all: log it once
			m.logDetail(msg.Tag, err)
		}
	}
	return errs
}

func check(c Config, msg kernel.Mail) error {
	if c.Host == "" {
		return &sendError{msg: "email is not configured on this instance", permanent: true}
	}
	if err := c.validate(msg); err != nil {
		return &sendError{msg: err.Error(), permanent: true}
	}
	return nil
}

// logDetail logs the network detail of a failure once (no email addresses: net errors name the
// SMTP host only), since the error text shown to admins leaves it out.
func (m *Module) logDetail(tag string, err error) {
	if d := detailOf(err); d != "" && m.deps.Log != nil {
		m.deps.Log.Warn("smtp delivery failed", "tag", tag, "err", err, "detail", d)
	}
}

// seal encrypts plain (outbox messages, the stored SMTP password) with a random nonce in front.
func (m *Module) seal(plain []byte) []byte {
	nonce := make([]byte, m.gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return m.gcm.Seal(nonce, nonce, plain, nil)
}

func (m *Module) unseal(sealed []byte) ([]byte, error) {
	if m.gcm == nil || len(sealed) < m.gcm.NonceSize() {
		return nil, errors.New("sealed value too short")
	}
	return m.gcm.Open(nil, sealed[:m.gcm.NonceSize()], sealed[m.gcm.NonceSize():], nil)
}

func (m *Module) open(sealed []byte) (kernel.Mail, error) {
	var msg kernel.Mail
	plain, err := m.unseal(sealed)
	if err != nil {
		return msg, err
	}
	return msg, json.Unmarshal(plain, &msg)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
