// SPDX-License-Identifier: AGPL-3.0-only

package mail

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Settings is the SMTP configuration as the instance admin page shows it; never the password.
type Settings struct {
	Enabled     bool   `json:"enabled"`
	Env         bool   `json:"env"` // set by PULSEWARD_SMTP_*: read-only on the page
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	HasPassword bool   `json:"hasPassword"`
	From        string `json:"from"`
	TLS         string `json:"tls"`
}

// SettingsInput is what the admin page saves. Host "" switches email off. An empty Password keeps
// the stored one while host and username stay the same.
type SettingsInput struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	TLS      string `json:"tls"`
}

// Settings returns the current configuration.
func (m *Module) Settings() Settings {
	c := m.cfg()
	s := Settings{Enabled: c.Host != "", Env: m.env, Host: c.Host, Port: c.Port, Username: c.Username, HasPassword: c.Password != "", TLS: c.TLS}
	if c.From != nil {
		s.From = fromString(c.From)
	}
	return s
}

var errEnvManaged = kernel.Errorf(http.StatusConflict, "mail_env",
	"Email is configured by the PULSEWARD_SMTP_* environment variables of this instance. Change them there.")

// Save validates in (422 with field errors), stores it and applies it at once on this instance
// (others within reloadEvery).
func (m *Module) Save(ctx context.Context, in SettingsInput) (Settings, error) {
	if m.env {
		return Settings{}, errEnvManaged
	}
	if m.gcm == nil || m.base.helo == "" {
		return Settings{}, kernel.Errorf(http.StatusConflict, "mail_unavailable",
			"Email needs a valid PULSEWARD_SECRET_KEY and PULSEWARD_BASE_URL on this instance.")
	}
	in.Host = strings.TrimSpace(in.Host)
	if in.Host == "" {
		if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM mail.settings`); err != nil {
			return Settings{}, err
		}
		m.cur.Store(nil)
		return m.Settings(), nil
	}
	c, err := m.validateInput(in)
	if err != nil {
		return Settings{}, err
	}
	var sealed []byte
	if c.Password != "" {
		sealed = m.seal([]byte(c.Password))
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO mail.settings (host, port, username, password, from_addr, tls) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET host = $1, port = $2, username = $3, password = $4, from_addr = $5, tls = $6, updated_at = now()`,
		c.Host, c.Port, c.Username, sealed, fromString(c.From), c.TLS); err != nil {
		return Settings{}, err
	}
	m.cur.Store(&c)
	return m.Settings(), nil
}

// validateInput turns in into a Config on top of the base, with the same rules as LoadConfig.
func (m *Module) validateInput(in SettingsInput) (Config, error) {
	cur := m.cfg()
	c := m.base
	c.Host, c.Port, c.Username, c.Password = in.Host, in.Port, strings.TrimSpace(in.Username), in.Password
	f := map[string]string{}
	if len(c.Host) > 253 || strings.ContainsAny(c.Host, " /@") || strings.Contains(c.Host, ":") && net.ParseIP(c.Host) == nil {
		f["host"] = "must be a host name or IP address, without port or scheme"
	}
	if c.Port == 0 {
		c.Port = 587
	}
	if c.Port < 1 || c.Port > 65535 {
		f["port"] = "must be a port number (587 for STARTTLS, 465 for TLS)"
	}
	if from, err := mail.ParseAddress(in.From); err != nil {
		f["from"] = `must be a sender address: "alerts@example.com" or "Pulseward <alerts@example.com>"`
	} else {
		c.From = from
	}
	switch c.TLS = strings.ToLower(strings.TrimSpace(in.TLS)); c.TLS {
	case "":
		c.TLS = "starttls"
		if c.Port == 465 {
			c.TLS = "tls"
		}
	case "starttls", "tls", "none":
	default:
		f["tls"] = "must be starttls, tls or none"
	}
	// The stored password stays only for the same server and login: it never follows the
	// configuration to another destination.
	if c.Username != "" && c.Password == "" {
		if cur.Password != "" && cur.Host == c.Host && cur.Username == c.Username {
			c.Password = cur.Password
		} else if cur.Password != "" && cur.Host != c.Host {
			f["password"] = "enter it again: the server changed"
		} else {
			f["password"] = "is required with a username"
		}
	}
	if c.Username == "" && c.Password != "" {
		f["username"] = "is required with a password"
	}
	if c.TLS == "none" && c.Username != "" && !loopback(c.Host) {
		f["tls"] = "none would send the password in clear text: use starttls or tls, or a relay on localhost"
	}
	if len(f) > 0 {
		return Config{}, kernel.Invalid(f)
	}
	return c, nil
}

// Reload reads the saved settings (startup, and every reloadEvery for changes made on another
// instance). With PULSEWARD_SMTP_HOST set it does nothing.
func (m *Module) Reload(ctx context.Context) error {
	if m.env {
		return nil
	}
	c := m.base
	var from string
	var sealed []byte
	err := m.deps.Pool.QueryRow(ctx, `SELECT host, port, username, password, from_addr, tls FROM mail.settings`).
		Scan(&c.Host, &c.Port, &c.Username, &sealed, &from, &c.TLS)
	if errors.Is(err, pgx.ErrNoRows) {
		m.cur.Store(nil)
		return nil
	}
	if err != nil {
		return err
	}
	if c.From, err = mail.ParseAddress(from); err != nil {
		m.cur.Store(nil)
		return errors.New("stored sender address is invalid; email is off until the settings are saved again")
	}
	if sealed != nil {
		plain, err := m.unseal(sealed)
		if err != nil {
			m.cur.Store(nil)
			return errors.New("cannot decrypt the stored SMTP password (was PULSEWARD_SECRET_KEY changed?); email is off until it is entered again")
		}
		c.Password = string(plain)
	}
	m.cur.Store(&c)
	return nil
}
