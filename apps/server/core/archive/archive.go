// SPDX-License-Identifier: AGPL-3.0-only

// Package archive is the core archive module: it copies an organization's data to an S3 bucket of
// its own or to a directory of the server, one gzipped JSON Lines file per UTC day. What can be archived comes from the modules
// (kernel.Archiver): data of the organization (the audit log) is copied the night after each day,
// data of a project (Observe) when its retention is about to delete the day, because until then late
// data may still arrive. The module asks Held before it deletes; Held schedules the upload and says
// no until it is done or given up, since a broken bucket must not fill the disk for everyone.
package archive

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	pollEvery   = time.Minute
	planEvery   = time.Hour
	workers     = 3             // uploads at a time per instance, one per organization
	fileTimeout = 6 * time.Hour // one file
	lease       = fileTimeout + 5*time.Minute
	settle      = 15 * time.Minute // after midnight, until a day of the organization's data is complete
	giveUp      = 7 * 24 * time.Hour
	minHold     = 24 * time.Hour // also with a bucket broken for longer: it may be back
	maxHold     = 2 * giveUp     // whatever the reason: held data costs everyone's disk
	warmUp      = time.Hour      // after the start, before anything is given up: the server may have been off for days
	notifyAfter = 3              // failures in a row
	keepFiles   = 400            // days the outcome of a project's file is kept
)

// tenants is what archive needs of core/tenancy (wired in cmd/pulseward).
type tenants interface {
	OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error)
	MembersSince(ctx context.Context, orgID string) (map[string]time.Time, error)
	UserCan(ctx context.Context, userID, perm string, org kernel.Org, project *kernel.Project) (bool, error)
}

type Module struct {
	deps         kernel.Deps
	ten          tenants
	modules      []kernel.Module
	client       *http.Client
	allowPrivate bool
	dir          string       // PULSEWARD_ARCHIVE_DIR; empty: only S3
	hung         atomic.Int32 // operations blocked on an unreachable directory
	key          []byte       // seals the secret keys; nil without PULSEWARD_SECRET_KEY
	tests        *ratelimit.Window
	wake         chan struct{}

	started time.Time

	mu   sync.Mutex
	busy map[string]bool // organizations with an upload running here

	projMu   sync.Mutex
	projects map[string][]kernel.Project // by organization, since projAt; for Held
	projAt   time.Time
}

// New reads PULSEWARD_ARCHIVE_ALLOW_PRIVATE (true also lets buckets be on private addresses and http)
// and PULSEWARD_ARCHIVE_DIR (a directory organizations may archive to).
func New(deps kernel.Deps) *Module {
	private := os.Getenv("PULSEWARD_ARCHIVE_ALLOW_PRIVATE") == "true"
	m := &Module{deps: deps, started: time.Now(), allowPrivate: private, dir: os.Getenv("PULSEWARD_ARCHIVE_DIR"), tests: ratelimit.NewWindow(), wake: make(chan struct{}, 1), busy: map[string]bool{},
		client: safehttp.New(safehttp.Options{AllowPrivate: private, Timeout: putTimeout})}
	// Read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		h := hmac.New(sha256.New, master)
		h.Write([]byte("pulseward/archive/secret-key"))
		m.key = h.Sum(nil)
	}
	return m
}

// SetTenancy wires core/tenancy; called once at startup.
func (m *Module) SetTenancy(t tenants) { m.ten = t }

// SetModules hands over the registered modules, for what they can archive (kernel.Archiver).
func (m *Module) SetModules(mods []kernel.Module) { m.modules = mods }

func (*Module) Info() kernel.Info { return kernel.Info{ID: "archive", Label: "Archive", Core: true} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{{Key: permManage, Label: "Archive the organization's data", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
		Sensitive: "Sends the audit log and the data of every project to the storage it names"}}
}

func (m *Module) gcm() (cipher.AEAD, error) {
	if m.key == nil {
		return nil, errors.New("PULSEWARD_SECRET_KEY is not set")
	}
	block, err := aes.NewCipher(m.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// seal binds the secret to its organization.
func (m *Module) seal(orgID, plain string) (string, error) {
	g, err := m.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), []byte(orgID))), nil
}

func (m *Module) open(orgID, sealed string) (string, error) {
	g, err := m.gcm()
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(b) < g.NonceSize() {
		return "", errors.New("invalid sealed secret")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], []byte(orgID))
	return string(plain), err
}

