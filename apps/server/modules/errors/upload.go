// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1" //nolint:gosec // the Sentry chunk protocol names chunks and bundles by SHA-1
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Source map upload: the artifact bundle part of the Sentry API, as sentry-cli (2.x and 3.x) and
// the bundler plugins use it. Configure SENTRY_URL=<pulseward>/ingest/errors/sentry, an Errors upload
// key (kernel.KeyUpload; the public DSN ingest key is rejected) as SENTRY_AUTH_TOKEN, and the org
// and project slugs; sentry-cli appends /api/0/...
//
//	GET  .../organizations/{org}/chunk-upload/             -> chunk options
//	POST .../organizations/{org}/chunk-upload/             multipart parts "file" or "file_gzip",
//	                                                         filename = SHA-1 of the (uncompressed) chunk
//	POST .../organizations/{org}/artifactbundle/assemble/  {checksum, chunks, projects, version?, dist?}
//	     -> {state: ok | not_found | assembling | error, missingChunks, detail}
//
// The key's project is the only project: {org} must be its org (else 404) and projects must name
// only it (else 403). Assembling runs inside the request, one bundle at a time (others are told
// "assembling" and poll). Release files (the pre-artifact-bundle flow) are not supported: both
// sentry-cli versions use artifact bundles once the server accepts them.

const (
	sentryAPI        = "/sentry/api/0"
	chunkSize        = 8 << 20
	chunksPerRequest = 64
	maxChunkRequest  = 32 << 20
	maxBundle        = 100 << 20 // uploaded zip
	maxMapFile       = 64 << 20  // one source map, uncompressed
	maxBundleStored  = 256 << 20 // all source maps of one bundle, uncompressed
	maxBundleFiles   = 10000     // manifest entries
	projectQuota     = 1 << 30   // stored source maps and pending chunks per project, unless the org has the usage limit below
	chunkOrphanAge   = 24 * time.Hour
	rotateAfter      = 24 * time.Hour // a full project never loses a release with an upload younger than this
)

var (
	sha1Re       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	assembleSlot = make(chan struct{}, 1)
)

// sourceMapsLimit is the core/usage limit key an instance admin sets per org: source map bytes per project.
const sourceMapsLimit = "errors.sourcemaps"

func errQuota(quota int64) error {
	return kernel.Errorf(http.StatusRequestEntityTooLarge, "quota_exceeded",
		"Source map storage for this project is full (%d MiB), and deleting releases older than 24 hours would not make enough room. Delete bundles in Errors > Source maps or ask the instance admin for a higher limit.", quota>>20)
}

func (m *Module) registerUpload(r *kernel.Router) {
	// Bundler plugins accept SENTRY_URL=<origin>/ingest/errors/sentry; standalone sentry-cli only
	// accepts a server root and calls <origin>/api/0/..., so the routes exist under both.
	for _, api := range []string{"/ingest/errors" + sentryAPI, "/api/0"} {
		base := api + "/organizations/{org}"
		at := func(method, path string, h kernel.HandlerFunc) {
			if api == "/api/0" {
				r.UploadAt(method, base+path, kernel.BearerKey, h)
			} else {
				r.Upload(method, strings.TrimPrefix(base, "/ingest/errors")+path, kernel.BearerKey, h)
			}
		}
		at("GET", "/chunk-upload/{$}", m.chunkOptions)
		at("POST", "/chunk-upload/{$}", m.uploadChunks)
		at("POST", "/artifactbundle/assemble/{$}", m.assemble)
		m.registerReleases(at) // releases.go
	}
}

// orgMatches: the URL's org must be the key's org; anything else looks like a missing org.
func orgMatches(r *http.Request) error {
	if r.PathValue("org") != kernel.OrgFrom(r.Context()).Slug {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Organization not found for this key.")
	}
	return nil
}

func (m *Module) chunkOptions(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	// Absolute (the JS CLI behind the bundler plugins requires it): where the client reached us.
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"url":              scheme + "://" + r.Host + r.URL.EscapedPath(),
		"chunkSize":        chunkSize,
		"chunksPerRequest": chunksPerRequest,
		"maxFileSize":      maxBundle,
		"maxRequestSize":   maxChunkRequest,
		"concurrency":      4,
		"hashAlgorithm":    "sha1",
		"compression":      []string{"gzip"},
		// sentry-cli 2.x only chunk-uploads source maps with release_files listed, then prefers artifact bundles.
		"accept": []string{"release_files", "artifact_bundles", "artifact_bundles_v2"},
	})
	return nil
}

