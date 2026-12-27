// SPDX-License-Identifier: AGPL-3.0-only

package httpserver

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCompress(t *testing.T) {
	js := strings.Repeat("export const a = 1;\n", 5000)
	mux := http.NewServeMux()
	mux.Handle("/", spa(fstest.MapFS{"index.html": {Data: []byte("index")}, "assets/app.js": {Data: []byte(js)}, "assets/x.png": {Data: []byte(js)}}, pulseward))
	big := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, js)
	}
	mux.HandleFunc("/api/v1/orgs", big)
	mux.HandleFunc("/api/v1/account/tokens", big)
	mux.HandleFunc("/api/v1/none", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := compress(mux)
	for _, c := range []struct {
		method, path, accept string
		code                 int
		gz                   bool
	}{
		{"GET", "/assets/app.js", "gzip, deflate, br", 200, true},
		{"GET", "/assets/app.js", "", 200, false},
		{"GET", "/assets/x.png", "gzip", 200, false},
		{"GET", "/", "gzip", 200, false}, // small
		{"GET", "/api/v1/orgs", "gzip", http.StatusTeapot, true},
		{"POST", "/api/v1/orgs", "gzip", http.StatusTeapot, false},
		{"GET", "/api/v1/account/tokens", "gzip", http.StatusTeapot, false},
		{"GET", "/api/v1/none", "gzip", http.StatusNoContent, false},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		req.Header.Set("Accept-Encoding", c.accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != c.gz || rec.Code != c.code {
			t.Errorf("%s %s (%s): gzip %v code %d", c.method, c.path, c.accept, got, rec.Code)
			continue
		}
		if !c.gz {
			continue
		}
		z, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(z); err != nil || string(b) != js || rec.Header().Get("Content-Length") != "" {
			t.Errorf("%s: %d bytes, %v, Content-Length %q", c.path, len(b), err, rec.Header().Get("Content-Length"))
		}
	}
}