// kind is what can be archived; key is "<module>.<kind>".
type kind struct {
	kernel.ArchiveKind
	key, module string
	from        kernel.Archiver
}

func (m *Module) kinds() []kind {
	var out []kind
	for _, mod := range m.modules {
		if a, ok := mod.(kernel.Archiver); ok {
			for _, k := range a.ArchiveKinds() {
				out = append(out, kind{k, mod.Info().ID + "." + k.ID, mod.Info().ID, a})
			}
		}
	}
	return out
}

// Held implements kernel.Archive.
func (m *Module) Held(ctx context.Context, module string, day time.Time, projects []string) ([]string, error) {
	var kinds []string
	for _, k := range m.kinds() {
		if k.module == module && k.Since == nil {
			kinds = append(kinds, k.key)
		}
	}
	type target struct {
		Org     string
		Kinds   []string
		Failing *time.Time
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT org_id::text, kinds, failing_since FROM archive.targets WHERE kinds && $1::text[]`, kinds)
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return nil, fmt.Errorf("archive targets: %w", err)
	}
	var held []string
	for _, t := range targets {
		all, err := m.projectsOf(ctx, t.Org)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, p := range all {
			if projects == nil || slices.Contains(projects, p.ID) {
				ids = append(ids, p.ID)
			}
		}
		want := slices.DeleteFunc(slices.Clone(t.Kinds), func(k string) bool { return !slices.Contains(kinds, k) })
		if len(ids) == 0 {
			continue
		}
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO archive.files (org_id, project_id, kind, day)
			SELECT $1::uuid, p, k, $4::date FROM unnest($2::uuid[]) p, unnest($3::text[]) k
			WHERE NOT EXISTS (SELECT 1 FROM archive.files f WHERE f.org_id = $1 AND f.project_id = p AND f.kind = k AND f.day = $4)
			ON CONFLICT DO NOTHING`, t.Org, ids, want, day); err != nil {
			// Not a reason to stop here: on a full disk only deleting what was given up frees space.
			m.deps.Log.Error("archive schedule", "org", t.Org, "err", err)
			held = append(held, ids...)
			continue
		}
		m.kick()
		rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, project_id::text, due_at, attempts FROM archive.files
			WHERE org_id = $1 AND project_id = ANY($2::uuid[]) AND kind = ANY($3) AND day = $4 AND status = 'pending'`, t.Org, ids, want, day)
		var id, project string
		var due time.Time
		var attempts int
		var missed []string
		if _, err := pgx.ForEachRow(rows, []any{&id, &project, &due, &attempts}, func() error {
			waited := time.Since(due)
			broken := t.Failing != nil && time.Since(*t.Failing) > giveUp
			if time.Since(m.started) > warmUp && (waited > minHold && broken || waited > giveUp && attempts >= 10 || waited > maxHold) {
				missed = append(missed, id)
			} else if !slices.Contains(held, project) {
				held = append(held, project)
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("archive files: %w", err)
		}
		if len(missed) > 0 {
			m.deps.Log.Error("archive given up, the data is deleted without a copy", "org", t.Org, "module", module, "day", day.Format(time.DateOnly), "files", len(missed))
			if _, err := m.deps.Pool.Exec(ctx, `UPDATE archive.files SET status = 'missed', finished_at = now() WHERE id = ANY($1::uuid[]) AND status = 'pending'`, missed); err != nil {
				m.deps.Log.Error("archive missed", "org", t.Org, "err", err)
			}
			m.notify(ctx, t.Org, "missed", "Data was deleted without being archived",
				"Uploads kept failing for "+day.Format(time.DateOnly)+", so its data was deleted without a copy. Check the archive's storage.")
		}
	}
	return held, nil
}

// projectsOf remembers the projects for a minute: retention asks Held about many days in a row, and
// every call goes through all organizations with an archive.
func (m *Module) projectsOf(ctx context.Context, orgID string) ([]kernel.Project, error) {
	m.projMu.Lock()
	defer m.projMu.Unlock()
	if time.Since(m.projAt) > time.Minute {
		m.projects, m.projAt = map[string][]kernel.Project{}, time.Now()
	}
	if ps, ok := m.projects[orgID]; ok {
		return ps, nil
	}
	_, ps, err := m.ten.OrgByID(ctx, orgID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, err
	}
	m.projects[orgID] = ps
	return ps, nil
}

func (m *Module) kick() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run implements kernel.Runner: it schedules the days of the organizations' own data and uploads what is due.
func (m *Module) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, workers)
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	var planned time.Time
	for {
		if time.Since(planned) >= planEvery {
			if err := m.plan(ctx, time.Now(), ""); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("archive plan", "err", err)
			}
			planned = time.Now()
		}
		for free := true; free; {
			select {
			case slots <- struct{}{}:
			default:
				free = false
				continue
			}
			j, err := m.claim(ctx)
			if err != nil || j == nil {
				if err != nil && ctx.Err() == nil {
					m.deps.Log.Error("archive claim", "err", err)
				}
				<-slots
				break
			}
			wg.Go(func() {
				defer func() {
					m.mu.Lock()
					delete(m.busy, j.Org)
					m.mu.Unlock()
					<-slots
					m.kick()
				}()
				m.process(ctx, j)
			})
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-m.wake:
		}
	}
}

// plan schedules the finished days of the organizations' own data (orgID "" = all), back to the oldest.
func (m *Module) plan(ctx context.Context, now time.Time, orgID string) error {
	last := now.UTC().Add(-settle).AddDate(0, 0, -1).Format(time.DateOnly)
	for _, k := range m.kinds() {
		if k.Since == nil {
			continue
		}
		rows, _ := m.deps.Pool.Query(ctx, `SELECT org_id::text FROM archive.targets WHERE $1 = ANY(kinds) AND ($2 = '' OR org_id::text = $2)`, k.key, orgID)
		orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("archive targets: %w", err)
		}
		for _, org := range orgs {
			since, err := k.Since(ctx, org)
			if err != nil {
				return err
			}
			if since.IsZero() {
				continue
			}
			if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO archive.files (org_id, kind, day)
				SELECT $1, $2, d::date FROM generate_series($3::date::timestamp, $4::date::timestamp, interval '1 day') d
				ON CONFLICT DO NOTHING`, org, k.key, since.UTC().Format(time.DateOnly), last); err != nil {
				return fmt.Errorf("archive plan: %w", err)
			}
		}
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM archive.files WHERE project_id IS NOT NULL AND coalesce(finished_at, due_at) < now() - make_interval(days => $1)`, keepFiles); err != nil {
		return fmt.Errorf("archive cleanup: %w", err)
	}
	return nil
}

type job struct {
	ID, Org  string
	Project  *string
	Kind     string
	Day      time.Time
	Attempts int
}

// claim takes the next due file of an organization that is not busy here, nil when there is none.
// The fewest attempts go first: a file that always fails must not keep the others waiting.
func (m *Module) claim(ctx context.Context) (*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	busy := []string{}
	for org := range m.busy {
		busy = append(busy, org)
	}
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE archive.files f SET attempts = f.attempts + 1, claimed_until = now() + $2::interval
		FROM (SELECT f.id FROM archive.files f JOIN archive.targets t USING (org_id)
			WHERE f.status = 'pending' AND f.next_attempt_at <= now() AND (f.claimed_until IS NULL OR f.claimed_until < now()) AND f.kind = ANY(t.kinds) AND f.org_id <> ALL($1::uuid[])
			ORDER BY f.attempts, f.next_attempt_at, f.day LIMIT 1 FOR UPDATE OF f SKIP LOCKED) c
		WHERE f.id = c.id RETURNING f.id::text, f.org_id::text, f.project_id::text, f.kind, f.day, f.attempts`, busy, lease)
	j, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[job])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.busy[j.Org] = true
	return j, nil
}

