// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Releases through the Sentry release API, as sentry-cli (releases new/finalize/set-commits/
// deploys) and the bundler plugins use it; same keys and URL layout as upload.go. The key's
// project is the only project: projects, when sent, must name only it (else 403).
//
//	POST .../organizations/{org}/releases/            {version, projects?, url?, ref?, dateReleased?, commits?, refs?}
//	     -> 201 ReleaseInfo (200 when it already exists; url, ref and dateReleased are updated)
//	GET  .../organizations/{org}/releases/{version}/  -> ReleaseInfo, 404 for an unknown release (releases info)
//	PUT  .../organizations/{org}/releases/{version}/  {dateReleased?, url?, ref?, commits?, refs?, projects?}
//	     -> ReleaseInfo, 404 for an unknown release (finalize sends dateReleased)
//	POST .../organizations/{org}/releases/{version}/deploys/  {environment, name?, url?, dateStarted?, dateFinished?}
//	     -> 201 Deploy (creates the release if unknown; dateFinished defaults to now)
//	GET  .../organizations/{org}/releases/{version}/deploys/  -> Deploy[] newest first
//	GET  .../organizations/{org}/repos/                -> [] (no repository integrations: set-commits --auto finds none)
//
// commits (set-commits --local) replace the release's commits: id, repository, message,
// author_name, timestamp and the changed files (patch_set paths, for suspect commits: repos.go)
// are kept, author emails dropped; refs (--commit repo@sha) store the commit ID and repository only. A release created here has first_seen = its
// creation, so "resolve in next release" counts it like one first seen in an event.

const (
	maxCommits       = 1000
	maxCommitMessage = 4000 // runes
	maxCommitFiles   = 200  // per commit
	maxReleaseFiles  = 20000
	maxFilePath      = 1000
)

type commitIn struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Message    string `json:"message"`
	AuthorName string `json:"author_name"`
	Timestamp  string `json:"timestamp"`
	PatchSet   []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	} `json:"patch_set"`
}

type releaseIn struct {
	Version      string      `json:"version"`
	Projects     []string    `json:"projects"`
	URL          *string     `json:"url"`
	Ref          *string     `json:"ref"`
	DateReleased *time.Time  `json:"dateReleased"`
	Commits      *[]commitIn `json:"commits"`
	Refs         []struct {
		Repository string `json:"repository"`
		Commit     string `json:"commit"`
	} `json:"refs"`
}

// Deploy is a deploy of a release (Sentry API and ReleaseDetail).
type Deploy struct {
	ID           string     `json:"id"`
	Project      string     `json:"project,omitempty"` // read API only
	Environment  string     `json:"environment"`
	Name         string     `json:"name,omitempty"`
	URL          string     `json:"url,omitempty"`
	DateStarted  *time.Time `json:"dateStarted"`
	DateFinished time.Time  `json:"dateFinished"`
}

// Commit is a commit of a release (ReleaseDetail).
type Commit struct {
	Project    string     `json:"project"`
	ID         string     `json:"id"`
	Repository string     `json:"repository"`
	Message    string     `json:"message"`
	Author     string     `json:"author"`
	Timestamp  *time.Time `json:"timestamp"`
}

var errReleaseNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Release not found.")

func (m *Module) registerReleases(at func(method, path string, h kernel.HandlerFunc)) {
	at("POST", "/releases/{$}", m.createRelease)
	at("GET", "/releases/{version}/{$}", m.getRelease)
	at("PUT", "/releases/{version}/{$}", m.updateRelease)
	at("POST", "/releases/{version}/deploys/{$}", m.createDeploy)
	at("GET", "/releases/{version}/deploys/{$}", m.listDeploys)
	at("GET", "/repos/{$}", func(w http.ResponseWriter, r *http.Request) error {
		if err := orgMatches(r); err != nil {
			return err
		}
		kernel.WriteJSON(w, http.StatusOK, []any{})
		return nil
	})
}

// decodeSentry decodes a Sentry API body, ignoring fields this server does not use.
func decodeSentry(w http.ResponseWriter, r *http.Request, v any) error {
	defer kernel.BodyTimeout(w, r)()
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, kernel.MaxBody)).Decode(v); err != nil {
		return kernel.Errorf(http.StatusBadRequest, "bad_json", "Request body is not valid JSON: %v", err)
	}
	return nil
}

// checkVersion is Sentry's rule for release names, plus "latest" (a keyword of resolve and alert filters).
func checkVersion(v string) string {
	switch {
	case v == "":
		return "is required"
	case utf8.RuneCountInString(v) > 200:
		return "must be at most 200 characters"
	case v == "." || v == ".." || v == "latest" || strings.TrimSpace(v) == "":
		return "is not a valid release name"
	case strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) || r == '/' || r == '\\' }):
		return "must not contain control characters or slashes"
	}
	return ""
}

