// SPDX-License-Identifier: AGPL-3.0-only

package webui

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestCustomHosts(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":   {Data: []byte(`<html><head><script>x()</script></head></html>`)},
		"favicon.svg":  {Data: []byte("<svg/>")},
		"assets/a.js":  {Data: []byte("js")},
		"prompts/x.md": {Data: []byte("p")},
	}
	claim := func(_ context.Context, host string) (kernel.CustomHost, bool, error) {
		if host == "status.example.com" {
			return kernel.CustomHost{Page: `/status/a"b`, Allow: []string{"/api/v1/x/public/"}}, true, nil
		}
		return kernel.CustomHost{}, false, nil
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("next")) })
	serve := func(trust bool, host, xfh, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = host
		if xfh != "" {
			req.Header.Set("X-Forwarded-Host", xfh)
		}
		rec := httptest.NewRecorder()
		CustomHosts(next, fsys, claim, trust, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
		return rec
	}

	rec := serve(false, "Status.Example.com.:443", "", "/")
	if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, `<head><meta name="pulseward-page" content="/status/a&#34;b"><script>x()</script>`) {
		t.Fatalf("root: %d %s", rec.Code, body)
	}
	// The page may be embedded, like /status/*: the framing ban set by httpserver is lifted.
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "status.example.com"
	rec = httptest.NewRecorder()
	rec.Header().Set("X-Frame-Options", "DENY")
	rec.Header().Set("X-Robots-Tag", "noindex, nofollow")
	rec.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	CustomHosts(next, fsys, claim, false, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
	if rec.Header().Get("X-Frame-Options") != "" || rec.Header().Get("X-Robots-Tag") != "" || rec.Header().Get("Content-Security-Policy") != "default-src 'self'" {
		t.Errorf("framing headers: %v", rec.Header())
	}
	for path, want := range map[string]string{"/assets/a.js": "next", "/favicon.svg": "next", "/api/v1/x/public/p": "next"} {
		if rec := serve(false, "status.example.com", "", path); rec.Body.String() != want {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/api/v1/orgs", "/ingest/errors/x", "/api/v1/x/publicity", "/api/v1/x/public/../../orgs"} {
		if rec := serve(false, "status.example.com", "", path); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/login", "/acme/uptime", "/prompts/x.md", "/index.html"} {
		if rec := serve(false, "status.example.com", "", path); rec.Code != 302 || rec.Header().Get("Location") != "/" {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	// Other hosts pass; X-Forwarded-Host counts only behind a trusted proxy.
	if rec := serve(false, "pw.example.com", "", "/login"); rec.Body.String() != "next" {
		t.Fatalf("other host: %s", rec.Body)
	}
	if rec := serve(false, "pw.example.com", "status.example.com", "/login"); rec.Body.String() != "next" {
		t.Fatal("untrusted X-Forwarded-Host used")
	}
	if rec := serve(true, "pw.example.com", "evil.example, status.example.com", "/login"); rec.Code != 302 {
		t.Fatalf("trusted X-Forwarded-Host: %d", rec.Code)
	}
}