func (m *Module) process(ctx context.Context, j *job) {
	fctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	key, rows, size, err := m.store(fctx, j)
	// The outcome is written also while shutting down.
	ctx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelWrite()
	log := m.deps.Log.With("org", j.Org, "kind", j.Kind, "day", j.Day.Format(time.DateOnly))
	if err == nil {
		status := "done"
		if rows == 0 {
			status = "empty"
			if m.expired(ctx, j) {
				status = "missed"
			}
		}
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE archive.files SET status = $2, object_key = $3, row_count = $4, bytes = $5, last_error = '', finished_at = now()
			WHERE id = $1 AND status IN ('pending', 'missed')`, j.ID, status, key, rows, size); err != nil {
			log.Error("archive result", "err", err)
			return
		}
		if status == "missed" {
			log.Error("archive too late, the data was deleted without a copy")
			m.notify(ctx, j.Org, "missed", "Data was deleted without being archived",
				"The retention deleted the data of "+j.Day.Format(time.DateOnly)+" before it could be archived.")
		}
		if rows > 0 {
			log.Info("archived", "rows", rows, "bytes", size)
			// The bucket is back: what waited for it goes on at once.
			if _, err := m.deps.Pool.Exec(ctx, `WITH t AS (UPDATE archive.targets SET failures = 0, failing_since = NULL WHERE org_id = $1 AND failures > 0 RETURNING org_id)
				UPDATE archive.files f SET next_attempt_at = now() FROM t WHERE f.org_id = t.org_id AND f.status = 'pending'`, j.Org); err != nil {
				log.Error("archive result", "err", err)
			}
		}
		return
	}
	if fctx.Err() == context.Canceled { // shutting down: again after the start, no failure
		_, _ = m.deps.Pool.Exec(ctx, `UPDATE archive.files SET claimed_until = NULL, attempts = attempts - 1 WHERE id = $1`, j.ID)
		return
	}
	if errors.Is(err, kernel.ErrNotYet) {
		_, _ = m.deps.Pool.Exec(ctx, `UPDATE archive.files SET claimed_until = NULL, attempts = attempts - 1, next_attempt_at = now() + $2::interval WHERE id = $1`, j.ID, backoff(1))
		return
	}
	var up *errUpload
	if !errors.As(err, &up) {
		log.Error("archive read", "err", err)
		_, _ = m.deps.Pool.Exec(ctx, `UPDATE archive.files SET last_error = 'the data could not be read, see the server log', claimed_until = NULL, next_attempt_at = now() + $2::interval WHERE id = $1`, j.ID, backoff(j.Attempts))
		if j.Attempts == notifyAfter {
			m.notify(ctx, j.Org, "failing", "Archiving fails", "The data of "+j.Day.Format(time.DateOnly)+" could not be read. The server log has the reason.")
		}
		return
	}
	log.Warn("archive upload", "err", err)
	var failures int
	if err := m.deps.Pool.QueryRow(ctx, `UPDATE archive.targets SET failures = failures + 1, failing_since = coalesce(failing_since, now())
		WHERE org_id = $1 RETURNING failures`, j.Org).Scan(&failures); err != nil {
		return // archiving was turned off meanwhile
	}
	// A bucket that refuses one file refuses the others: all of the organization's wait.
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE archive.files SET next_attempt_at = greatest(next_attempt_at, now() + $3::interval), claimed_until = CASE WHEN id = $1 THEN NULL ELSE claimed_until END,
			last_error = CASE WHEN id = $1 THEN $4 ELSE last_error END
		WHERE org_id = $2 AND status = 'pending'`, j.ID, j.Org, backoff(failures), clip(up.msg)); err != nil {
		log.Error("archive result", "err", err)
	}
	if failures == notifyAfter {
		m.notify(ctx, j.Org, "failing", "Archiving fails", "Writing to the archive fails: "+clip(up.msg)+". Data past its retention is kept for up to 7 days, then deleted without a copy.")
	}
}