func keyProjectOnly(r *http.Request, projects []string) error {
	p := kernel.ProjectFrom(r.Context())
	if slices.ContainsFunc(projects, func(s string) bool { return s != p.Slug }) {
		return kernel.Errorf(http.StatusForbidden, "wrong_project", "This key can only manage releases of project %q.", p.Slug)
	}
	return nil
}

func (m *Module) createRelease(w http.ResponseWriter, r *http.Request) error {
	return m.saveRelease(w, r, true)
}

func (m *Module) getRelease(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	version := r.PathValue("version")
	if checkVersion(version) != "" {
		return errReleaseNotFound
	}
	info, err := m.releaseInfo(r.Context(), kernel.ProjectFrom(r.Context()), version)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, info)
	return nil
}

func (m *Module) updateRelease(w http.ResponseWriter, r *http.Request) error {
	return m.saveRelease(w, r, false)
}

func (m *Module) saveRelease(w http.ResponseWriter, r *http.Request, create bool) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	var in releaseIn
	if err := decodeSentry(w, r, &in); err != nil {
		return err
	}
	if !create {
		in.Version = r.PathValue("version")
	}
	if msg := checkVersion(in.Version); msg != "" {
		if !create {
			return errReleaseNotFound
		}
		return kernel.Invalid(map[string]string{"version": msg})
	}
	if err := keyProjectOnly(r, in.Projects); err != nil {
		return err
	}
	ctx, p := r.Context(), kernel.ProjectFrom(r.Context())
	status := http.StatusOK
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		if create {
			var inserted bool
			err = tx.QueryRow(ctx, `INSERT INTO errors.releases AS r (project_id, version, first_seen, last_seen, event_count, url, ref, date_released)
				VALUES ($1, $2, now(), now(), 0, COALESCE($3, ''), COALESCE($4, ''), $5)
				ON CONFLICT (project_id, version) DO UPDATE SET url = COALESCE($3, r.url), ref = COALESCE($4, r.ref),
					date_released = COALESCE($5, r.date_released)
				RETURNING old.version IS NULL`, p.ID, in.Version, in.URL, in.Ref, in.DateReleased).Scan(&inserted)
			if inserted {
				status = http.StatusCreated
			}
		} else {
			var one int
			err = tx.QueryRow(ctx, `UPDATE errors.releases SET url = COALESCE($3, url), ref = COALESCE($4, ref),
					date_released = COALESCE($5, date_released)
				WHERE project_id = $1 AND version = $2 RETURNING 1`, p.ID, in.Version, in.URL, in.Ref, in.DateReleased).Scan(&one)
			if stderrors.Is(err, pgx.ErrNoRows) {
				return errReleaseNotFound
			}
		}
		if err != nil {
			return fmt.Errorf("save release: %w", err)
		}
		return setCommits(ctx, tx, p.ID, in)
	})
	if err != nil {
		return err
	}
	info, err := m.releaseInfo(ctx, p, in.Version)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, status, info)
	return nil
}

