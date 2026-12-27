// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	permManage = "archive.settings.manage"
	maxFiles   = 200
	maxTests   = 20 // connection tests per organization and hour
)

// Where an organization archives to; persisted.
const (
	storageS3        = "s3"
	storageDirectory = "directory"
)

func (m *Module) Register(r *kernel.Router) error {
	if m.dir != "" && !filepath.IsAbs(m.dir) {
		return errors.New("PULSEWARD_ARCHIVE_DIR must be an absolute path")
	}
	r.Org("GET", "/archive", permManage, m.get)
	r.Org("PUT", "/archive", permManage, m.put)
	r.Org("DELETE", "/archive", permManage, m.remove)
	r.Org("POST", "/archive/test", permManage, m.test)
	r.Org("POST", "/archive/retry", permManage, m.retry)
	r.Org("GET", "/archive/files", permManage, m.files)
	return nil
}

// target is where an organization archives to, as the API shows it; the secret key is write-only.
// With the storage "directory" the fields of the bucket are empty.
type target struct {
	Storage      string     `json:"storage"`
	Endpoint     string     `json:"endpoint"`
	Region       string     `json:"region"`
	Bucket       string     `json:"bucket"`
	Prefix       string     `json:"prefix"`
	AccessKey    string     `json:"accessKey"`
	Kinds        []string   `json:"kinds"`
	FailingSince *time.Time `json:"failingSince"`
	sealed       string
}

// target returns kernel.ErrNotFound when the organization archives nothing.
func (m *Module) target(ctx context.Context, orgID string) (*target, error) {
	var t target
	err := m.deps.Pool.QueryRow(ctx, `SELECT storage, endpoint, region, bucket, prefix, access_key, kinds, failing_since, secret FROM archive.targets WHERE org_id = $1`, orgID).
		Scan(&t.Storage, &t.Endpoint, &t.Region, &t.Bucket, &t.Prefix, &t.AccessKey, &t.Kinds, &t.FailingSince, &t.sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, kernel.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("archive target: %w", err)
	}
	return &t, nil
}

var (
	bucketRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,61}[a-zA-Z0-9]$`)
	regionRe = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	prefixRe = regexp.MustCompile(`^([a-zA-Z0-9_-][a-zA-Z0-9._-]*(/[a-zA-Z0-9_-][a-zA-Z0-9._-]*)*)?$`)
	accessRe = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)
	pathRe   = regexp.MustCompile(`^(/[a-zA-Z0-9_-]+)*$`)
)

// session refuses API tokens: the destination decides where all of an organization's data goes.
func session(r *http.Request) error {
	if p, _ := kernel.PrincipalFrom(r.Context()); p.TokenID != "" {
		return kernel.Errorf(http.StatusForbidden, "token_not_allowed", "API tokens cannot change the archive. Sign in to the dashboard.")
	}
	return nil
}

// decode reads and validates {storage, endpoint, region, bucket, prefix, accessKey, secretKey?, kinds};
// the storage "directory" needs only kinds. An
// empty secretKey keeps the stored one, but only for the same endpoint, bucket and access key: a
// stored secret never follows to another destination.
func (m *Module) decode(w http.ResponseWriter, r *http.Request) (*target, *target, error) {
	if err := session(r); err != nil {
		return nil, nil, err
	}
	var in struct {
		target
		SecretKey string `json:"secretKey"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return nil, nil, err
	}
	t := &in.target
	fields := map[string]string{}
	t.Kinds = slices.Compact(slices.Sorted(slices.Values(t.Kinds)))
	known := m.kinds()
	for _, k := range t.Kinds {
		if !slices.ContainsFunc(known, func(x kind) bool { return x.key == k }) {
			fields["kinds"] = "names unknown data"
		}
	}
	if len(t.Kinds) == 0 {
		fields["kinds"] = "choose at least one"
	}
	org := kernel.OrgFrom(r.Context())
	old, err := m.target(r.Context(), org.ID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, nil, err
	}
	switch t.Storage {
	case storageS3:
		if err := m.checkBucket(org.ID, t, old, in.SecretKey, fields); err != nil {
			return nil, nil, err
		}
	case storageDirectory:
		*t = target{Storage: storageDirectory, Kinds: t.Kinds}
		if m.dir == "" {
			fields["storage"] = "this server has no archive directory"
		}
	default:
		fields["storage"] = "must be s3 or directory"
	}
	if len(fields) > 0 {
		return nil, nil, kernel.Invalid(fields)
	}
	return t, old, nil
}