// expired reports whether the retention has deleted a day of the organization's data that was to be
// copied: it does not ask Held.
func (m *Module) expired(ctx context.Context, j *job) bool {
	for _, k := range m.kinds() {
		if k.key == j.Kind && k.Since != nil {
			since, err := k.Since(ctx, j.Org)
			return err == nil && (since.IsZero() || j.Day.Before(since.UTC().Truncate(24*time.Hour)))
		}
	}
	return false
}

// backoff: 5, 10, 20 ... minutes, at most 6 hours.
func backoff(n int) time.Duration {
	return min(5*time.Minute<<min(max(n-1, 0), 10), 6*time.Hour)
}

func clip(s string) string {
	if r := []rune(s); len(r) > 300 {
		return string(r[:300]) + "..."
	}
	return s
}

// store writes one file: the rows as gzipped JSON lines. Without rows there is no file.
func (m *Module) store(ctx context.Context, j *job) (key string, rows, size int64, err error) {
	kinds := m.kinds()
	i := slices.IndexFunc(kinds, func(k kind) bool { return k.key == j.Kind })
	if i < 0 {
		return "", 0, 0, fmt.Errorf("unknown kind %s", j.Kind)
	}
	k := kinds[i]
	t, err := m.target(ctx, j.Org)
	if err != nil {
		return "", 0, 0, err
	}
	org, projects, err := m.ten.OrgByID(ctx, j.Org)
	if err != nil {
		return "", 0, 0, err
	}
	dir, project := k.module, ""
	if j.Project != nil {
		p := slices.IndexFunc(projects, func(p kernel.Project) bool { return p.ID == *j.Project })
		if p < 0 {
			return "", 0, 0, errors.New("the project is gone")
		}
		dir, project = projects[p].Slug+"/"+k.ID, *j.Project
	}
	key = t.object(org) + dir + "/" + j.Day.Format(time.DateOnly) + ".ndjson.gz"
	rows, size, err = m.writeFile(ctx, org, t, key, j.Attempts, func(w io.Writer) (int64, error) {
		z := gzip.NewWriter(w)
		n, err := k.from.ArchiveDay(ctx, j.Org, project, k.ID, j.Day, z)
		if err != nil || n == 0 {
			return 0, err
		}
		return n, z.Close()
	})
	if err != nil || rows == 0 {
		return "", 0, 0, err
	}
	return key, rows, size, nil
}

