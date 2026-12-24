// SPDX-License-Identifier: AGPL-3.0-only

// Package httpserver wraps the platform mux (module routes) with health probes, JSON 404s for
// unknown API paths, and the dashboard.
package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/webui"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// mux already holds every module route (kernel.Platform.Register). wrap (optional) runs inside the
// security headers, around the mux (webui.CustomHosts).
func New(log *slog.Logger, pool *pgxpool.Pool, mux *http.ServeMux, cfg config.Config, wrap ...func(http.Handler) http.Handler) http.Handler {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			log.Warn("readiness: database unreachable", "err", err)
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	// Always mounted: without a contact it answers 404 instead of the dashboard's index.html.
	mux.Handle("GET /.well-known/security.txt", securityTxt(cfg.SecurityContact, cfg.SecurityPolicy, config.BaseURL()))
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		kernel.WriteError(w, kernel.Errorf(http.StatusNotFound, "not_found", "No such endpoint."))
	}
	mux.HandleFunc("/api/", notFound)
	mux.HandleFunc("/ingest/", notFound)
	// No method in the pattern: "GET /" would conflict with the method-less "/api/" above.
	mux.Handle("/", spa(webui.FS))
	var h http.Handler = mux
	for _, f := range wrap {
		h = f(h)
	}
	return securityHeaders(compress(h), contentSecurityPolicy(webui.FS))
}

// securityTxt serves RFC 9116 security.txt when the operator configured a contact (validated by
// config.Load). Expires rolls: always 180 days ahead (the RFC recommends less than a year).
func securityTxt(contact, policy, baseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contact == "" {
			http.NotFound(w, r)
			return
		}
		var b strings.Builder
		b.WriteString("Contact: " + contact + "\n")
		b.WriteString("Expires: " + time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 180).Format(time.RFC3339) + "\n")
		if policy != "" {
			b.WriteString("Policy: " + policy + "\n")
		}
		b.WriteString("Preferred-Languages: en\n")
		if strings.HasPrefix(baseURL, "https://") { // Canonical URIs must be https
			b.WriteString("Canonical: " + baseURL + "/.well-known/security.txt\n")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
}

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// contentSecurityPolicy allows scripts only from this origin plus the inline scripts of the built
// index.html (the theme script), by hash, so editing them never needs a change here. Everything
// the dashboard loads is local: fonts and chunks are bundled, the API explorer runs without
// Scalar's hosted extras. Styles stay 'unsafe-inline' (React style props, Scalar's injected CSS);
// images may come from https (avatars of OAuth providers).
func contentSecurityPolicy(fsys fs.FS) string {
	script := "'self'"
	html, _ := fs.ReadFile(fsys, "index.html") // missing before the first web build: no inline scripts
	for _, m := range inlineScript.FindAllSubmatch(html, -1) {
		sum := sha256.Sum256(m[1])
		script += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'self'; script-src " + script + "; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; " +
		"font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'"
}

// securityHeaders: the CSP above, no MIME sniffing, no referrer to other sites (reset links carry
// their token in the path), and no framing (clickjacking) and no search indexing except public
// status pages, which sites may embed and search engines may list.
func securityHeaders(next http.Handler, csp string) http.Handler {
	framed := csp + "; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/status/") {
			h.Set("Content-Security-Policy", csp)
		} else {
			h.Set("X-Frame-Options", "DENY")
			h.Set("Content-Security-Policy", framed)
			h.Set("X-Robots-Tag", "noindex, nofollow")
		}
		next.ServeHTTP(w, r)
	})
}

// spa serves the dashboard build; any path that is not a file gets index.html so client routes deep-link.
func spa(fsys fs.FS) http.Handler {
	files := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" {
			if st, err := fs.Stat(fsys, name); err == nil && !st.IsDir() {
				// Always say how long: without the header a CDN picks its own time (Cloudflare: hours for
				// .js), and devices would keep running the old service worker after an update.
				cache := "no-cache"
				if strings.HasPrefix(name, "assets/") { // Vite content-hashes these
					cache = "public, max-age=31536000, immutable"
				} else if strings.HasSuffix(name, ".png") { // icons; push notifications load them when they arrive
					cache = "public, max-age=86400"
				}
				w.Header().Set("Cache-Control", cache)
				files.ServeHTTP(w, r)
				return
			}
			// A chunk of an older build (stale tab after a deploy): a real 404, not index.html,
			// which the browser would reject as a module with a misleading MIME error.
			if strings.HasPrefix(name, "assets/") {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, fsys, "index.html")
	})
}
