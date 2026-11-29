// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import "context"

// Custom domains: a module may serve one public page at the root of a domain that points at this
// instance (Uptime status pages at https://status.example.com/). internal/webui asks
// Platform.ClaimHost for every request; on a claimed host it renders only that page at "/",
// passes the static assets and the Allow prefixes through, and answers nothing else.

// CustomHost is the public page a module serves on a claimed domain.
type CustomHost struct {
	// Page is the SPA path rendered at "/" (e.g. /status/acme); the dashboard build reads it from
	// <meta name="pulseward-page"> injected into index.html.
	Page string
	// Allow lists path prefixes (e.g. /api/v1/uptime/public/) the page needs from the API.
	Allow []string
	// Paths lists further SPA paths of the page (e.g. /history), rendered at the same path on the
	// domain like "/"; the SPA maps them to Page's child routes.
	Paths []string
}

// HostClaimer is implemented by modules that serve pages on custom domains. ClaimHost runs on
// every request to a host other than the instance's own: answer from a bounded cache.
type HostClaimer interface {
	ClaimHost(ctx context.Context, host string) (CustomHost, bool, error)
}

// ClaimHost asks every module implementing HostClaimer for host (lowercase, without port).
func (p *Platform) ClaimHost(ctx context.Context, host string) (CustomHost, bool, error) {
	for _, m := range p.modules {
		if c, ok := m.(HostClaimer); ok {
			if h, ok, err := c.ClaimHost(ctx, host); ok || err != nil {
				return h, ok, err
			}
		}
	}
	return CustomHost{}, false, nil
}
