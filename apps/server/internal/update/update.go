// SPDX-License-Identifier: AGPL-3.0-only

// Package update asks GitHub once a day for the latest Pulseward release, so instance admins learn
// about new versions. It is the only outbound request to the Pulseward project: it carries the
// running version in its User-Agent and nothing else (no instance ID, no usage data). Off with
// PULSEWARD_UPDATE_CHECK=false; development builds (no release version) never ask.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/config"
)

const latestURL = "https://api.github.com/repos/pulseward/pulseward/releases/latest"

// Release is the newest published release.
type Release struct {
	Version string // without "v", e.g. "0.6.0"
	URL     string // its release notes
}

var latest atomic.Pointer[Release]

// Latest is the newest release seen by the last successful check, or nil.
func Latest() *Release { return latest.Load() }

// Enabled reports whether the check runs for this build and configuration.
func Enabled(version string) bool {
	return config.On("PULSEWARD_UPDATE_CHECK") && parse(version) != nil
}

// Run checks a few minutes after start and then every 24 hours (with jitter, so instances started
// together do not ask together) until ctx ends.
func Run(ctx context.Context, log *slog.Logger, version string) {
	if !Enabled(version) {
		log.Info("update check off", "version", version)
		return
	}
	log.Info("update check on", "url", latestURL)
	wait := time.Minute + rand.N(5*time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if r, err := fetch(ctx, latestURL, version); err != nil {
			log.Warn("update check failed", "err", err)
		} else {
			latest.Store(r)
		}
		wait = 24*time.Hour + rand.N(time.Hour)
	}
}

var client = &http.Client{Timeout: 15 * time.Second}

func fetch(ctx context.Context, url, version string) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "pulseward/"+version)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var body struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	v := strings.TrimPrefix(body.TagName, "v")
	if parse(v) == nil || !strings.HasPrefix(body.HTMLURL, "https://github.com/") {
		return nil, fmt.Errorf("unexpected release %q", body.TagName)
	}
	return &Release{Version: v, URL: body.HTMLURL}, nil
}

// Newer reports whether release version a is newer than b (both "X.Y.Z", optional "v").
func Newer(a, b string) bool {
	x, y := parse(a), parse(b)
	if x == nil || y == nil {
		return false
	}
	for i := range 3 {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// parse reads a release version "X.Y.Z" (optional "v"); anything else (dev, git describe output,
// pre-releases) is nil.
func parse(v string) []int {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return nil
	}
	n := make([]int, 3)
	for i, p := range parts {
		var err error
		if n[i], err = strconv.Atoi(p); err != nil || n[i] < 0 {
			return nil
		}
	}
	return n
}