const usedSQL = `SELECT
	(SELECT coalesce(sum(octet_length(data)), 0) FROM errors.artifact_files WHERE project_id = $1) +
	(SELECT coalesce(sum(octet_length(data)), 0) FROM errors.upload_chunks WHERE project_id = $1)`

// usage is the project's stored source map bytes plus pending chunks, and its quota: the org's
// limit set by an instance admin, else projectQuota.
func (m *Module) usage(ctx context.Context, p kernel.Project) (used, quota int64, err error) {
	if err = m.deps.Pool.QueryRow(ctx, usedSQL, p.ID).Scan(&used); err != nil {
		return 0, 0, fmt.Errorf("source map usage: %w", err)
	}
	quota, ok, err := m.deps.Usage.Limit(ctx, p.OrgID, sourceMapsLimit)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		quota = projectQuota
	}
	return used, quota, nil
}

// makeRoom deletes the project's least recently used releases, each with all its bundles, until need
// more bytes fit into quota, and returns the bytes then in use. It spares release (the one being
// uploaded) and those with a recent upload (a build uploads several bundles); a bundle without a
// release counts as one. If all the others are not enough, it deletes nothing.
func (m *Module) makeRoom(ctx context.Context, p kernel.Project, need, quota int64, release string) (used int64, err error) {
	var ids, releases []string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// Parallel chunk uploads must not each delete releases for the same missing bytes.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('errors.sourcemaps:' || $1, 0))", p.ID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, usedSQL, p.ID).Scan(&used); err != nil {
			return err
		}
		left := used
		rows, _ := tx.Query(ctx, `SELECT array_agg(DISTINCT b.id::text), b.release, coalesce(sum(octet_length(f.data)), 0)
			FROM errors.artifact_bundles b LEFT JOIN errors.artifact_files f ON f.bundle_id = b.id
			WHERE b.project_id = $1 AND (b.release = '' OR b.release <> $2)
			GROUP BY b.release, CASE WHEN b.release = '' THEN b.id END
			HAVING max(b.created_at) < $3
			ORDER BY max(b.last_used_at), max(b.created_at)`, p.ID, release, time.Now().Add(-rotateAfter))
		var bundles []string
		var rel string
		var size int64
		if _, err := pgx.ForEachRow(rows, []any{&bundles, &rel, &size}, func() error {
			if left+need > quota && size > 0 {
				ids, releases, left = append(ids, bundles...), append(releases, rel), left-size
			}
			return nil
		}); err != nil {
			return err
		}
		if left+need > quota || len(ids) == 0 {
			ids = nil
			return nil
		}
		used = left
		_, err := tx.Exec(ctx, "DELETE FROM errors.artifact_bundles WHERE project_id = $1 AND id = ANY($2::uuid[])", p.ID, ids)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("source map rotation: %w", err)
	}
	if len(ids) > 0 {
		maps.dropProject(p.ID)
		m.deps.Log.Info("source map storage full, deleted the least recently used releases", "project", p.ID, "releases", releases, "bundles", len(ids))
	}
	return used, nil
}

