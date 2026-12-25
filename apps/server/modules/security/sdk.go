// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// SDK version detection: the security SDK names itself in every platform request
// (X-Pulseward-SDK: @pulseward/security/<version>). Ingest records the versions per project, and
// the coverage and overview answers say when an app runs an older SDK than the one bundled with
// this server build, and which features it misses. HTTP integrations without the SDK send no
// header and show nothing.

// sdkLatest is the version of packages/security-sdk this build ships (TestSDKLatest keeps it equal
// to package.json, so bump both together).
const sdkLatest = "0.6.3"

// sdkFeatures: what an update brings, by the SDK version that introduced it (oldest first).
var sdkFeatures = []struct{ Since, Feature string }{
	{"0.4.0", "blocking by IP reputation"},
	{"0.4.0", "allowed countries"},
	{"0.4.0", "would-block reporting in monitor mode"},
	{"0.4.0", "rule severity set in the dashboard"},
	{"0.5.0", "blocking AI agents"},
	{"0.5.0", "rapid probing rule in the app"},
	{"0.6.0", "counting the requests each block refused"},
	{"0.6.1", "guarded paths that cannot be bypassed by spelling"},
	{"0.6.3", "refused scanner requests shown as blocked"},
}

const (
	sdkHeader      = "X-Pulseward-SDK"
	sdkPrefix      = "@pulseward/security/"
	sdkWindow      = 30 * 24 * time.Hour // versions are listed this long after they were last seen
	sdkActive      = 24 * time.Hour      // a version counts as running when seen this close to the newest sighting
	sdkSilent      = 10 * time.Minute    // an older version this far behind the newest sighting was replaced (the SDK fetches its policy every minute or so)
	sdkWriteLag    = time.Minute         // last_seen is written at most this often per project and version
	sdkMaxVersions = 20                  // distinct versions kept per project within the window
)

var semverRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})(-[0-9A-Za-z.-]{1,32})?$`)

// sdkVersion reads the header; "" for a missing or malformed value.
func sdkVersion(r *http.Request) string {
	v, ok := strings.CutPrefix(r.Header.Get(sdkHeader), sdkPrefix)
	if !ok || !semverRe.MatchString(v) {
		return ""
	}
	return v
}

// semverLess compares two valid versions (a pre-release sorts before its release; pre-release
// identifiers compare as text, enough for "-beta.1" < "-rc.1").
func semverLess(a, b string) bool {
	pa, pb := semverRe.FindStringSubmatch(a), semverRe.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	switch {
	case pa[4] == pb[4]:
		return false
	case pa[4] == "":
		return false
	case pb[4] == "":
		return true
	}
	return pa[4] < pb[4]
}

// sdkSeen throttles the writes in memory: project+version -> last write.
type sdkSeen struct {
	mu sync.Mutex
	at map[string]time.Time
}

// due reports whether the pair should be written now and marks it written.
func (s *sdkSeen) due(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.at[key]; ok && now.Sub(t) < sdkWriteLag {
		return false
	}
	if s.at == nil || len(s.at) >= 10000 { // ponytail: bounded by a reset; costs one extra write per pair
		s.at = map[string]time.Time{}
	}
	s.at[key] = now
	return true
}

// noteSDK records the request's SDK version for the project. Errors are logged, never returned:
// the version is a display hint and must not fail ingest or the policy fetch.
func (m *Module) noteSDK(ctx context.Context, r *http.Request, projectID string) {
	v := sdkVersion(r)
	if v == "" || !m.sdk.due(projectID+" "+v, time.Now()) {
		return
	}
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE security.sdk_versions SET last_seen = now() WHERE project_id = $1 AND version = $2`, projectID, v)
	if err == nil && tag.RowsAffected() == 0 {
		// A new version: drop the project's expired ones, then insert within the cap.
		_, err = m.deps.Pool.Exec(ctx, `WITH gone AS (
				DELETE FROM security.sdk_versions WHERE project_id = $1 AND last_seen < now() - $3::interval)
			INSERT INTO security.sdk_versions (project_id, version, last_seen)
			SELECT $1, $2, now() WHERE (SELECT count(*) FROM security.sdk_versions
				WHERE project_id = $1 AND last_seen >= now() - $3::interval) < $4
			ON CONFLICT (project_id, version) DO UPDATE SET last_seen = now()`,
			projectID, v, sdkWindow.String(), sdkMaxVersions)
	}
	if err != nil {
		m.deps.Log.Error("security: record sdk version", "project", projectID, "err", err)
	}
}

