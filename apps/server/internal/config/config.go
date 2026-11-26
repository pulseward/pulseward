// Package config reads the server configuration from environment variables.
// .env.example in the repository root lists every variable.
package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Addr        string // PULSEWARD_ADDR, default ":8080"
	DatabaseURL string // DATABASE_URL, required
	// TrustProxy (PULSEWARD_TRUST_PROXY=true) takes the client IP from X-Forwarded-For.
	// Only enable behind a reverse proxy that sets it, or clients can spoof their IP.
	TrustProxy bool
}

func Load() (Config, error) {
	c := Config{
		Addr:        os.Getenv("PULSEWARD_ADDR"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		TrustProxy:  os.Getenv("PULSEWARD_TRUST_PROXY") == "true",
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
	n, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return def
	}
	return max(min, n)
}

// BaseURL is PULSEWARD_BASE_URL without a trailing slash, for absolute dashboard links.
func BaseURL() string { return strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/") }
