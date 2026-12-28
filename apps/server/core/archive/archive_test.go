// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The expected signature was computed apart from this code, from the AWS description of Signature Version 4.
func TestSign(t *testing.T) {
	req, _ := http.NewRequest("PUT", "https://s3.example.com/logs/a/x.txt?partNumber=1&uploadId=a%2Fb", nil)
	sign(req, []byte("hi"), "eu-central-1", "AKID", "SECRET", time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC))
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=dc33cfc155a0ebd2b6f4521107132dd03eb5d0a0f1cc76ee0216529c3e6d9419") {
		t.Fatal(got)
	}
}

// fakeS3 keeps objects in memory; fail answers every request with an error, poison those with it in the path.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	parts   map[string][]byte
	multi   int
	fail    bool
	poison  string
}

func (s *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if s.fail || s.poison != "" && strings.Contains(r.URL.Path, s.poison) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>no</Message></Error>`)
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>a/b+c</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == "PUT" && q.Get("uploadId") == "a/b+c":
		s.parts[r.URL.Path] = append(s.parts[r.URL.Path], body...)
		w.Header().Set("ETag", `"e`+q.Get("partNumber")+`"`)
	case r.Method == "POST" && q.Get("uploadId") == "a/b+c":
		if !strings.Contains(string(body), "<PartNumber>2</PartNumber><ETag>&#34;e2&#34;</ETag>") {
			w.WriteHeader(400)
			return
		}
		s.multi++
		s.objects[r.URL.Path] = s.parts[r.URL.Path]
		_, _ = io.WriteString(w, `<CompleteMultipartUploadResult/>`)
	case r.Method == "PUT":
		s.objects[r.URL.Path] = body
		w.Header().Set("ETag", `"e"`)
	default:
		w.WriteHeader(405)
	}
}

func (s *fakeS3) read(t *testing.T, path string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := gzip.NewReader(bytes.NewReader(s.objects[path]))
	if err != nil {
		t.Fatalf("%s: %v (have %d objects)", path, err, len(s.objects))
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
}

// demo is a module with data of the organization (since yesterday) and of projects.
type demo struct {
	since time.Time
	rows  func(w io.Writer) (int64, error)
	gone  bool // the log is empty
}

func (*demo) Info() kernel.Info                { return kernel.Info{ID: "demo", Label: "Demo"} }
func (*demo) Migrations() fs.FS                { return nil }
func (*demo) Permissions() []kernel.Permission { return nil }
func (*demo) Register(*kernel.Router) error    { return nil }
func (d *demo) ArchiveKinds() []kernel.ArchiveKind {
	return []kernel.ArchiveKind{{ID: "log", Label: "Log", Since: func(context.Context, string) (time.Time, error) { return d.since, nil }}, {ID: "rows", Label: "Rows"}}
}
func (d *demo) ArchiveDay(_ context.Context, org, project, kind string, day time.Time, w io.Writer) (int64, error) {
	if kind == "log" && d.gone {
		return 0, nil
	}
	if kind == "rows" && d.rows != nil {
		return d.rows(w)
	}
	_, err := fmt.Fprintf(w, "%s %s %s\n", org, project, day.Format(time.DateOnly))
	return 1, err
}

type nopAudit struct{}

func (nopAudit) Record(context.Context, kernel.AuditEvent) {}

type inbox struct {
	kernel.NopUserNotifier
	got []string // "<event>:<user>"
}

func (i *inbox) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, _ string, n kernel.Notification) error {
	for _, u := range users {
		i.got = append(i.got, n.Event+":"+u)
	}
	return nil
}

type env struct {
	*testing.T
	m   *Module
	h   http.Handler
	ten *tenancy.Module
}

func (e *env) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.m.deps.Pool.Exec(e.Context(), sql, args...); err != nil {
		e.Fatal(err)
	}
}

func (e *env) do(method, path, user, body string) (int, string) {
	req := httptest.NewRequest(method, "/api/v1/orgs"+path, strings.NewReader(body))
	req.Header.Set("X-Requested-With", "pulseward")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", user)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (e *env) user() (id string) {
	e.Helper()
	if err := e.m.deps.Pool.QueryRow(e.Context(), `INSERT INTO auth.users (email, name) VALUES ($1, 'T') RETURNING id::text`, rand.Text()+"@example.com").Scan(&id); err != nil {
		e.Fatal(err)
	}
	return id
}

// org creates an organization with the project "web".
func (e *env) org() (kernel.Org, kernel.Project, string) {
	e.Helper()
	owner, slug := e.user(), "t-"+strings.ToLower(rand.Text()[:10])
	if code, b := e.do("POST", "", owner, `{"name":"Org","slug":"`+slug+`"}`); code != 201 {
		e.Fatal(code, b)
	}
	if code, b := e.do("POST", "/"+slug+"/projects", owner, `{"name":"Web","slug":"web"}`); code != 201 {
		e.Fatal(code, b)
	}
	o, err := e.ten.Org(e.Context(), slug)
	if err != nil {
		e.Fatal(err)
	}
	p, err := e.ten.Project(e.Context(), o, "web")
	if err != nil {
		e.Fatal(err)
	}
	return o, p, owner
}

// work uploads what is due.
func (e *env) work() {
	e.Helper()
	for {
		j, err := e.m.claim(e.Context())
		if err != nil {
			e.Fatal(err)
		}
		if j == nil {
			return
		}
		e.m.process(e.Context(), j)
		delete(e.m.busy, j.Org)
	}
}

func newEnv(t *testing.T, d *demo, box *inbox) *env {
	t.Helper()
	pool, err := db.Open(t.Context(), dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: nopAudit{}, Notify: kernel.NopNotifier{}, UserNotify: box}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	m := New(deps)
	m.started = time.Time{} // long ago
	m.SetTenancy(ten)
	if err := p.Add(au, ten, m, d); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	m.SetModules(p.Modules())
	if err := p.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	e := &env{t, m, mux, ten}
	e.exec(`DELETE FROM archive.targets`) // of earlier runs: work takes everyone's
	return e
}

func TestArchive(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	d, box := &demo{since: today.AddDate(0, 0, -3)}, &inbox{}
	e := newEnv(t, d, box)
	s3 := &fakeS3{objects: map[string][]byte{}, parts: map[string][]byte{}}
	srv := httptest.NewServer(s3)
	defer srv.Close()
	org, web, owner := e.org()
	other, otherWeb, stranger := e.org()
	member := e.user()
	e.exec(`INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, org.ID, member)
	path := "/" + org.Slug + "/archive"
	body := func(endpoint, secret string) string {
		b, _ := json.Marshal(map[string]any{"storage": "s3", "endpoint": endpoint, "region": "eu", "bucket": "logs", "prefix": "/pw/", "accessKey": "AK", "secretKey": secret, "kinds": []string{"demo.rows", "demo.log"}})
		return string(b)
	}

	// Private addresses and http need the instance's opt-in, and the dialer refuses them too.
	if code, b := e.do("PUT", path, owner, body(srv.URL, "topsecret")); code != 422 || !strings.Contains(b, "endpoint") {
		t.Fatal(code, b)
	}
	e.m.allowPrivate = true
	if code, b := e.do("POST", path+"/test", owner, body(srv.URL, "topsecret")); code != 200 || !strings.Contains(b, "not a public address") {
		t.Fatal(code, b)
	}
	e.m.client = safehttp.New(safehttp.Options{AllowPrivate: true})
	web200 := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer web200.Close()
	if code, b := e.do("POST", path+"/test", owner, body(web200.URL, "topsecret")); code != 200 || !strings.Contains(b, "does not answer like S3") {
		t.Fatal(code, b)
	}
	if code, b := e.do("POST", path+"/test", owner, body(srv.URL, "topsecret")); code != 200 || !strings.Contains(b, `"ok":true`) {
		t.Fatal(code, b)
	}

	// Only admins of the organization reach it.
	for _, u := range []string{member, stranger} {
		for _, r := range [][2]string{{"GET", ""}, {"PUT", ""}, {"DELETE", ""}, {"POST", "/test"}, {"POST", "/retry"}, {"GET", "/files"}} {
			if code, b := e.do(r[0], path+r[1], u, body(srv.URL, "x")); code != 404 {
				t.Fatal(r, code, b)
			}
		}
	}
	code, b := e.do("PUT", path, owner, body(srv.URL, "topsecret"))
	if code != 200 || strings.Contains(b, "topsecret") || strings.Contains(b, "sealed") {
		t.Fatal(code, b)
	}
	var sealed string
	if err := e.m.deps.Pool.QueryRow(t.Context(), `SELECT secret FROM archive.targets WHERE org_id = $1`, org.ID).Scan(&sealed); err != nil || strings.Contains(sealed, "topsecret") {
		t.Fatal(sealed, err)
	}
	// The stored secret stays for the same bucket only.
	if code, b := e.do("PUT", path, owner, body(srv.URL, "")); code != 200 {
		t.Fatal(code, b)
	}
	if code, b := e.do("PUT", path, owner, body(srv.URL+"/other", "")); code != 422 || !strings.Contains(b, "secretKey") {
		t.Fatal(code, b)
	}

	// The organization's own data: every finished day since the oldest.
	e.work()
	day := today.AddDate(0, 0, -2)
	if got := s3.read(t, "/logs/pw/"+org.Slug+"/demo/"+day.Format(time.DateOnly)+".ndjson.gz"); got != org.ID+"  "+day.Format(time.DateOnly)+"\n" {
		t.Fatalf("%q", got)
	}

	// A project's day is held until it is uploaded; other organizations are not held.
	old := today.AddDate(0, 0, -20)
	held := func(day time.Time) []string {
		t.Helper()
		h, err := e.m.Held(t.Context(), "demo", day, []string{web.ID, otherWeb.ID})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	if h := held(old); !slices.Equal(h, []string{web.ID}) {
		t.Fatal(h)
	}
	e.work()
	if h := held(old); len(h) != 0 {
		t.Fatal(h)
	}
	if got := s3.read(t, "/logs/pw/"+org.Slug+"/web/rows/"+old.Format(time.DateOnly)+".ndjson.gz"); !strings.Contains(got, web.ID) {
		t.Fatalf("%q", got)
	}

	// Large days go up in parts and come out whole.
	big := make([]byte, 20<<20)
	_, _ = rand.Read(big)
	d.rows = func(w io.Writer) (int64, error) { _, err := w.Write(big); return 1, err }
	held(old.AddDate(0, 0, 1))
	e.work()
	if got := s3.read(t, "/logs/pw/"+org.Slug+"/web/rows/"+old.AddDate(0, 0, 1).Format(time.DateOnly)+".ndjson.gz"); s3.multi != 1 || got != string(big) {
		t.Fatal(s3.multi, len(got))
	}
	// No data, no file.
	d.rows = func(io.Writer) (int64, error) { return 0, nil }
	n := len(s3.objects)
	held(old.AddDate(0, 0, 2))
	e.work()
	if h := held(old.AddDate(0, 0, 2)); len(h) != 0 || len(s3.objects) != n {
		t.Fatal(h, len(s3.objects), n)
	}
	// A day that is not ready is asked for again, without a word to the admins.
	d.rows = func(io.Writer) (int64, error) { return 0, kernel.ErrNotYet }
	for range notifyAfter + 1 {
		held(old.AddDate(0, 0, 9))
		e.exec(`UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1`, org.ID)
		e.work()
	}
	if h := held(old.AddDate(0, 0, 9)); len(h) != 1 || len(box.got) != 0 {
		t.Fatal(h, box.got)
	}
	d.rows = nil
	e.exec(`UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1`, org.ID)
	e.work()

	// A refusing bucket: the day stays, the admins hear of it once, after 7 days it is given up.
	s3.fail = true
	bad := old.AddDate(0, 0, 3)
	for range notifyAfter + 1 {
		held(bad)
		e.exec(`UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1`, org.ID)
		e.work()
	}
	if h := held(bad); len(h) != 1 || !slices.Equal(box.got, []string{"failing:" + owner}) {
		t.Fatal(h, box.got)
	}
	if _, b := e.do("GET", path+"/files", owner, ""); !strings.Contains(b, "AccessDenied: the access key may not write") || !strings.Contains(b, `"project":"web"`) {
		t.Fatal(b)
	}
	if code, b := e.do("GET", "/"+other.Slug+"/archive/files", stranger, ""); code != 200 || !strings.Contains(b, `"files":[]`) {
		t.Fatal(code, b)
	}
	e.exec(`UPDATE archive.targets SET failing_since = now() - interval '8 days' WHERE org_id = $1`, org.ID)
	if h := held(bad); len(h) != 1 {
		t.Fatal("given up without a day of tries")
	}
	e.exec(`UPDATE archive.files SET due_at = now() - interval '2 days' WHERE org_id = $1`, org.ID)
	if h := held(bad); len(h) != 0 || box.got[len(box.got)-1] != "missed:"+owner {
		t.Fatal(h, box.got)
	}

	// One file that always fails does not keep the others waiting, and is not held for ever.
	s3.fail, s3.poison = false, "/web/rows/"+old.AddDate(0, 0, 6).Format(time.DateOnly)
	poison, fine := old.AddDate(0, 0, 6), old.AddDate(0, 0, 7)
	held(poison)
	e.work()
	held(fine)
	e.exec(`UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1`, org.ID)
	e.work()
	if h := held(fine); len(h) != 0 {
		t.Fatal("starved", h)
	}
	e.exec(`UPDATE archive.files SET due_at = now() - interval '15 days' WHERE org_id = $1 AND status = 'pending'`, org.ID)
	e.m.started = time.Now()
	if h := held(poison); len(h) != 1 {
		t.Fatal("given up right after the start")
	}
	e.m.started = time.Time{}
	if h := held(poison); len(h) != 0 {
		t.Fatal("held for ever", h)
	}
	s3.poison = ""

	// Data of the organization that its retention deleted before the copy is reported.
	e.exec(`INSERT INTO archive.files (org_id, kind, day) VALUES ($1, 'demo.log', $2)`, org.ID, today.AddDate(0, 0, -9))
	d.gone = true
	box.got = nil
	e.work()
	d.gone = false
	if !slices.Equal(box.got, []string{"missed:" + owner}) {
		t.Fatal(box.got)
	}
	e.exec(`DELETE FROM archive.files WHERE org_id = $1 AND day = $2`, org.ID, today.AddDate(0, 0, -9))
	e.exec(`DELETE FROM archive.files WHERE org_id = $1 AND day = $2`, org.ID, poison)

	// The bucket is back.
	held(old.AddDate(0, 0, 4))
	e.exec(`UPDATE archive.files SET next_attempt_at = now() WHERE org_id = $1`, org.ID)
	e.work()
	if _, b := e.do("GET", path, owner, ""); !strings.Contains(b, `"failingSince":null`) || !strings.Contains(b, `"pending":0`) || !strings.Contains(b, `"missed":1`) {
		t.Fatal(b)
	}
	if code, b := e.do("DELETE", path, owner, ""); code != 204 {
		t.Fatal(code, b)
	}
	if h := held(old.AddDate(0, 0, 5)); len(h) != 0 {
		t.Fatal(h)
	}
}

