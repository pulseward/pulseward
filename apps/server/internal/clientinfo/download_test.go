// SPDX-License-Identifier: AGPL-3.0-only

package clientinfo

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// TestRefresh: a missing database comes from the previous month while this month's is not out; an
// installed one is only replaced by a newer month; failures are reported.
func TestRefresh(t *testing.T) {
	raw, err := os.ReadFile("testdata/test.mmdb") // built 2026-11
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(raw)
	zw.Close()
	var hits atomic.Int32
	fail := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case fail.Load():
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/2026-11"):
			w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldURL := dbipURL
	dbipURL = srv.URL + "/%s/%s"
	t.Cleanup(func() { dbipURL = oldURL; install(nil) })
	geoOnce.Do(func() {})

	dir := t.TempDir()
	dec := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	have := map[string]*maxminddb.Reader{}
	if err := refresh(context.Background(), dir, dec, have); err != nil {
		t.Fatal(err)
	}
	if len(have) != 2 || hits.Load() != 4 { // per edition: December 404, then November
		t.Fatalf("have %d databases after %d requests", len(have), hits.Load())
	}
	for _, ed := range editions {
		if _, err := os.Stat(filepath.Join(dir, fileName(ed))); err != nil {
			t.Error(err)
		}
	}
	if got := Lookup(netip.MustParseAddr("192.0.2.1"), ""); got.CountryCode != "AT" {
		t.Errorf("lookup after download: %+v", got)
	}
	// December still missing: November stays, no error.
	if err := refresh(context.Background(), dir, dec, have); err != nil || hits.Load() != 6 {
		t.Fatalf("second check: %v after %d requests", err, hits.Load())
	}
	// Up to date in November: no request at all.
	if err := refresh(context.Background(), dir, dec.AddDate(0, -1, 0), have); err != nil || hits.Load() != 6 {
		t.Fatalf("current month refetched: %v after %d requests", err, hits.Load())
	}
	fail.Store(true)
	if err := refresh(context.Background(), dir, dec, have); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("failure not reported: %v", err)
	}
	if got := Lookup(netip.MustParseAddr("192.0.2.1"), ""); got.CountryCode != "AT" {
		t.Error("a failed update dropped the databases")
	}
}
