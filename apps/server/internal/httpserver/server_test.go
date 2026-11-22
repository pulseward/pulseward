package httpserver

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPA(t *testing.T) {
	h := spa(fstest.MapFS{
		"index.html":       {Data: []byte("index")},
		"assets/app.js":    {Data: []byte("js")},
		"assets/sub/x.css": {Data: []byte("css")},
	})
	cases := []struct {
		path, body, cache string
		code              int
	}{
		{"/", "index", "no-cache", 200},
		{"/security/findings/42", "index", "no-cache", 200}, // client route deep link
		{"/assets/app.js", "js", "public, max-age=31536000, immutable", 200},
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
	h := New(slog.New(slog.DiscardHandler), nil, http.NewServeMux()) // nil pool: these routes never touch the database
	for path, want := range map[string]int{"/healthz": 200, "/api/v1/unknown": 404, "/ingest/x": 404} {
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
