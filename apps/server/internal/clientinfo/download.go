// SPDX-License-Identifier: AGPL-3.0-only

package clientinfo

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// Without PULSEWARD_GEOIP_DB, Run keeps DB-IP's free Lite databases (city and ASN, CC BY 4.0) in
// the data directory and fetches each month's edition once it is published. The request goes to
// db-ip.com only and carries nothing about this instance. PULSEWARD_GEOIP_DB=off turns it off;
// a file list there uses those files instead.

var (
	dbipURL    = "https://download.db-ip.com/free/dbip-%s-lite-%s.mmdb.gz" // edition, YYYY-MM
	editions   = []string{"city", "asn"}
	checkEvery = 24 * time.Hour
)

const maxDBSize = 512 << 20 // uncompressed; the city database is about 130 MB

// GeoStatus is what the instance admin page shows.
type GeoStatus struct {
	Mode      string      `json:"mode"` // download | env | off
	Databases []GeoDBInfo `json:"databases"`
	CheckedAt *time.Time  `json:"checkedAt,omitempty"`
	Error     string      `json:"error,omitempty"`
	Sources   []Source    `json:"sources"`
	Running   bool        `json:"running"`
}

type GeoDBInfo struct {
	Type  string    `json:"type"`
	Built time.Time `json:"built"`
}

var (
	stMu      sync.Mutex
	checkedAt time.Time
	lastErr   string
	running   bool
	wake      = make(chan struct{}, 1)
)

func mode() string {
	switch v := os.Getenv(envGeoIPDB); v {
	case "":
		return "download"
	case "off":
		return "off"
	default:
		return "env"
	}
}

// Status describes the geolocation databases in use.
func Status() GeoStatus {
	s := GeoStatus{Mode: mode(), Databases: []GeoDBInfo{}, Sources: Attribution()}
	if s.Sources == nil {
		s.Sources = []Source{}
	}
	withDBs(func(dbs []*maxminddb.Reader) {
		for _, db := range dbs {
			s.Databases = append(s.Databases, GeoDBInfo{db.Metadata.DatabaseType, time.Unix(int64(db.Metadata.BuildEpoch), 0).UTC()})
		}
	})
	stMu.Lock()
	defer stMu.Unlock()
	if !checkedAt.IsZero() {
		t := checkedAt
		s.CheckedAt = &t
	}
	s.Error, s.Running = lastErr, running
	return s
}

// CheckNow asks Run to look for a new edition right away. It reports false outside download mode.
func CheckNow() bool {
	if mode() != "download" {
		return false
	}
	select {
	case wake <- struct{}{}:
	default:
	}
	return true
}

// Run keeps the downloaded databases current until ctx ends (download mode only).
func Run(ctx context.Context, log *slog.Logger) {
	if mode() != "download" {
		return
	}
	dir := dataDir()
	if dir == "" {
		setResult(errors.New("no writable data directory (/var/lib/pulseward or the user cache directory)"))
		log.Warn("geoip: no writable data directory, geolocation is off")
		return
	}
	withDBs(func([]*maxminddb.Reader) {}) // settle the lazy load first, so it never replaces ours
	have := map[string]*maxminddb.Reader{}
	for _, ed := range editions {
		if db, err := maxminddb.Open(filepath.Join(dir, fileName(ed))); err == nil {
			have[ed] = db
		}
	}
	install(slices.Collect(maps.Values(have)))
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
		err := refresh(ctx, dir, time.Now().UTC(), have)
		setResult(err)
		if err != nil && ctx.Err() == nil {
			log.Warn("geoip: update failed", "err", err)
		}
		t.Reset(checkEvery)
	}
}

func setResult(err error) {
	stMu.Lock()
	defer stMu.Unlock()
	checkedAt, lastErr = time.Now(), ""
	if err != nil {
		lastErr = err.Error()
	}
}

func fileName(edition string) string { return "dbip-" + edition + "-lite.mmdb" }

// refresh downloads every edition older than now's month (the previous month's when this month's
// is not out yet and there is none) and installs the result. have maps edition to its open database.
func refresh(ctx context.Context, dir string, now time.Time, have map[string]*maxminddb.Reader) error {
	stMu.Lock()
	running = true
	stMu.Unlock()
	defer func() { stMu.Lock(); running = false; stMu.Unlock() }()

	month := now.Format("2006-01")
	var errs []error
	for _, ed := range editions {
		path := filepath.Join(dir, fileName(ed))
		cur := have[ed]
		if cur != nil && time.Unix(int64(cur.Metadata.BuildEpoch), 0).UTC().Format("2006-01") >= month {
			continue
		}
		db, err := download(ctx, path, ed, month)
		if errors.Is(err, errNotPublished) && cur == nil {
			db, err = download(ctx, path, ed, now.AddDate(0, 0, -now.Day()).Format("2006-01"))
		}
		if errors.Is(err, errNotPublished) {
			continue // this month's edition is not out yet; tomorrow's check gets it
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ed, err))
			continue
		}
		have[ed] = db
	}
	var dbs []*maxminddb.Reader
	for _, ed := range editions {
		if db := have[ed]; db != nil {
			dbs = append(dbs, db)
		}
	}
	install(dbs)
	return errors.Join(errs...)
}

var errNotPublished = errors.New("not published yet")

var httpClient = &http.Client{Timeout: 10 * time.Minute}

// download fetches one edition into path (via a temporary file, checked before it replaces path).
func download(ctx context.Context, path, edition, month string) (*maxminddb.Reader, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf(dbipURL, edition, month), nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, errors.New("download failed: cannot reach db-ip.com")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotPublished
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, errors.New("download is not gzip")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".geoip-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name()) // gone after the rename
	n, err := io.Copy(tmp, io.LimitReader(gz, maxDBSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}
	if n > maxDBSize {
		return nil, errors.New("download is larger than expected")
	}
	db, err := maxminddb.Open(tmp.Name())
	if err != nil {
		return nil, errors.New("downloaded file is not a valid database")
	}
	if err := os.Rename(tmp.Name(), path); err != nil { // the open reader keeps its file
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// dataDir is where downloaded databases live: the Docker image's volume, else the user cache.
// ponytail: no PULSEWARD_DATA_DIR; add one when a third place is needed.
func dataDir() string {
	var bases []string
	if _, err := os.Stat("/var/lib/pulseward"); err == nil {
		bases = append(bases, "/var/lib/pulseward")
	}
	if c, err := os.UserCacheDir(); err == nil {
		bases = append(bases, filepath.Join(c, "pulseward"))
	}
	for _, b := range bases {
		dir := filepath.Join(b, "geoip")
		if os.MkdirAll(dir, 0o755) != nil {
			continue
		}
		if f, err := os.CreateTemp(dir, ".probe-*"); err == nil {
			f.Close()
			os.Remove(f.Name())
			return dir
		}
	}
	return ""
}