// checkBucket validates the fields of an S3 bucket into fields and seals its secret key.
func (m *Module) checkBucket(orgID string, t, old *target, secretKey string, fields map[string]string) error {
	t.Endpoint, t.Prefix = strings.TrimRight(strings.TrimSpace(t.Endpoint), "/"), strings.Trim(strings.TrimSpace(t.Prefix), "/")
	t.Region, t.Bucket, t.AccessKey, secretKey = strings.TrimSpace(t.Region), strings.TrimSpace(t.Bucket), strings.TrimSpace(t.AccessKey), strings.TrimSpace(secretKey)
	if u, err := url.Parse(t.Endpoint); err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !pathRe.MatchString(u.Path) || len(t.Endpoint) > 300 {
		fields["endpoint"] = "must be a URL like https://s3.eu-central-1.amazonaws.com"
	} else if u.Scheme != "https" && !(m.allowPrivate && u.Scheme == "http") {
		fields["endpoint"] = "must start with https://"
	} else if err := safehttp.CheckURL(t.Endpoint); err != nil && !m.allowPrivate {
		fields["endpoint"] = err.Error()
	}
	if t.Region == "" {
		t.Region = "us-east-1" // what stores without regions expect
	}
	if !regionRe.MatchString(t.Region) {
		fields["region"] = "must be a region like eu-central-1"
	}
	if !bucketRe.MatchString(t.Bucket) || strings.Contains(t.Bucket, "..") {
		fields["bucket"] = "must be the name of a bucket"
	}
	if len(t.Prefix) > 200 || !prefixRe.MatchString(t.Prefix) {
		fields["prefix"] = "may have letters, digits, - _ . and / (at most 200)"
	}
	if !accessRe.MatchString(t.AccessKey) || strings.ContainsAny(t.AccessKey, "/,") {
		fields["accessKey"] = "is required"
	}
	had := old != nil && old.Storage == storageS3
	same := had && old.Endpoint == t.Endpoint && old.Bucket == t.Bucket && old.AccessKey == t.AccessKey
	switch {
	case len(secretKey) > 500:
		fields["secretKey"] = "is too long"
	case secretKey != "":
		var err error
		if t.sealed, err = m.seal(orgID, secretKey); err != nil {
			return err
		}
	case same:
		t.sealed = old.sealed
	case had:
		fields["secretKey"] = "enter it again for another endpoint, bucket or access key"
	default:
		fields["secretKey"] = "is required"
	}
	return nil
}

// shown leaves out what waits for an archive (or a kind of data) that was turned off.
const shown = `(f.status <> 'pending' OR EXISTS (SELECT 1 FROM archive.targets t WHERE t.org_id = f.org_id AND f.kind = ANY(t.kinds)))`

// get: GET /orgs/{org}/archive {target: null or {...}, directory, kinds: [{key, label, daily}], stats};
// directory: this server offers one.
func (m *Module) get(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	t, err := m.target(ctx, org.ID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	type kindJSON struct {
		Key   string `json:"key"`
		Label string `json:"label"`
		Daily bool   `json:"daily"` // copied the night after; else when the retention ends
	}
	kinds := []kindJSON{}
	for _, k := range m.kinds() {
		kinds = append(kinds, kindJSON{k.key, k.Label, k.Since != nil})
	}
	var stats struct {
		Files   int64      `json:"files"`
		Bytes   int64      `json:"bytes"`
		Pending int64      `json:"pending"`
		Missed  int64      `json:"missed"`
		Last    *time.Time `json:"last"`
	}
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'done'), coalesce(sum(bytes), 0)::bigint, count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'missed'), max(finished_at) FILTER (WHERE status = 'done')
		FROM archive.files f WHERE org_id = $1 AND `+shown, org.ID).Scan(&stats.Files, &stats.Bytes, &stats.Pending, &stats.Missed, &stats.Last); err != nil {
		return fmt.Errorf("archive stats: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"target": t, "directory": m.dir != "", "kinds": kinds, "stats": stats})
	return nil
}

// put: PUT /orgs/{org}/archive saves the storage and what goes there. Uploads that failed start again.
func (m *Module) put(w http.ResponseWriter, r *http.Request) error {
	t, old, err := m.decode(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO archive.targets (org_id, storage, endpoint, region, bucket, prefix, access_key, secret, kinds)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (org_id) DO UPDATE SET storage = EXCLUDED.storage, endpoint = EXCLUDED.endpoint, region = EXCLUDED.region,
				bucket = EXCLUDED.bucket, prefix = EXCLUDED.prefix, access_key = EXCLUDED.access_key, secret = EXCLUDED.secret,
				kinds = EXCLUDED.kinds, failures = 0, failing_since = NULL, updated_at = now()`,
			org.ID, t.Storage, t.Endpoint, t.Region, t.Bucket, t.Prefix, t.AccessKey, t.sealed, t.Kinds); err != nil {
			return err
		}
		return retryPending(ctx, tx, org.ID)
	})
	if err != nil {
		return fmt.Errorf("save archive: %w", err)
	}
	meta := map[string]any{"storage": t.Storage, "endpoint": t.Endpoint, "bucket": t.Bucket, "prefix": t.Prefix, "kinds": t.Kinds}
	if old != nil {
		meta["previousStorage"], meta["previousEndpoint"], meta["previousBucket"], meta["previousKinds"] = old.Storage, old.Endpoint, old.Bucket, old.Kinds
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "archive.target.saved", OrgID: org.ID, TargetType: "org", TargetID: org.ID, Meta: meta})
	if err := m.plan(ctx, time.Now(), org.ID); err != nil {
		m.deps.Log.Error("archive plan", "err", err) // Run plans again within the hour
	}
	m.kick()
	return m.get(w, r)
}

