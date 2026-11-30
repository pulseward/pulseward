// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Repository links and suspect commits. A project names its source repository (GitHub, GitLab,
// Bitbucket or Gitea/Forgejo layout) and optionally a code mapping: a stack path starting with
// stackRoot has it replaced by sourceRoot. The event API then returns links of in-app frames to
// their file at the release's commit (else the default branch), and the release commits that
// touched those files (sentry-cli set-commits sends the changed files).
//
//	GET    /repository  -> {repository: Repository | null}                         errors.settings.manage
//	PUT    /repository  Repository -> {repository}, audit errors.repository.updated errors.settings.manage
//	DELETE /repository  -> 204, audit errors.repository.deleted                    errors.settings.manage

// Repository is a project's repository setting (types.ts mirrors it).
type Repository struct {
	URL           string `json:"url"`      // https://github.com/acme/web
	Provider      string `json:"provider"` // github | gitlab | bitbucket | gitea; "" on PUT = detected from the host
	DefaultBranch string `json:"defaultBranch"`
	StackRoot     string `json:"stackRoot"`  // stack path prefix to replace, e.g. /srv/app/
	SourceRoot    string `json:"sourceRoot"` // repository path it maps to, e.g. backend/
}

var (
	providers  = []string{"github", "gitlab", "bitbucket", "gitea"}
	branchRe   = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)
	commitIDRe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

func (m *Module) registerRepos(r *kernel.Router) {
	r.Project("GET", "/repository", "errors.settings.manage", m.getRepository)
	r.Project("PUT", "/repository", "errors.settings.manage", m.putRepository)
	r.Project("DELETE", "/repository", "errors.settings.manage", m.deleteRepository)
}

// repository returns the project's repository setting, nil without one.
func (m *Module) repository(ctx context.Context, projectID string) (*Repository, error) {
	var r Repository
	err := m.deps.Pool.QueryRow(ctx, `SELECT url, provider, default_branch, stack_root, source_root FROM errors.repositories WHERE project_id = $1`,
		projectID).Scan(&r.URL, &r.Provider, &r.DefaultBranch, &r.StackRoot, &r.SourceRoot)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load repository: %w", err)
	}
	return &r, nil
}

func (m *Module) getRepository(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.repository(r.Context(), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"repository": repo})
	return nil
}

// cleanRepository validates in and returns what to store.
func cleanRepository(in Repository) (Repository, map[string]string) {
	bad := map[string]string{}
	out := Repository{Provider: in.Provider, DefaultBranch: strings.TrimSpace(in.DefaultBranch),
		StackRoot: strings.TrimSpace(in.StackRoot), SourceRoot: strings.TrimSpace(in.SourceRoot)}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	switch {
	case strings.TrimSpace(in.URL) == "":
		bad["url"] = "is required"
	case err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(in.URL) > 500:
		bad["url"] = "must be the repository's https address, e.g. https://github.com/acme/web"
	case strings.Count(strings.Trim(u.Path, "/"), "/") < 1:
		bad["url"] = "must name the repository, e.g. https://github.com/acme/web"
	default:
		out.URL = "https://" + strings.ToLower(u.Host) + strings.TrimSuffix(strings.TrimRight(u.EscapedPath(), "/"), ".git")
	}
	if out.Provider == "" && out.URL != "" {
		out.Provider = detectProvider(u.Host)
	}
	if !slices.Contains(providers, out.Provider) {
		bad["provider"] = "must be github, gitlab, bitbucket or gitea"
	}
	if out.DefaultBranch == "" {
		out.DefaultBranch = "main"
	}
	if !branchRe.MatchString(out.DefaultBranch) || strings.Contains(out.DefaultBranch, "..") {
		bad["defaultBranch"] = "must be a branch name such as main"
	}
	for field, v := range map[string]string{"stackRoot": out.StackRoot, "sourceRoot": out.SourceRoot} {
		if len(v) > 500 || strings.ContainsFunc(v, unicode.IsControl) {
			bad[field] = "must be one line of at most 500 characters"
		}
	}
	return out, bad
}

