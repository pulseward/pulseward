// Package config reads the server configuration from environment variables.
// .env.example in the repository root lists every variable.
package config

import (
	"errors"
	"os"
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
