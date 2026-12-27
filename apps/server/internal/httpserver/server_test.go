// SPDX-License-Identifier: AGPL-3.0-only

package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/config"
)

func pulseward(context.Context) string { return "Pulseward" }

// The real index.html and manifest.json of apps/web, so an edit there cannot drop the instance's name.
func TestInstanceName(t *testing.T) {
	read := func(name string) *fstest.MapFile {
		b, err := os.ReadFile("../../../web/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return &fstest.MapFile{Data: b}
	}
	name := "Pulseward"
	h := spa(fstest.MapFS{"index.html": read("index.html"), "manifest.json": read("public/manifest.json")}, func(context.Context) string { return name })
	get := func(path string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %v", path, rec.Code, rec.Header())
		}
		return rec.Body.String()
	}
	for _, name = range []string{"Pulseward", `A31 "<b>" & Söhne`} {
		for _, path := range []string{"/", "/acme/errors"} {
			body, n := get(path), html.EscapeString(name)
			if !strings.Contains(body, "<title>"+n+"</title>") || !strings.Contains(body, `<meta name="application-name" content="`+n+`" />`) {
				t.Errorf("%s: name %q missing: %s", path, name, body)
			}
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(get("/manifest.json")), &m); err != nil || m["name"] != name || m["short_name"] != name || m["start_url"] != "/" {
			t.Errorf("manifest: %v %v", m, err)
		}
	}
}

func TestSPA(t *testing.T) {
	h := spa(fstest.MapFS{
		"index.html":       {Data: []byte("index")},
		"sw.js":            {Data: []byte("sw")},
		"badge-96.png":     {Data: []byte("png")},
		"assets/app.js":    {Data: []byte("js")},
		"assets/sub/x.css": {Data: []byte("css")},
	}, pulseward)
	cases := []struct {
		path, body, cache string
		code              int
	}{
		{"/", "index", "no-cache", 200},
		{"/security/findings/42", "index", "no-cache", 200}, // client route deep link
		{"/assets/app.js", "js", "public, max-age=31536000, immutable", 200},
		{"/sw.js", "sw", "no-cache", 200}, // a cached old service worker would keep running on devices
		{"/badge-96.png", "png", "public, max-age=86400", 200},
		{"/assets/missing.js", "404 page not found\n", "", 404}, // chunk of an older build
		{"/assets", "index", "no-cache", 200},                   // directory, never a listing
		{"/../etc/passwd", "invalid URL path\n", "", 400},       // stdlib rejects traversal outright (and drops cache headers on errors)
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != c.code || rec.Body.String() != c.body || rec.Header().Get("Cache-Control") != c.cache {
			t.Errorf("%s: got %d %q cache=%q, want %d %q cache=%q", c.path, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"), c.code, c.body, c.cache)
		}
	}
}

// Builds the real mux: ServeMux panics on conflicting patterns at registration, so this catches them.
func TestRoutes(t *testing.T) {
	h := New(slog.New(slog.DiscardHandler), nil, http.NewServeMux(), config.Config{}, pulseward) // nil pool: these routes never touch the database
	for path, want := range map[string]int{"/healthz": 200, "/api/v1/unknown": 404, "/ingest/x": 404, "/.well-known/security.txt": 404} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d", path, rec.Code, want)
		}
	}
	// "/" reaches the dashboard handler, not the JSON 404. Its status depends on whether the
	// dashboard was built into webui/dist (TestSPA covers the handler with a fake file system).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Errorf("/: got the API 404 instead of the dashboard")
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := securityHeaders(http.NotFoundHandler(), "default-src 'self'")
	for path, frame := range map[string]string{"/": "DENY", "/api/v1/account": "DENY", "/status/acme": ""} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("X-Frame-Options"); got != frame {
			t.Errorf("%s: X-Frame-Options %q, want %q", path, got, frame)
		}
		if got, want := rec.Header().Get("X-Robots-Tag") != "", frame != ""; got != want {
			t.Errorf("%s: X-Robots-Tag set %v, want %v", path, got, want)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "same-origin" {
			t.Errorf("%s: headers %v", path, rec.Header())
		}
	}
}

// The inline theme script is allowed by its hash, nothing else inline.
func TestContentSecurityPolicy(t *testing.T) {
	csp := contentSecurityPolicy(fstest.MapFS{"index.html": {Data: []byte(`<script>var m="dark"</script><script type="module" src="/assets/x.js"></script>`)}})
	want := "script-src 'self' 'sha256-" + func() string {
		s := sha256.Sum256([]byte(`var m="dark"`))
		return base64.StdEncoding.EncodeToString(s[:])
	}() + "';"
	if !strings.Contains(csp, want) || strings.Count(csp, "sha256-") != 1 {
		t.Errorf("csp = %s", csp)
	}
	if csp := contentSecurityPolicy(fstest.MapFS{}); !strings.Contains(csp, "script-src 'self';") {
		t.Errorf("csp without a build = %s", csp)
	}
}

func TestSecurityTxt(t *testing.T) {
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example.com/")
	h := New(slog.New(slog.DiscardHandler), nil, http.NewServeMux(), config.Config{SecurityContact: "mailto:sec@example.com", SecurityPolicy: "https://example.com/policy"}, pulseward)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	body := rec.Body.String()
	expires := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 180).Format(time.RFC3339)
	for _, want := range []string{"Contact: mailto:sec@example.com\n", "Expires: " + expires + "\n", "Policy: https://example.com/policy\n", "Preferred-Languages: en\n", "Canonical: https://pw.example.com/.well-known/security.txt\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// No Canonical without an https base URL.
	rec = httptest.NewRecorder()
	securityTxt("https://example.com/report", "", "http://localhost:8080").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	if strings.Contains(rec.Body.String(), "Canonical") || strings.Contains(rec.Body.String(), "Policy") {
		t.Errorf("unexpected fields:\n%s", rec.Body.String())
	}
}