func (m *Module) uploadChunks(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	r.Body = http.MaxBytesReader(w, r.Body, maxChunkRequest+1<<20) // + multipart overhead
	mr, err := r.MultipartReader()
	if err != nil {
		return kernel.Errorf(http.StatusBadRequest, "bad_body", "Expected a multipart body.")
	}
	used, quota, err := m.usage(ctx, proj)
	if err != nil {
		return err
	}
	for n := 0; ; n++ {
		part, err := mr.NextPart()
		if stderrors.Is(err, io.EOF) {
			break
		}
		var mbe *http.MaxBytesError
		if stderrors.As(err, &mbe) {
			return errTooLarge
		}
		if err != nil {
			return kernel.Errorf(http.StatusBadRequest, "bad_body", "Malformed multipart body.")
		}
		if n >= chunksPerRequest {
			return kernel.Errorf(http.StatusBadRequest, "too_many_chunks", "At most %d chunks per request.", chunksPerRequest)
		}
		data, err := readChunk(part)
		if err != nil {
			return err
		}
		sum := sha1.Sum(data) //nolint:gosec // protocol checksum
		if hex.EncodeToString(sum[:]) != part.FileName() {
			return kernel.Errorf(http.StatusBadRequest, "bad_checksum", "Chunk content does not match its SHA-1 name.")
		}
		if used+int64(len(data)) > quota {
			if used, err = m.makeRoom(ctx, proj, int64(len(data)), quota, ""); err != nil {
				return err
			}
		}
		if used += int64(len(data)); used > quota {
			return errQuota(quota)
		}
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.upload_chunks (project_id, checksum, data) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, proj.ID, part.FileName(), data); err != nil {
			return fmt.Errorf("store chunk: %w", err)
		}
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// readChunk reads one part ("file", or "file_gzip" gzip-compressed) of at most chunkSize bytes.
func readChunk(part *multipart.Part) ([]byte, error) {
	if !sha1Re.MatchString(part.FileName()) {
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_checksum", "Chunk file names must be their SHA-1 in hex.")
	}
	var rd io.Reader = part
	switch part.FormName() {
	case "file":
	case "file_gzip":
		gz, err := gzip.NewReader(part)
		if err != nil {
			return nil, errBadBody
		}
		rd = gz
	default:
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Unknown form field %q.", part.FormName())
	}
	data, err := readMax(rd, chunkSize)
	if stderrors.Is(err, errTooLarge) {
		return nil, err
	}
	if err != nil {
		return nil, errBadBody
	}
	return data, nil
}

type assembleResponse struct {
	State         string   `json:"state"`
	MissingChunks []string `json:"missingChunks"`
	Detail        *string  `json:"detail"`
}

func assembled(w http.ResponseWriter, state string, missing []string, detail string) error {
	res := assembleResponse{State: state, MissingChunks: missing}
	if res.MissingChunks == nil {
		res.MissingChunks = []string{}
	}
	if detail != "" {
		res.Detail = &detail
	}
	kernel.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (m *Module) assemble(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	var in struct {
		Checksum string   `json:"checksum"`
		Chunks   []string `json:"chunks"`
		Projects []string `json:"projects"`
		Version  string   `json:"version"`
		Dist     string   `json:"dist"`
	}
	// Not kernel.DecodeJSON: unknown fields from newer clients are ignored, not rejected.
	read := kernel.BodyTimeout(w, r)
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, kernel.MaxBody)).Decode(&in)
	read()
	if err != nil {
		return kernel.Errorf(http.StatusBadRequest, "bad_json", "Request body is not valid JSON: %v", err)
	}
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	if len(in.Projects) == 0 || slices.ContainsFunc(in.Projects, func(p string) bool { return p != proj.Slug }) {
		return kernel.Errorf(http.StatusForbidden, "wrong_project", "This key can only upload to project %q.", proj.Slug)
	}
	if !sha1Re.MatchString(in.Checksum) || len(in.Chunks) == 0 || len(in.Chunks) > maxBundle/chunkSize ||
		slices.ContainsFunc(in.Chunks, func(c string) bool { return !sha1Re.MatchString(c) }) {
		return kernel.Invalid(map[string]string{"chunks": "checksum and chunks must be SHA-1 hex, at most 100 MiB in total"})
	}
	if len(in.Version) > 250 || len(in.Dist) > 64 {
		return kernel.Invalid(map[string]string{"version": "release at most 250, dist at most 64 characters"})
	}
	// An old build deployed again is in use again.
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE errors.artifact_bundles SET last_used_at = now() WHERE project_id = $1 AND checksum = $2`,
		proj.ID, in.Checksum)
	if err != nil {
		return fmt.Errorf("find bundle: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return assembled(w, "ok", nil, "")
	}
	// Which chunks are here: checksums only, the data is loaded while holding the slot.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT checksum FROM errors.upload_chunks WHERE project_id = $1 AND checksum = ANY($2)`,
		proj.ID, in.Chunks)
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("find chunks: %w", err)
	}
	var missing []string
	for _, c := range in.Chunks {
		if !slices.Contains(present, c) && !slices.Contains(missing, c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return assembled(w, "not_found", missing, "")
	}
	select {
	case assembleSlot <- struct{}{}:
		defer func() { <-assembleSlot }()
	default:
		return assembled(w, "assembling", nil, "")
	}
	have := map[string][]byte{}
	var sum string
	var data []byte
	rows, _ = m.deps.Pool.Query(ctx, `SELECT checksum, data FROM errors.upload_chunks WHERE project_id = $1 AND checksum = ANY($2)`,
		proj.ID, in.Chunks)
	if _, err := pgx.ForEachRow(rows, []any{&sum, &data}, func() error { have[sum] = data; return nil }); err != nil {
		return fmt.Errorf("load chunks: %w", err)
	}
	var buf bytes.Buffer
	for _, c := range in.Chunks {
		d, ok := have[c]
		if !ok { // deleted meanwhile (assembled by a concurrent request, or cleaned up)
			return assembled(w, "not_found", []string{c}, "")
		}
		buf.Write(d)
	}
	have = nil // the chunks are in buf now
	if buf.Len() > maxBundle {
		return assembled(w, "error", nil, "bundle larger than 100 MiB")
	}
	if s := sha1.Sum(buf.Bytes()); hex.EncodeToString(s[:]) != in.Checksum { //nolint:gosec // protocol checksum
		return assembled(w, "error", nil, "bundle checksum does not match its chunks")
	}
	used, quota, err := m.usage(ctx, proj)
	if err != nil {
		return err
	}
	b, err := readBundle(buf.Bytes(), min(maxBundleStored, quota))
	if err != nil {
		return assembled(w, "error", nil, err.Error())
	}
	if in.Version != "" || in.Dist != "" {
		b.release, b.dist = in.Version, in.Dist
	}
	// The chunks are replaced by the stored maps: the maps may use what the chunks free up.
	if need := b.stored - int64(buf.Len()); used+need > quota {
		if used, err = m.makeRoom(ctx, proj, need, quota, b.release); err != nil {
			return err
		}
		if used+need > quota {
			return assembled(w, "error", nil, errBundleBudget.Error())
		}
	}
	if err := m.storeBundle(ctx, proj, in.Checksum, int64(buf.Len()), in.Chunks, b); err != nil {
		return err
	}
	return assembled(w, "ok", nil, "")
}