// setCommits replaces the release's commits when in carries commits or refs.
func setCommits(ctx context.Context, tx pgx.Tx, projectID string, in releaseIn) error {
	if in.Commits == nil && len(in.Refs) == 0 {
		return nil
	}
	list := []commitIn{}
	if in.Commits != nil {
		list = *in.Commits
	}
	for _, ref := range in.Refs {
		list = append(list, commitIn{ID: ref.Commit, Repository: ref.Repository})
	}
	var ids, repos, msgs, authors []string
	var times []*time.Time
	var filePos []int32
	var filePaths, fileTypes []string
	for _, c := range list {
		if c.ID == "" || len(c.ID) > 200 || len(ids) == maxCommits {
			continue
		}
		var ts *time.Time
		if t, err := time.Parse(time.RFC3339, c.Timestamp); err == nil {
			ts = &t
		}
		ids, repos, msgs, authors = append(ids, c.ID), append(repos, cut(c.Repository, 200)), append(msgs, cut(c.Message, maxCommitMessage)),
			append(authors, cut(c.AuthorName, 200))
		times = append(times, ts)
		var seen []string
		for _, f := range c.PatchSet {
			path := strings.TrimPrefix(f.Path, "/")
			if path == "" || len(path) > maxFilePath || slices.Contains(seen, path) || len(seen) == maxCommitFiles || len(filePaths) == maxReleaseFiles {
				continue
			}
			typ := f.Type
			if typ != "A" && typ != "D" {
				typ = "M"
			}
			seen = append(seen, path)
			filePos, filePaths, fileTypes = append(filePos, int32(len(ids))), append(filePaths, path), append(fileTypes, typ)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM errors.release_commits WHERE project_id = $1 AND version = $2`, projectID, in.Version); err != nil {
		return fmt.Errorf("clear commits: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO errors.release_commits (project_id, version, position, commit_id, repository, message, author_name, timestamp)
		SELECT $1, $2, c.ord::int, c.id, c.repo, c.msg, c.author, c.ts
		FROM unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]) WITH ORDINALITY AS c(id, repo, msg, author, ts, ord)`,
		projectID, in.Version, ids, repos, msgs, authors, times); err != nil {
		return fmt.Errorf("store commits: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO errors.release_commit_files (project_id, version, position, path, type)
		SELECT $1, $2, f.pos, f.path, f.typ FROM unnest($3::int[], $4::text[], $5::text[]) AS f(pos, path, typ)`,
		projectID, in.Version, filePos, filePaths, fileTypes); err != nil {
		return fmt.Errorf("store commit files: %w", err)
	}
	return nil
}

// releaseInfo is Sentry's release representation, as sentry-cli reads it; errReleaseNotFound for
// an unknown version. lastEvent is the release's last event time, null before its first event.
func (m *Module) releaseInfo(ctx context.Context, p kernel.Project, version string) (map[string]any, error) {
	var created time.Time
	var released, lastEvent *time.Time
	var url, ref string
	var newGroups, commits, deploys int64
	if err := m.flushReleaseCounts(ctx); err != nil {
		m.deps.Log.Error("errors release counts", "err", err)
	}
	err := m.deps.Pool.QueryRow(ctx, `SELECT r.first_seen, r.date_released, r.url, r.ref, CASE WHEN r.event_count > 0 THEN r.last_seen END,
			(SELECT count(*) FROM errors.issues i WHERE i.project_id = r.project_id AND i.first_release = r.version),
			(SELECT count(*) FROM errors.release_commits c WHERE c.project_id = r.project_id AND c.version = r.version),
			(SELECT count(*) FROM errors.release_deploys d WHERE d.project_id = r.project_id AND d.version = r.version)
		FROM errors.releases r WHERE r.project_id = $1 AND r.version = $2`, p.ID, version).Scan(&created, &released, &url, &ref, &lastEvent,
		&newGroups, &commits, &deploys)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, errReleaseNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load release: %w", err)
	}
	created = created.UTC()
	for _, t := range []*time.Time{released, lastEvent} {
		if t != nil {
			*t = t.UTC()
		}
	}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	return map[string]any{"version": version, "shortVersion": version, "url": null(url), "ref": null(ref), "dateCreated": created,
		"dateReleased": released, "newGroups": newGroups, "commitCount": commits, "deployCount": deploys, "lastEvent": lastEvent,
		"status": "open", "lastCommit": nil, "lastDeploy": nil,
		"projects": []map[string]string{{"slug": p.Slug, "name": p.Name}}}, nil
}

func (m *Module) createDeploy(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	version := r.PathValue("version")
	if checkVersion(version) != "" {
		return errReleaseNotFound
	}
	var in struct {
		Environment  string     `json:"environment"`
		Name         string     `json:"name"`
		URL          string     `json:"url"`
		DateStarted  *time.Time `json:"dateStarted"`
		DateFinished *time.Time `json:"dateFinished"`
	}
	if err := decodeSentry(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	switch {
	case in.Environment == "":
		bad["environment"] = "is required"
	case len(in.Environment) > 64 || strings.ContainsAny(in.Environment, "/\n\r\t"):
		bad["environment"] = "must be at most 64 characters, without slashes or line breaks"
	}
	if utf8.RuneCountInString(in.Name) > 200 {
		bad["name"] = "must be at most 200 characters"
	}
	if len(in.URL) > 2000 {
		bad["url"] = "must be at most 2000 characters"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx, p := r.Context(), kernel.ProjectFrom(r.Context())
	d := Deploy{Environment: in.Environment, Name: in.Name, URL: in.URL, DateStarted: in.DateStarted, DateFinished: time.Now().UTC()}
	if in.DateFinished != nil {
		d.DateFinished = in.DateFinished.UTC()
	}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO errors.releases (project_id, version, first_seen, last_seen, event_count)
			VALUES ($1, $2, now(), now(), 0) ON CONFLICT DO NOTHING`, p.ID, version); err != nil {
			return fmt.Errorf("create release: %w", err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO errors.release_deploys (project_id, version, environment, name, url, date_started, date_finished)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id::text`, p.ID, version, d.Environment, d.Name, d.URL, d.DateStarted, d.DateFinished).Scan(&d.ID); err != nil {
			return fmt.Errorf("store deploy: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusCreated, d)
	return nil
}

func (m *Module) listDeploys(w http.ResponseWriter, r *http.Request) error {
	if err := orgMatches(r); err != nil {
		return err
	}
	ctx := r.Context()
	list, err := m.deploys(ctx, []string{kernel.ProjectFrom(ctx).ID}, r.PathValue("version"), 100)
	if err != nil {
		return err
	}
	for i := range list {
		list[i].Project = ""
	}
	kernel.WriteJSON(w, http.StatusOK, list)
	return nil
}

// deploys returns the newest deploys of version in the given projects (Project holds the project ID).
func (m *Module) deploys(ctx context.Context, projects []string, version string, limit int) ([]Deploy, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, project_id::text, environment, name, url, date_started, date_finished
		FROM errors.release_deploys WHERE project_id = ANY($1) AND version = $2 ORDER BY date_finished DESC, id DESC LIMIT $3`,
		projects, version, limit)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Deploy])
	if err != nil {
		return nil, fmt.Errorf("query deploys: %w", err)
	}
	return list, nil
}

// commits returns the commits of version in the given projects, as sent (Project holds the project ID).
func (m *Module) commits(ctx context.Context, projects []string, version string) ([]Commit, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT project_id::text, commit_id, repository, message, author_name, timestamp
		FROM errors.release_commits WHERE project_id = ANY($1) AND version = $2 ORDER BY project_id, position LIMIT 200`, projects, version)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Commit])
	if err != nil {
		return nil, fmt.Errorf("query commits: %w", err)
	}
	return list, nil
}

// Release event counts and last event times, buffered per (project, version) after each event's
// commit and flushed every second (runReleaseCounts) and before the release views read them. A crash
// loses at most the last second's counts; the release row itself is created in the event's
// transaction. ponytail: one map entry per release seen within a second, bounded by the ingest
// rate limit.
type releaseKey struct{ project, version string }

type releaseCount struct {
	n    int64
	last time.Time
}

var releaseCounts = struct {
	sync.Mutex
	m map[releaseKey]releaseCount
}{m: map[releaseKey]releaseCount{}}

func countRelease(projectID, version string, at time.Time) {
	releaseCounts.Lock()
	k := releaseKey{projectID, version}
	c := releaseCounts.m[k]
	c.n++
	if at.After(c.last) {
		c.last = at
	}
	releaseCounts.m[k] = c
	releaseCounts.Unlock()
}

// flushReleaseCounts writes the buffered counts; on failure they are put back.
func (m *Module) flushReleaseCounts(ctx context.Context) error {
	releaseCounts.Lock()
	buf := releaseCounts.m
	releaseCounts.m = map[releaseKey]releaseCount{}
	releaseCounts.Unlock()
	if len(buf) == 0 {
		return nil
	}
	var projects, versions []string
	var counts []int64
	var lasts []time.Time
	// Sorted, so concurrent flushes (the ticker, a release view) lock rows in the same order.
	keys := make([]releaseKey, 0, len(buf))
	for k := range buf {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b releaseKey) int {
		return cmp.Or(strings.Compare(a.project, b.project), strings.Compare(a.version, b.version))
	})
	for _, k := range keys {
		c := buf[k]
		projects, versions, counts, lasts = append(projects, k.project), append(versions, k.version), append(counts, c.n), append(lasts, c.last)
	}
	_, err := m.deps.Pool.Exec(ctx, `UPDATE errors.releases r SET event_count = r.event_count + c.n,
			last_seen = GREATEST(r.last_seen, c.last)
		FROM unnest($1::uuid[], $2::text[], $3::bigint[], $4::timestamptz[]) AS c(project_id, version, n, last)
		WHERE r.project_id = c.project_id AND r.version = c.version`, projects, versions, counts, lasts)
	if err != nil {
		releaseCounts.Lock()
		for k, c := range buf {
			o := releaseCounts.m[k]
			o.n += c.n
			if c.last.After(o.last) {
				o.last = c.last
			}
			releaseCounts.m[k] = o
		}
		releaseCounts.Unlock()
		return fmt.Errorf("flush release counts: %w", err)
	}
	return nil
}

func (m *Module) runReleaseCounts(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := m.flushReleaseCounts(context.WithoutCancel(ctx)); err != nil {
				m.deps.Log.Error("errors release counts", "err", err)
			}
			return
		case <-t.C:
		}
		if err := m.flushReleaseCounts(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("errors release counts", "err", err)
		}
	}
}