func detectProvider(host string) string {
	host = strings.ToLower(host)
	switch {
	case host == "github.com" || strings.HasPrefix(host, "github."):
		return "github"
	case strings.Contains(host, "gitlab"):
		return "gitlab"
	case host == "bitbucket.org" || strings.Contains(host, "bitbucket"):
		return "bitbucket"
	}
	return "gitea" // Gitea, Forgejo, Codeberg
}

func (m *Module) putRepository(w http.ResponseWriter, r *http.Request) error {
	var in Repository
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	repo, bad := cleanRepository(in)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.repositories (project_id, url, provider, default_branch, stack_root, source_root)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (project_id) DO UPDATE SET url = $2, provider = $3, default_branch = $4,
			stack_root = $5, source_root = $6, updated_at = now()`,
		p.ID, repo.URL, repo.Provider, repo.DefaultBranch, repo.StackRoot, repo.SourceRoot); err != nil {
		return fmt.Errorf("save repository: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.repository.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"url": repo.URL, "provider": repo.Provider, "defaultBranch": repo.DefaultBranch,
			"stackRoot": repo.StackRoot, "sourceRoot": repo.SourceRoot}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"repository": repo})
	return nil
}

func (m *Module) deleteRepository(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var u string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM errors.repositories WHERE project_id = $1 RETURNING url`, p.ID).Scan(&u)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "This project has no repository.")
	}
	if err != nil {
		return fmt.Errorf("delete repository: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.repository.deleted", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"url": u}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// cleanPath turns a frame or root path into a relative slash path: no scheme (webpack:///,
// app:///, file://), no host of an http(s) URL, no query, no leading ./ or /.
func cleanPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if scheme, rest, ok := strings.Cut(p, "://"); ok && !strings.Contains(scheme, "/") {
		if scheme == "http" || scheme == "https" {
			_, rest, _ = strings.Cut(rest, "/")
		}
		p = rest
	}
	p, _, _ = strings.Cut(p, "?")
	for {
		switch {
		case strings.HasPrefix(p, "./"):
			p = p[2:]
		case strings.HasPrefix(p, "~/"):
			p = p[2:]
		case strings.HasPrefix(p, "/"):
			p = p[1:]
		default:
			return p
		}
	}
}

// repoPath maps a frame's path into the repository: cleaned, and with a code mapping (stackRoot)
// only when it starts with that root. "" when it cannot be in the repository.
func repoPath(repo *Repository, p string) string {
	p = cleanPath(p)
	if p == "" || strings.Contains(p, "node_modules/") || strings.ContainsAny(p, "<>") {
		return ""
	}
	if repo == nil {
		return p
	}
	if root := strings.Trim(cleanPath(repo.StackRoot), "/"); root != "" {
		rest, ok := strings.CutPrefix(p, root+"/")
		if !ok {
			return ""
		}
		p = rest
	}
	if src := strings.Trim(cleanPath(repo.SourceRoot), "/"); src != "" {
		p = src + "/" + p
	}
	return p
}

// framePaths returns the repository path of each in-app frame, keyed by the frame's own path
// (filename tried first, then absPath), as the dashboard looks it up.
func framePaths(repo *Repository, ev *Event) map[string]string {
	out := map[string]string{}
	add := func(st *Stacktrace) {
		if st == nil {
			return
		}
		for _, f := range st.Frames {
			if !f.InApp {
				continue
			}
			for _, cand := range []string{f.Filename, f.AbsPath} {
				if cand == "" {
					continue
				}
				if p := repoPath(repo, cand); p != "" {
					out[cand] = p
					break
				}
			}
		}
	}
	for _, ex := range ev.Exceptions {
		add(ex.Stacktrace)
	}
	for _, t := range ev.Threads {
		add(t.Stacktrace)
	}
	return out
}

// SourceLinks are the repository links of an event's in-app frames (event API).
type SourceLinks struct {
	Ref        string            `json:"ref"`        // the release's commit, else the default branch
	Commit     bool              `json:"commit"`     // Ref is a commit
	LineAnchor string            `json:"lineAnchor"` // appended with the line number: "#L" or "#lines-"
	Files      map[string]string `json:"files"`      // frame filename or absPath -> file URL
}