type sdkVersionSeen struct {
	Version  string    `json:"version"`
	LastSeen time.Time `json:"lastSeen"`
}

// sdkStatus: a project's SDK versions of the last 30 days (newest sighting first) and whether the
// app still runs an older SDK than this build's. Running is the oldest version still in use,
// Missing the features it lacks. While an update rolls out, Current is the up-to-date version that
// reports already, and ClearsAt (once the older ones went silent) when Outdated ends.
type sdkStatus struct {
	Versions []sdkVersionSeen `json:"versions"`
	Running  string           `json:"running"`
	Latest   string           `json:"latest"`
	Outdated bool             `json:"outdated"`
	Missing  []string         `json:"missing"`
	Current  string           `json:"current"`
	ClearsAt *time.Time       `json:"clearsAt"`
}

// sdkStatuses returns the status per project ID; projects that never sent the header are absent.
func (m *Module) sdkStatuses(ctx context.Context, ids []string) (map[string]*sdkStatus, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT project_id::text, version, last_seen FROM security.sdk_versions
		WHERE project_id = ANY($1) AND last_seen >= now() - $2::interval ORDER BY last_seen DESC`, ids, sdkWindow.String())
	out := map[string]*sdkStatus{}
	var pid string
	var v sdkVersionSeen
	_, err := pgx.ForEachRow(rows, []any{&pid, &v.Version, &v.LastSeen}, func() error {
		s := out[pid]
		if s == nil {
			s = &sdkStatus{Latest: sdkLatest, Missing: []string{}}
			out[pid] = s
		}
		s.Versions = append(s.Versions, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, s := range out {
		// ponytail: "running" = seen within a day of the newest sighting, so a version replaced by
		// an update stops counting after a day, while several instances on different versions all count.
		oldest := ""
		var lastOld time.Time // the newest sighting of any outdated version
		for _, v := range s.Versions {
			if s.Versions[0].LastSeen.Sub(v.LastSeen) > sdkActive {
				continue
			}
			if oldest == "" || semverLess(v.Version, oldest) {
				oldest = v.Version
			}
			if !semverLess(v.Version, sdkLatest) {
				if s.Current == "" || semverLess(s.Current, v.Version) {
					s.Current = v.Version
				}
			} else if v.LastSeen.After(lastOld) {
				lastOld = v.LastSeen
			}
		}
		s.Running, s.Outdated = oldest, semverLess(oldest, sdkLatest)
		if s.Outdated && s.Current != "" && s.Versions[0].LastSeen.Sub(lastOld) >= sdkSilent {
			at := lastOld.Add(sdkActive)
			s.ClearsAt = &at
		}
		for _, f := range sdkFeatures {
			if semverLess(oldest, f.Since) {
				s.Missing = append(s.Missing, f.Feature)
			}
		}
	}
	return out, nil
}

type outdatedSDK struct {
	Project string `json:"project"`
	sdkStatus
}

// outdatedSDKs lists the projects among ids (in kernel.ProjectsFrom order) whose SDK is outdated.
func (m *Module) outdatedSDKs(ctx context.Context, ids []string) ([]outdatedSDK, error) {
	all, err := m.sdkStatuses(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("sdk versions: %w", err)
	}
	out := []outdatedSDK{}
	for _, p := range kernel.ProjectsFrom(ctx) {
		if s := all[p.ID]; s != nil && s.Outdated {
			out = append(out, outdatedSDK{p.Slug, *s})
		}
	}
	return out, nil
}