// destination is one file on its way: under its name nothing exists before finish.
type destination interface {
	io.Writer
	finish() error
	abort()
	written() int64
}

// writeFile writes one file to the organization's storage. fill returns the number of rows; without rows there is no file.
func (m *Module) writeFile(ctx context.Context, org kernel.Org, t *target, key string, attempt int, fill func(io.Writer) (int64, error)) (int64, int64, error) {
	write := func(d destination) (int64, int64, error) {
		rows, err := fill(d)
		if err == nil && rows > 0 {
			err = d.finish()
		}
		if err != nil || rows == 0 {
			d.abort()
			return 0, 0, err
		}
		return rows, d.written(), nil
	}
	if t.Storage != storageDirectory {
		b, err := m.bucket(org.ID, t)
		if err != nil {
			return 0, 0, err
		}
		return write(&upload{ctx: ctx, b: b, key: key})
	}
	var rows, size int64
	if err := m.patient(ctx, func() error {
		root, err := m.openDir()
		if err != nil {
			return err
		}
		defer root.Close()
		rows, size, err = write(&dirFile{ctx: ctx, root: root, key: key, attempt: attempt})
		return err
	}); err != nil {
		return 0, 0, err // the call may still be running: rows and size are not ours yet
	}
	return rows, size, nil
}

// object is the start of every key. In a bucket: the prefix and the organization's slug, so that
// organizations can share one. The server's directory is shared by strangers, and a slug is free
// again once its organization is deleted: the ID keeps them apart.
func (t *target) object(org kernel.Org) string {
	if t.Storage == storageDirectory {
		return org.Slug + "-" + org.ID + "/"
	}
	return strings.TrimPrefix(t.Prefix+"/"+org.Slug+"/", "/")
}

func (m *Module) bucket(orgID string, t *target) (*bucket, error) {
	secret, err := m.open(orgID, t.sealed)
	if err != nil {
		m.deps.Log.Error("archive secret key", "org", orgID, "err", err)
		return nil, &errUpload{"the saved secret key cannot be read (was PULSEWARD_SECRET_KEY changed?), enter it again"}
	}
	return &bucket{client: m.client, endpoint: t.Endpoint, region: t.Region, name: t.Bucket, access: t.AccessKey, secret: secret}, nil
}

// notify tells the people who can fix it, once per unread item.
func (m *Module) notify(ctx context.Context, orgID, event, title, body string) {
	if m.deps.UserNotify == nil {
		return
	}
	org, _, err := m.ten.OrgByID(ctx, orgID)
	if err != nil {
		return
	}
	members, err := m.ten.MembersSince(ctx, orgID)
	if err != nil {
		m.deps.Log.Error("archive notify", "org", orgID, "err", err)
		return
	}
	var users []string
	for id := range members {
		if ok, err := m.ten.UserCan(ctx, id, permManage, org, nil); err == nil && ok {
			users = append(users, id)
		}
	}
	if err := m.deps.UserNotify.NotifyUsers(ctx, nil, users, kernel.CategoryAccount, kernel.Notification{Source: "archive", Event: event,
		Severity: kernel.SeverityWarning, Title: title + " (" + cmp.Or(org.Name, org.Slug) + ")", Body: body,
		URL: config.BaseURL() + "/" + org.Slug + "/settings/archive", DedupKey: orgID}); err != nil {
		m.deps.Log.Error("archive notify", "org", orgID, "err", err)
	}
}