// remove: DELETE /orgs/{org}/archive stops archiving. Files already written stay.
func (m *Module) remove(w http.ResponseWriter, r *http.Request) error {
	if err := session(r); err != nil {
		return err
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	old, err := m.target(ctx, org.ID)
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "This organization has no archive.")
	}
	if err != nil {
		return err
	}
	// What was waiting keeps its rows: starting again must not extend how long data is held.
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM archive.targets WHERE org_id = $1`, org.ID); err != nil {
		return fmt.Errorf("remove archive: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "archive.target.deleted", OrgID: org.ID, TargetType: "org", TargetID: org.ID,
		Meta: map[string]any{"storage": old.Storage, "endpoint": old.Endpoint, "bucket": old.Bucket}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// test: POST /orgs/{org}/archive/test with put's body writes a small file, without saving anything: {ok, error?, key}.
func (m *Module) test(w http.ResponseWriter, r *http.Request) error {
	t, _, err := m.decode(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	if !m.tests.Allow(org.ID, maxTests, time.Hour) {
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many connection tests, try again later.")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	key := t.object(org) + "connection-test.txt"
	out := map[string]any{"ok": true, "key": key}
	if _, _, err := m.writeFile(ctx, org, t, key, 0, func(w io.Writer) (int64, error) {
		_, err := io.WriteString(w, "Pulseward can write here.\n")
		return 1, err
	}); err != nil {
		var up *errUpload
		if !errors.As(err, &up) {
			return err
		}
		out["ok"], out["error"] = false, clip(err.Error())
	}
	m.deps.Audit.Record(r.Context(), kernel.AuditEvent{Action: "archive.target.tested", OrgID: org.ID, TargetType: "org", TargetID: org.ID,
		Meta: map[string]any{"storage": t.Storage, "endpoint": t.Endpoint, "bucket": t.Bucket, "ok": out["ok"]}})
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

func retryPending(ctx context.Context, tx pgx.Tx, orgID string) error {
	_, err := tx.Exec(ctx, `UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1 AND status = 'pending'`, orgID)
	return err
}

// retry: POST /orgs/{org}/archive/retry tries failed uploads again now.
func (m *Module) retry(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error { return retryPending(ctx, tx, kernel.OrgFrom(ctx).ID) }); err != nil {
		return fmt.Errorf("retry archive: %w", err)
	}
	m.kick()
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// files: GET /orgs/{org}/archive/files - the newest maxFiles days with their outcome; days without data are left out.
func (m *Module) files(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	_, projects, err := m.ten.OrgByID(ctx, org.ID)
	if err != nil {
		return err
	}
	type fileJSON struct {
		ID         string     `json:"id"`
		Day        string     `json:"day"`
		Kind       string     `json:"kind"`
		Project    *string    `json:"project"` // slug
		Status     string     `json:"status"`
		Key        string     `json:"key"`
		Rows       int64      `json:"rows"`
		Bytes      int64      `json:"bytes"`
		Error      string     `json:"error"`
		NextTry    time.Time  `json:"nextTry"`
		Running    bool       `json:"running"`
		FinishedAt *time.Time `json:"finishedAt"`
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, to_char(day, 'YYYY-MM-DD'), kind, project_id::text, status, object_key, row_count, bytes, last_error, next_attempt_at, coalesce(claimed_until > now(), false) AND status = 'pending', finished_at
		FROM archive.files f WHERE org_id = $1 AND status <> 'empty' AND `+shown+`
		ORDER BY (status = 'pending' AND last_error <> '') DESC, coalesce(finished_at, due_at) DESC, day DESC LIMIT $2`, org.ID, maxFiles+1)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[fileJSON])
	if err != nil {
		return fmt.Errorf("archive files: %w", err)
	}
	truncated := len(list) > maxFiles
	list = list[:min(len(list), maxFiles)]
	for i, f := range list {
		if f.Project == nil {
			continue
		}
		if k := slices.IndexFunc(projects, func(p kernel.Project) bool { return p.ID == *f.Project }); k >= 0 {
			list[i].Project = &projects[k].Slug
		}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"files": list, "truncated": truncated})
	return nil
}