var errBundleBudget = stderrors.New("source maps exceed the space left in this project's quota (or 256 MiB per bundle)")

const maxFileURL = 2048 // indexed (artifact_files_url_idx)

type bundleFile struct {
	url, typ, debugID, sourcemap string
	data                         []byte // source maps only
}

type bundle struct {
	id, release, dist string
	files             []bundleFile
	stored            int64
}

// readBundle reads an artifact bundle: a zip (optionally behind symbolic's 8-byte "SYSB" header)
// with manifest.json {"files": {path: {type, url, headers}}, debug_id, release, dist, ...}. The
// source maps kept may total at most budget bytes (uncompressed), so a zip bomb stops early.
func readBundle(raw []byte, budget int64) (*bundle, error) {
	if bytes.HasPrefix(raw, []byte("SYSB")) && len(raw) >= 8 {
		raw = raw[8:]
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("bundle is not a zip archive: %w", err)
	}
	read := func(name string, limit int64) ([]byte, error) {
		f, err := zr.Open(name)
		if err != nil {
			return nil, fmt.Errorf("bundle: %s: %w", name, err)
		}
		defer f.Close()
		b, err := readMax(f, limit)
		if stderrors.Is(err, errTooLarge) {
			return nil, fmt.Errorf("bundle: %s is larger than %d MiB: %w", name, limit>>20, err)
		}
		if err != nil {
			return nil, fmt.Errorf("bundle: %s: %w", name, err)
		}
		return b, nil
	}
	mb, err := read("manifest.json", 16<<20)
	if err != nil {
		return nil, err
	}
	var man struct {
		Files map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"files"`
		DebugID string `json:"debug_id"`
		Release string `json:"release"`
		Dist    string `json:"dist"`
	}
	if err := json.Unmarshal(mb, &man); err != nil {
		return nil, fmt.Errorf("bundle: manifest.json: %w", err)
	}
	if len(man.Files) > maxBundleFiles {
		return nil, fmt.Errorf("bundle has more than %d files", maxBundleFiles)
	}
	b := &bundle{id: clip(man.DebugID), release: man.Release, dist: man.Dist}
	paths := make([]string, 0, len(man.Files))
	for p := range man.Files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		mf := man.Files[p]
		if mf.URL == "" || mf.Type == "" {
			continue
		}
		if len(mf.URL) > maxFileURL {
			return nil, fmt.Errorf("bundle: the URL of %s is longer than %d bytes", cutRunes(p, 200), maxFileURL)
		}
		f := bundleFile{url: clip(mf.URL), typ: clip(mf.Type)}
		for k, v := range mf.Headers {
			switch strings.ToLower(k) {
			case "debug-id":
				f.debugID = debugID(v)
			case "sourcemap", "x-sourcemap":
				f.sourcemap = clip(v)
			}
		}
		if f.typ == "source_map" {
			left := budget - b.stored
			if left <= 0 {
				return nil, errBundleBudget
			}
			if f.data, err = read(p, min(maxMapFile, left)); err != nil {
				if left < maxMapFile && stderrors.Is(err, errTooLarge) {
					return nil, errBundleBudget
				}
				return nil, err
			}
			b.stored += int64(len(f.data))
		}
		b.files = append(b.files, f)
	}
	if len(b.files) == 0 {
		return nil, stderrors.New("bundle has no files")
	}
	return b, nil
}

// storeBundle saves a bundle and its files and deletes the chunks it was assembled from.
func (m *Module) storeBundle(ctx context.Context, proj kernel.Project, checksum string, size int64, chunks []string, b *bundle) error {
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO errors.artifact_bundles (project_id, checksum, bundle_id, release, dist, size)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (project_id, checksum) DO NOTHING RETURNING id::text`,
			proj.ID, checksum, b.id, b.release, b.dist, size).Scan(&id)
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil // assembled concurrently
		}
		if err != nil {
			return fmt.Errorf("insert bundle: %w", err)
		}
		for _, f := range b.files {
			var dbgID *string
			if f.debugID != "" {
				dbgID = &f.debugID
			}
			if _, err := tx.Exec(ctx, `INSERT INTO errors.artifact_files (bundle_id, project_id, url, type, debug_id, sourcemap, data)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, proj.ID, f.url, f.typ, dbgID, f.sourcemap, f.data); err != nil {
				return fmt.Errorf("insert bundle file: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM errors.upload_chunks WHERE project_id = $1 AND checksum = ANY($2)`, proj.ID, chunks); err != nil {
			return fmt.Errorf("delete chunks: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	maps.dropProject(proj.ID)
	return nil
}

// retainSourcemaps deletes releases of which no bundle was used since cutoff (bundles without a
// release one by one) and chunks never assembled.
func (m *Module) retainSourcemaps(ctx context.Context, cutoff time.Time) (bundles, chunks int64, err error) {
	bundles, err = m.deleteBatches(ctx, `DELETE FROM errors.artifact_bundles WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.artifact_bundles b WHERE last_used_at < $1 AND NOT EXISTS (
			SELECT 1 FROM errors.artifact_bundles o WHERE b.release <> '' AND o.project_id = b.project_id
				AND o.release = b.release AND o.last_used_at >= $1) LIMIT $2))`, cutoff)
	if err != nil {
		return
	}
	chunks, err = m.deleteBatches(ctx, `DELETE FROM errors.upload_chunks WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.upload_chunks WHERE created_at < $1 LIMIT $2))`, time.Now().Add(-chunkOrphanAge))
	return
}

// runSourcemapRetention applies retainSourcemaps hourly.
func (m *Module) runSourcemapRetention(ctx context.Context) {
	t := time.NewTicker(retentionEvery)
	defer t.Stop()
	for {
		b, c, err := m.retainSourcemaps(ctx, time.Now().AddDate(0, 0, -m.retention.Get()))
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.deps.Log.Error("source map retention", "err", err)
		} else if b+c > 0 {
			m.deps.Log.Info("source map retention", "bundles", b, "chunks", c)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
