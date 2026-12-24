// SPDX-License-Identifier: AGPL-3.0-only

// Package config reads the server configuration from environment variables.
// .env.example in the repository root lists every variable.
package config

import (
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Addr        string // PULSEWARD_ADDR, default ":8080"
	DatabaseURL string // DATABASE_URL, required
	// TrustProxy (PULSEWARD_TRUST_PROXY: false = 0, true = 1, or the number of proxies in front, up
	// to 5) takes the client IP from X-Forwarded-For, the n-th entry from the right. Only set it
	// behind proxies that append to it, or clients can spoof their IP.
	TrustProxy int
	// SecurityContact (PULSEWARD_SECURITY_CONTACT, a mailto: or https: URI) enables
	// /.well-known/security.txt; SecurityPolicy (PULSEWARD_SECURITY_POLICY, https) is optional.
	SecurityContact, SecurityPolicy string
}

// Version is set at build time: -ldflags "-X github.com/pulseward/pulseward/apps/server/internal/config.Version=v1.2.3".
var Version = "dev"

func Load() (Config, error) {
	c := Config{
		Addr:        os.Getenv("PULSEWARD_ADDR"),
		DatabaseURL: os.Getenv("DATABASE_URL"),

		SecurityContact: os.Getenv("PULSEWARD_SECURITY_CONTACT"),
		SecurityPolicy:  os.Getenv("PULSEWARD_SECURITY_POLICY"),
	}
	switch v := os.Getenv("PULSEWARD_TRUST_PROXY"); v {
	case "", "false":
	case "true":
		c.TrustProxy = 1
	default:
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 5 {
			return c, errors.New("PULSEWARD_TRUST_PROXY must be false, true or the number of proxies in front (0 to 5)")
		}
		c.TrustProxy = n
	}
	if c.SecurityContact != "" && !validURI(c.SecurityContact, true) {
		return c, errors.New("PULSEWARD_SECURITY_CONTACT must be a mailto: or https: URI")
	}
	if c.SecurityPolicy != "" && (c.SecurityContact == "" || !validURI(c.SecurityPolicy, false)) {
		return c, errors.New("PULSEWARD_SECURITY_POLICY must be an https: URL and needs PULSEWARD_SECURITY_CONTACT")
	}
	if c.Addr == "" {
		c.Addr = ":8080"
	}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL is required")
	}
	return c, nil
}

// Int reads key as an integer: def when unset or not a number, else at least min.
func Int(key string, def, min int) int {
	s := os.Getenv(key)
	n, err := strconv.Atoi(s)
	if err != nil {
		if s != "" {
			slog.Warn("setting is not a number, using the default", "variable", key, "default", def)
		}
		return def
	}
	return max(min, n)
}

// On reads key as a switch that is on by default: false, 0, f, False turn it off.
func On(key string) bool {
	s := os.Getenv(key)
	on, err := strconv.ParseBool(s)
	if err != nil {
		if s != "" {
			slog.Warn("setting is neither true nor false, using true", "variable", key)
		}
		return true
	}
	return on
}

// BaseURL is PULSEWARD_BASE_URL without a trailing slash, for absolute dashboard links.
func BaseURL() string { return strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/") }

// validURI accepts https://host/... and, with mailto, mailto:someone@example.com.
func validURI(s string, mailto bool) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "mailto":
		return mailto && strings.Contains(u.Opaque, "@")
	}
	return false
}