func TestDirectory(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	e := newEnv(t, &demo{since: today.AddDate(0, 0, -1)}, &inbox{})
	org, _, owner := e.org()
	path, body := "/"+org.Slug+"/archive", `{"storage":"directory","endpoint":"ignored","kinds":["demo.log","demo.rows"]}`

	// Only where the operator offers one.
	if code, b := e.do("PUT", path, owner, body); code != 422 || !strings.Contains(b, "storage") {
		t.Fatal(code, b)
	}
	e.m.dir = t.TempDir()
	test := func(want string) {
		t.Helper()
		if code, b := e.do("POST", path+"/test", owner, body); code != 200 || !strings.Contains(b, want) || strings.Contains(b, e.m.dir) {
			t.Fatal(code, b)
		}
	}
	// Without the marker the drive is not mounted: nothing may be written.
	test("has no file " + markerFile)
	if left, _ := os.ReadDir(e.m.dir); len(left) != 0 {
		t.Fatal(left)
	}
	if err := os.WriteFile(filepath.Join(e.m.dir, markerFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	test(`"ok":true`)
	if code, b := e.do("PUT", path, owner, body); code != 200 || !strings.Contains(b, `"directory":true`) || strings.Contains(b, "ignored") {
		t.Fatal(code, b)
	}
	e.work()
	dir := filepath.Join(e.m.dir, org.Slug+"-"+org.ID)
	f, err := os.Open(filepath.Join(dir, "demo", yesterday+".ndjson.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || string(got) != org.ID+"  "+yesterday+"\n" {
		t.Fatalf("%q %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "demo", "*.tmp")); len(left) != 0 {
		t.Fatal(left)
	}

	// A failed write leaves nothing behind, and nothing leaves the directory through a symlink.
	tgt := &target{Storage: storageDirectory}
	fill := func(w io.Writer) (int64, error) { n, err := w.Write([]byte("x")); return int64(n), err }
	if _, _, err := e.m.writeFile(t.Context(), org, tgt, "a/b", 1, func(w io.Writer) (int64, error) { _, _ = fill(w); return 0, io.ErrUnexpectedEOF }); err == nil {
		t.Fatal("no error")
	}
	if left, _ := os.ReadDir(filepath.Join(e.m.dir, "a")); len(left) != 0 {
		t.Fatal(left)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(e.m.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.m.writeFile(t.Context(), org, tgt, "link/x", 1, fill); err == nil {
		t.Fatal("wrote through a symlink")
	}

	// A drive that does not answer blocks neither the caller nor, more than once, a worker.
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := e.m.patient(ctx, func() error { <-release; return nil }); err != errHung {
		t.Fatal(err)
	}
	if _, _, err := e.m.writeFile(t.Context(), org, tgt, "a/b", 1, fill); err != errHung {
		t.Fatal(err)
	}
	close(release)
	for range 100 {
		if e.m.hung.Load() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, size, err := e.m.writeFile(t.Context(), org, tgt, "a/b", 1, fill); n != 1 || size != 1 || err != nil {
		t.Fatal(n, size, err)
	}
	// From the directory to a bucket: the secret is needed, there is none to keep.
	if code, b := e.do("PUT", path, owner, `{"storage":"s3","endpoint":"https://s3.example.com","bucket":"logs","accessKey":"A","kinds":["demo.log"]}`); code != 422 || !strings.Contains(b, `"secretKey":"is required"`) {
		t.Fatal(code, b)
	}
}
