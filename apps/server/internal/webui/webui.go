// SPDX-License-Identifier: AGPL-3.0-only

// Package webui embeds the built dashboard (apps/web builds into ./dist) and serves the public
// pages modules claim on custom domains (CustomHosts).
package webui

import (
	"bytes"
	"context"
	"embed"
	"html"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed all:dist
var dist embed.FS

// FS is the dashboard build. Holds only .gitkeep until `pnpm run build` has run.
var FS, _ = fs.Sub(dist, "dist")

// ClaimFunc reports the page a module serves on host (kernel.Platform.ClaimHost).
type ClaimFunc func(ctx context.Context, host string) (kernel.CustomHost, bool, error)

// CustomHosts serves claimed custom domains: "/" and the claim's Paths render the claimed page (index.html with
// <meta name="pulseward-page">, no inline script, so the CSP's script hashes stay valid), the
// build's static files and the claim's Allow prefixes go to next, /api and /ingest answer 404
// and every other path (dashboard, sign-in) redirects to "/". Other hosts go to next unchanged.
// trustProxy takes the host from X-Forwarded-Host (the proxy's own entry, the last one).
func CustomHosts(next http.Handler, fsys fs.FS, claim ClaimFunc, trustProxy bool, log *slog.Logger) http.Handler {
	index, _ := fs.ReadFile(fsys, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site, ok, err := claim(r.Context(), requestHost(r, trustProxy))
		if err != nil {
			log.Error("custom host lookup", "err", err)
		}
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		p := path.Clean("/" + r.URL.Path)
		switch {
		case (p == "/" || slices.Contains(site.Paths, p)) && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			meta := `<meta name="pulseward-page" content="` + html.EscapeString(site.Page) + `">`
			h := w.Header()
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Cache-Control", "no-cache")
			// Public pages may be embedded and indexed like /status/*: undo httpserver's bans.
			h.Del("X-Frame-Options")
			h.Del("X-Robots-Tag")
			if csp := h.Get("Content-Security-Policy"); csp != "" {
				h.Set("Content-Security-Policy", strings.TrimSuffix(csp, "; frame-ancestors 'none'"))
			}
			_, _ = w.Write(bytes.Replace(index, []byte("<head>"), []byte("<head>"+meta), 1))
			return
		case strings.HasPrefix(p, "/assets/") || staticFile(fsys, p) || allowed(p, site.Allow):
			next.ServeHTTP(w, r)
			return
		case strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ingest/"):
			kernel.WriteError(w, kernel.Errorf(http.StatusNotFound, "not_found", "No such endpoint."))
		default:
			http.Redirect(w, r, "/", http.StatusFound)
		}
	})
}

// requestHost is the request's host, lowercase, without port and trailing dot.
func requestHost(r *http.Request, trustProxy bool) string {
	h := r.Host
	if trustProxy {
		if v := r.Header.Values("X-Forwarded-Host"); len(v) > 0 {
			parts := strings.Split(v[len(v)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				h = last
			}
		}
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// staticFile: a file at the build's root (favicon.svg, apple-touch-icon.png), never index.html.
func staticFile(fsys fs.FS, p string) bool {
	name := strings.TrimPrefix(p, "/")
	if name == "" || name == "index.html" || strings.Contains(name, "/") {
		return false
	}
	st, err := fs.Stat(fsys, name)
	return err == nil && !st.IsDir()
}

func allowed(p string, prefixes []string) bool {
	for _, pre := range prefixes {
		if strings.HasPrefix(p+"/", pre) {
			return true
		}
	}
	return false
}