// fileURL is the address of path at ref in the repository's web UI.
func fileURL(repo *Repository, ref string, commit bool, path string) string {
	esc := func(s string) string {
		parts := strings.Split(s, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		return strings.Join(parts, "/")
	}
	at := esc(ref) + "/" + esc(path)
	switch repo.Provider {
	case "github":
		return repo.URL + "/blob/" + at
	case "gitlab":
		return repo.URL + "/-/blob/" + at
	case "bitbucket":
		return repo.URL + "/src/" + at
	}
	if commit {
		return repo.URL + "/src/commit/" + at
	}
	return repo.URL + "/src/branch/" + at
}

// sourceLinks builds the frame links of ev; ref is the release's commit ("" = default branch).
func sourceLinks(repo *Repository, ev *Event, ref string) *SourceLinks {
	if repo == nil {
		return nil
	}
	l := &SourceLinks{Ref: ref, Commit: ref != "", LineAnchor: "#L", Files: map[string]string{}}
	if repo.Provider == "bitbucket" {
		l.LineAnchor = "#lines-"
	}
	if ref == "" {
		l.Ref = repo.DefaultBranch
	}
	for frame, p := range framePaths(repo, ev) {
		l.Files[frame] = fileURL(repo, l.Ref, l.Commit, p)
	}
	return l
}

// SuspectCommits are the commits of the event's release that touched files of its in-app
// frames; without such a commit (or without changed files from set-commits) the release's
// first commits as sent, with Suspect false.
type SuspectCommits struct {
	Release string          `json:"release"`
	Suspect bool            `json:"suspect"`
	Total   int             `json:"total"` // commits of the release
	Commits []SuspectCommit `json:"commits"`
}

type SuspectCommit struct {
	ID         string     `json:"id"`
	Repository string     `json:"repository"`
	Message    string     `json:"message"`
	Author     string     `json:"author"`
	Timestamp  *time.Time `json:"timestamp"`
	Files      []string   `json:"files"` // changed files of the stack (suspects only)
}

const maxSuspects = 20

// touches reports whether a commit file and a frame's repository path are the same file: equal,
// or one ends with "/" + the other (a frame path relative to a subdirectory, or a mapping missing)
// when the shorter one has at least two segments, so a bare index.js never matches every index.js.
func touches(file, frame string) bool {
	if file == frame {
		return true
	}
	short, long := file, frame
	if len(short) > len(long) {
		short, long = long, short
	}
	return strings.Contains(short, "/") && strings.HasSuffix(long, "/"+short)
}

// eventCommits returns the event's source links and suspect commits (either nil when unknown).
func (m *Module) eventCommits(ctx context.Context, projectID string, ev *Event) (*SourceLinks, *SuspectCommits, error) {
	repo, err := m.repository(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	if ev.Release == "" {
		return sourceLinks(repo, ev, ""), nil, nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT c.commit_id, c.repository, c.message, c.author_name, c.timestamp,
			COALESCE((SELECT array_agg(f.path ORDER BY f.path) FROM errors.release_commit_files f
				WHERE f.project_id = c.project_id AND f.version = c.version AND f.position = c.position), '{}')
		FROM errors.release_commits c WHERE c.project_id = $1 AND c.version = $2 ORDER BY c.position`, projectID, ev.Release)
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SuspectCommit])
	if err != nil {
		return nil, nil, fmt.Errorf("query release commits: %w", err)
	}
	ref := ""
	if len(all) > 0 && commitIDRe.MatchString(all[0].ID) { // set-commits sends the newest commit first
		ref = all[0].ID
	}
	links := sourceLinks(repo, ev, ref)
	if len(all) == 0 {
		return links, nil, nil
	}
	frames := framePaths(repo, ev)
	s := &SuspectCommits{Release: ev.Release, Suspect: true, Total: len(all), Commits: []SuspectCommit{}}
	for _, c := range all {
		var hit []string
		for _, f := range c.Files {
			for _, p := range frames {
				if touches(f, p) {
					hit = append(hit, f)
					break
				}
			}
		}
		if len(hit) > 0 && len(s.Commits) < maxSuspects {
			c.Files = hit
			s.Commits = append(s.Commits, c)
		}
	}
	if len(s.Commits) == 0 {
		s.Suspect = false
		for _, c := range all[:min(len(all), maxSuspects)] {
			c.Files = []string{}
			s.Commits = append(s.Commits, c)
		}
	}
	return links, s, nil
}
