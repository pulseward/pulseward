// SPDX-License-Identifier: AGPL-3.0-only

package httpserver

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// minGzip is the size of a first write below which compressing is not worth it.
const minGzip = 1024

var gzips = sync.Pool{New: func() any {
	z, _ := gzip.NewWriterLevel(nil, 5) // fails only for an unknown level
	return z
}}

// compress gzips text responses to GET requests that accept it. Not the account and sign-in routes:
// their answers hold tokens, whose compressed size could give them away next to reflected input (BREACH).
func compress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := r.Header.Get("Accept-Encoding")
		if r.Method != http.MethodGet || !strings.Contains(enc, "gzip") || strings.Contains(enc, "gzip;q=0") || r.Header.Get("Range") != "" ||
			strings.HasPrefix(r.URL.Path, "/api/v1/auth/") || strings.HasPrefix(r.URL.Path, "/api/v1/account") {
			next.ServeHTTP(w, r)
			return
		}
		g := &gzipWriter{ResponseWriter: w}
		next.ServeHTTP(g, r)
		// Not deferred: after a panic the client must see a cut response, not a complete one.
		if g.z != nil {
			_ = g.z.Close()
			gzips.Put(g.z)
		} else if g.status != 0 && !g.sent {
			w.WriteHeader(g.status)
		}
	})
}

// gzipWriter holds the status back until the first write tells whether the response is compressed.
type gzipWriter struct {
	http.ResponseWriter
	status int
	sent   bool
	z      *gzip.Writer
}

// Unwrap is for http.ResponseController (deadlines).
func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) WriteHeader(status int) {
	if g.status == 0 {
		g.status = status
	}
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	if !g.sent {
		g.sent = true
		h := g.Header()
		if compressible(h.Get("Content-Type")) {
			h.Add("Vary", "Accept-Encoding")
			if len(p) >= minGzip && h.Get("Content-Encoding") == "" {
				h.Set("Content-Encoding", "gzip")
				h.Del("Content-Length")
				h.Del("Accept-Ranges")
				g.z = gzips.Get().(*gzip.Writer)
				g.z.Reset(g.ResponseWriter)
			}
		}
		if g.status != 0 {
			g.ResponseWriter.WriteHeader(g.status)
		}
	}
	if g.z != nil {
		return g.z.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func compressible(contentType string) bool {
	t, _, _ := strings.Cut(contentType, ";")
	return strings.HasPrefix(t, "text/") || t == "application/json" || t == "application/javascript" || t == "application/manifest+json" || t == "image/svg+xml"
}
