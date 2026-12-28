// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"github.com/pulseward/pulseward/apps/server/kernel"

	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1" //nolint:gosec // protocol checksum
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Upload protocol, symbolication and the source map dashboard API (needs the test database).

type smEnv struct {
	*env
	slug, user, webID, apiID string
	key, apiKey, otherKey    string // ingest keys (DSN), web and api project; another module's key
	upKey, apiUpKey          string // upload keys
}

func smSetup(t *testing.T) *smEnv {
	e := setup(t)
	web, api, webID, other := e.tenant()
	s := &smEnv{env: e, key: web, apiKey: api, otherKey: other, webID: webID}
	if err := e.pool.QueryRow(context.Background(), `SELECT o.slug, m.user_id::text, (SELECT id::text FROM tenancy.projects WHERE org_id = o.id AND slug = 'api')
		FROM tenancy.projects p JOIN tenancy.organizations o ON o.id = p.org_id JOIN tenancy.memberships m ON m.org_id = o.id
		WHERE p.id = $1`, webID).Scan(&s.slug, &s.user, &s.apiID); err != nil {
		t.Fatal(err)
	}
	newKey := func(project string) string {
		r := e.api("POST", "/api/v1/orgs/"+s.slug+"/projects/"+project+"/keys", s.user, map[string]string{"name": "ci", "module": "errors", "kind": "upload"})
		return r["secret"].(string)
	}
	s.upKey, s.apiUpKey = newKey("web"), newKey("api")
	return s
}

func (s *smEnv) sentry(method, path, key, ctype string, body []byte) result {
	s.t.Helper()
	req := httptest.NewRequest(method, "/ingest/errors/sentry/api/0/organizations/"+path, bytes.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return result{rec.Code, rec.Body.String(), rec.Header()}
}

func sha(b []byte) string { h := sha1.Sum(b); return hex.EncodeToString(h[:]) } //nolint:gosec // protocol checksum

// chunks posts chunks as one multipart request; gz sends them as file_gzip.
func (s *smEnv) chunks(key string, gz bool, chunks ...[]byte) result {
	s.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, c := range chunks {
		field, data := "file", c
		if gz {
			var z bytes.Buffer
			w := gzip.NewWriter(&z)
			_, _ = w.Write(c)
			_ = w.Close()
			field, data = "file_gzip", z.Bytes()
		}
		w, _ := mw.CreateFormFile(field, sha(c))
		_, _ = w.Write(data)
	}
	_ = mw.Close()
	return s.sentry("POST", s.slug+"/chunk-upload/", key, mw.FormDataContentType(), buf.Bytes())
}

func (s *smEnv) assemble(key string, body map[string]any) assembleResponse {
	s.t.Helper()
	if _, ok := body["projects"]; !ok {
		body["projects"] = []string{"web"}
	}
	b, _ := json.Marshal(body)
	r := s.sentry("POST", s.slug+"/artifactbundle/assemble/", key, "application/json", b)
	if r.code != 200 {
		s.t.Fatalf("assemble: %d %s", r.code, r.body)
	}
	var out assembleResponse
	_ = json.Unmarshal([]byte(r.body), &out)
	return out
}

// upload sends a bundle in one chunk and assembles it.
func (s *smEnv) upload(key string, raw []byte, version string) {
	s.t.Helper()
	if r := s.chunks(key, false, raw); r.code != 200 {
		s.t.Fatalf("chunk: %d %s", r.code, r.body)
	}
	if res := s.assemble(key, map[string]any{"checksum": sha(raw), "chunks": []string{sha(raw)}, "version": version}); res.State != "ok" {
		s.t.Fatalf("assemble: %+v", res)
	}
}

func TestUploadAuth(t *testing.T) {
	s := smSetup(t)
	opts := s.slug + "/chunk-upload/"
	for _, c := range []struct {
		path, key string
		code      int
	}{{opts, "", 401}, {opts, s.key, 401}, {opts, s.otherKey, 401}, {opts, "pwk_" + strings.Repeat("x", 32), 401}, {"other-org/chunk-upload/", s.upKey, 404}, {opts + "x", s.upKey, 404}} {
		if r := s.sentry("GET", c.path, c.key, "", nil); r.code != c.code {
			t.Errorf("GET %s with %q: %d %s, want %d", c.path, c.key, r.code, r.body, c.code)
		}
	}
	r := s.sentry("GET", opts, s.upKey, "", nil)
	var o map[string]any
	_ = json.Unmarshal([]byte(r.body), &o)
	if r.code != 200 || o["url"] != "http://example.com/ingest/errors/sentry/api/0/organizations/"+opts || o["hashAlgorithm"] != "sha1" ||
		!slices.Contains(o["accept"].([]any), any("artifact_bundles")) {
		t.Fatalf("options %d %s", r.code, r.body)
	}
	if r := s.sentry("POST", s.slug+"/releases/1.0/deploys/", s.upKey, "application/json", []byte(`{"environment":"production"}`)); r.code != 201 ||
		!strings.Contains(r.body, `"environment":"production"`) {
		t.Errorf("deploy: %d %s", r.code, r.body)
	}
	if r := s.sentry("POST", s.slug+"/releases/1.0/deploys/", s.key, "application/json", []byte(`{"environment":"production"}`)); r.code != 401 {
		t.Errorf("deploy with ingest key: %d", r.code)
	}
	b, _ := json.Marshal(map[string]any{"checksum": sha(nil), "chunks": []string{sha(nil)}, "projects": []string{"api"}})
	if r := s.sentry("POST", s.slug+"/artifactbundle/assemble/", s.upKey, "", b); r.code != 403 {
		t.Errorf("other project: %d %s", r.code, r.body)
	}
	b, _ = json.Marshal(map[string]any{"checksum": sha(nil), "chunks": []string{sha(nil)}, "projects": []string{}})
	if r := s.sentry("POST", s.slug+"/artifactbundle/assemble/", s.upKey, "", b); r.code != 403 {
		t.Errorf("no project: %d %s", r.code, r.body)
	}
}

func TestUploadAssemble(t *testing.T) {
	s := smSetup(t)
	mp, _ := os.ReadFile("testdata/sourcemaps/a.min.js.map")
	raw := testBundle(t, map[string]string{"debug_id": "bundle-1", "release": "manifest-release"},
		testFile{"_/_/a.min.js.map", "~/assets/a.min.js.map", "source_map", map[string]string{"debug-id": "11111111-2222-3333-4444-555555555555"}, mp})
	half := len(raw) / 2
	c1, c2 := raw[:half], raw[half:]
	body := map[string]any{"checksum": sha(raw), "chunks": []string{sha(c1), sha(c2)}, "version": "web@1", "dist": "d"}

	if res := s.assemble(s.upKey, body); res.State != "not_found" || !slices.Equal(res.MissingChunks, []string{sha(c1), sha(c2)}) {
		t.Fatalf("before upload: %+v", res)
	}
	if r := s.chunks(s.upKey, false, c1); r.code != 200 {
		t.Fatal(r)
	}
	if r := s.chunks(s.upKey, true, c1, c2); r.code != 200 { // c1 again: deduplicated
		t.Fatal(r)
	}
	if n := s.count(`SELECT count(*) FROM errors.upload_chunks WHERE project_id = $1`, s.webID); n != 2 {
		t.Fatalf("chunks stored: %d", n)
	}
	if res := s.assemble(s.apiUpKey, map[string]any{"checksum": sha(raw), "chunks": []string{sha(c1)}, "projects": []string{"api"}}); res.State != "not_found" {
		t.Fatalf("chunks are per project: %+v", res) // the api project cannot use web's chunks
	}

	// One assemble at a time: a second one is told to poll.
	assembleSlot <- struct{}{}
	res := s.assemble(s.upKey, body)
	<-assembleSlot
	if res.State != "assembling" {
		t.Fatalf("busy: %+v", res)
	}

	if res := s.assemble(s.upKey, body); res.State != "ok" || res.Detail != nil {
		t.Fatalf("assemble: %+v", res)
	}
	var release, dist, bundleID string
	var size int64
	if err := s.pool.QueryRow(context.Background(), `SELECT release, dist, bundle_id, size FROM errors.artifact_bundles WHERE project_id = $1`,
		s.webID).Scan(&release, &dist, &bundleID, &size); err != nil {
		t.Fatal(err)
	}
	if release != "web@1" || dist != "d" || bundleID != "bundle-1" || size != int64(len(raw)) {
		t.Errorf("bundle %q %q %q %d", release, dist, bundleID, size)
	}
	if n := s.count(`SELECT count(*) FROM errors.upload_chunks WHERE project_id = $1`, s.webID); n != 0 {
		t.Errorf("chunks left after assemble: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM errors.artifact_files WHERE project_id = $1 AND debug_id IS NOT NULL AND data IS NOT NULL`, s.webID); n != 1 {
		t.Errorf("files: %d", n)
	}
	if res := s.assemble(s.upKey, body); res.State != "ok" { // already assembled
		t.Fatalf("again: %+v", res)
	}
	if n := s.count(`SELECT count(*) FROM errors.artifact_bundles WHERE project_id = $1`, s.webID); n != 1 {
		t.Errorf("bundles: %d", n)
	}

	// Errors.
	junk := []byte("not a zip")
	s.chunks(s.upKey, false, junk)
	if res := s.assemble(s.upKey, map[string]any{"checksum": sha(junk), "chunks": []string{sha(junk)}}); res.State != "error" || res.Detail == nil {
		t.Errorf("junk: %+v", res)
	}
	if res := s.assemble(s.upKey, map[string]any{"checksum": sha(raw), "chunks": []string{sha(junk)}}); res.State != "ok" {
		t.Errorf("known checksum: %+v", res)
	}
	if res := s.assemble(s.upKey, map[string]any{"checksum": sha([]byte("x")), "chunks": []string{sha(junk)}}); res.State != "error" ||
		!strings.Contains(*res.Detail, "checksum") {
		t.Errorf("mismatch: %+v", res)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	w, _ := mw.CreateFormFile("file", sha([]byte("other")))
	_, _ = w.Write([]byte("content"))
	_ = mw.Close()
	if r := s.sentry("POST", s.slug+"/chunk-upload/", s.upKey, mw.FormDataContentType(), buf.Bytes()); r.code != 400 {
		t.Errorf("wrong chunk name: %d %s", r.code, r.body)
	}
}

// jsEvent is a browser error from fixture build a or b (positions node reported, oldest frame first).
func jsEvent(build, file, release string, debugMeta map[string]any) map[string]any {
	cols := map[string][3]float64{"a": {566, 540, 486}, "b": {596, 569, 513}}[build]
	fns := map[string][3]string{"a": {"Object.d", "u", "a"}, "b": {"Object.d", "u", "l"}}[build]
	var frames []any
	for i := range 3 {
		frames = append(frames, map[string]any{"filename": file, "function": fns[i], "lineno": 1.0, "colno": cols[i], "in_app": true})
	}
	ev := ev("TypeError", "Cannot read properties of undefined (reading 'reduce')", map[string]any{"platform": "javascript", "release": release})
	ev["exception"].(map[string]any)["values"].([]any)[0].(map[string]any)["stacktrace"] = map[string]any{"frames": frames}
	if debugMeta != nil {
		ev["debug_meta"] = debugMeta
	}
	return ev
}

func (s *smEnv) stored(projectID, eventID string) Event {
	s.t.Helper()
	var e Event
	if err := s.pool.QueryRow(context.Background(), `SELECT data FROM errors.events WHERE project_id = $1 AND event_id = $2`,
		projectID, eventID).Scan(&e); err != nil {
		s.t.Fatal(err)
	}
	return e
}

func TestSymbolicateDebugID(t *testing.T) {
	s := smSetup(t)
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	mp, _ := os.ReadFile("testdata/sourcemaps/a.min.js.map")
	s.upload(s.upKey, testBundle(t, nil, testFile{"_/_/" + id + "-0.js.map", "~/" + id + "-0.js.map", "source_map", map[string]string{"debug-id": id}, mp}), "")

	file := "https://app.example.com/assets/a.min.js"
	ev := jsEvent("a", file, "", map[string]any{"images": []any{map[string]any{"type": "sourcemap", "code_file": file, "debug_id": strings.ToUpper(id)}}})
	if r := s.send(envelopePath, s.key, envelopeOf(ev)); r.code != 200 {
		t.Fatal(r)
	}
	frames := s.stored(s.webID, ev["event_id"].(string)).Exceptions[0].Stacktrace.Frames
	top := frames[2]
	if top.Filename != "src/cart.js" || top.AbsPath != "~/src/cart.js" || top.Function != "totalPrice" || top.Lineno != 2 || top.Colno != 21 ||
		!top.InApp || !strings.Contains(top.ContextLine, "cart.items.reduce") || len(top.PreContext) != 1 {
		t.Errorf("top frame %+v", top)
	}
	if top.RawFilename != file || top.RawLineno != 1 || top.RawColno != 486 {
		t.Errorf("raw location %+v", top)
	}
	if frames[1].Function != "submitOrder" || frames[1].Filename != "src/cart.js" || frames[0].Function != "Object.d" || frames[0].Filename != "src/main.js" {
		t.Errorf("frames %+v", frames)
	}
	if iss := s.issues(s.webID); len(iss) != 1 {
		t.Fatalf("issues %+v", iss)
	}
	var culprit string
	_ = s.pool.QueryRow(context.Background(), `SELECT culprit FROM errors.issues WHERE project_id = $1`, s.webID).Scan(&culprit)
	if culprit != "src/cart.js in totalPrice" {
		t.Errorf("culprit %q", culprit)
	}

	// Another project's event with the same debug ID is not symbolicated with web's map.
	ev = jsEvent("a", file, "", map[string]any{"images": []any{map[string]any{"type": "sourcemap", "code_file": file, "debug_id": id}}})
	s.send(envelopePath, s.apiKey, envelopeOf(ev))
	if f := s.stored(s.apiID, ev["event_id"].(string)).Exceptions[0].Stacktrace.Frames[2]; f.Filename != file || f.RawFilename != "" {
		t.Errorf("cross-project frame %+v", f)
	}
}

func TestSymbolicateRelease(t *testing.T) {
	s := smSetup(t)
	js, _ := os.ReadFile("testdata/sourcemaps/b.min.js")
	mp, _ := os.ReadFile("testdata/sourcemaps/b.min.js.map")
	s.upload(s.upKey, testBundle(t, map[string]string{"release": "shop@2"},
		testFile{"_/_/assets/b.min.js", "~/assets/b.min.js", "minified_source", map[string]string{"Sourcemap": "b.min.js.map"}, js},
		testFile{"_/_/assets/b.min.js.map", "~/assets/b.min.js.map", "source_map", nil, mp}), "")

	ev := jsEvent("b", "https://shop.example.com/assets/b.min.js?v=3", "shop@2", nil)
	s.send(envelopePath, s.key, envelopeOf(ev))
	top := s.stored(s.webID, ev["event_id"].(string)).Exceptions[0].Stacktrace.Frames[2]
	if top.Filename != "src/cart.js" || top.Function != "totalPrice" || top.Lineno != 8 || top.RawColno != 513 {
		t.Errorf("top frame %+v", top)
	}
	if notes := s.stored(s.webID, ev["event_id"].(string)).ProcessingNotes; len(notes) != 0 {
		t.Errorf("symbolicated event has notes %v", notes)
	}
	ev = jsEvent("b", "https://shop.example.com/assets/b.min.js", "shop@1", nil) // other release: no map
	s.send(envelopePath, s.key, envelopeOf(ev))
	stored := s.stored(s.webID, ev["event_id"].(string))
	if top := stored.Exceptions[0].Stacktrace.Frames[2]; top.Function != "l" || top.RawFilename != "" {
		t.Errorf("unmatched release %+v", top)
	}
	if n := stored.ProcessingNotes; len(n) != 1 || !strings.HasPrefix(n[0], "3 in-app frames may be minified") || !strings.Contains(n[0], "release shop@1") {
		t.Errorf("processing notes %v", n)
	}
}

// Two builds with different minified names and columns group into one issue once symbolicated.
func TestSymbolicateGroupingAcrossBuilds(t *testing.T) {
	s := smSetup(t)
	for _, b := range []string{"a", "b"} {
		mp, _ := os.ReadFile("testdata/sourcemaps/" + b + ".min.js.map")
		js, _ := os.ReadFile("testdata/sourcemaps/" + b + ".min.js")
		s.upload(s.upKey, testBundle(t, nil,
			testFile{"_/_/assets/app.js", "~/assets/app-" + b + ".js", "minified_source", map[string]string{"Sourcemap": "app-" + b + ".js.map"}, js},
			testFile{"_/_/assets/app.js.map", "~/assets/app-" + b + ".js.map", "source_map", nil, mp}), "web@"+b)
	}
	for _, key := range []string{s.key, s.apiKey} { // api has no source maps
		for _, b := range []string{"a", "b"} {
			if r := s.send(envelopePath, key, envelopeOf(jsEvent(b, "https://x.io/assets/app-"+b+".js", "web@"+b, nil))); r.code != 200 {
				t.Fatal(r)
			}
		}
	}
	if iss := s.issues(s.webID); len(iss) != 1 || iss[0].Count != 2 {
		t.Errorf("symbolicated: %+v", iss)
	}
	if iss := s.issues(s.apiID); len(iss) != 2 {
		t.Errorf("minified (sanity check of the fixture): %+v", iss)
	}
}

func TestSourcemapAPI(t *testing.T) {
	s := smSetup(t)
	mp, _ := os.ReadFile("testdata/sourcemaps/a.min.js.map")
	s.upload(s.upKey, testBundle(t, nil,
		testFile{"_/_/a.js", "~/a.js", "minified_source", map[string]string{"debug-id": "aaaaaaaa-0000-4000-8000-000000000002"}, []byte("x")},
		testFile{"_/_/a.js.map", "~/a.js.map", "source_map", map[string]string{"debug-id": "aaaaaaaa-0000-4000-8000-000000000002"}, mp}), "web@1")
	base := "/api/v1/orgs/" + s.slug + "/projects/web/errors/sourcemaps"
	var out struct {
		Bundles []ArtifactBundle
		Used    int64
	}
	b, _ := json.Marshal(s.api("GET", base, s.user, nil))
	_ = json.Unmarshal(b, &out)
	if len(out.Bundles) != 1 || out.Bundles[0].Files != 2 || out.Bundles[0].SourceMaps != 1 || out.Bundles[0].DebugIDs != 1 ||
		out.Bundles[0].Release != "web@1" || out.Used != int64(len(mp)) {
		t.Fatalf("list %s", b)
	}
	id := out.Bundles[0].ID

	// Another org's owner cannot see or delete it.
	o := smSetup(t)
	for _, m := range []string{"GET", "DELETE"} {
		req := httptest.NewRequest(m, "/api/v1/orgs/"+s.slug+"/projects/web/errors/sourcemaps/"+id, nil)
		if m == "GET" {
			req = httptest.NewRequest(m, base, nil)
		}
		req.Header.Set("X-Requested-With", "pulseward")
		req.Header.Set("X-Test-User", o.user)
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Errorf("%s as outsider: %d", m, rec.Code)
		}
	}
	s.api("DELETE", base+"/"+id, s.user, nil)
	if n := s.count(`SELECT count(*) FROM errors.artifact_files WHERE project_id = $1`, s.webID); n != 0 {
		t.Errorf("files after delete: %d", n)
	}
	req := httptest.NewRequest("DELETE", base+"/"+id, io.NopCloser(strings.NewReader("")))
	req.Header.Set("X-Requested-With", "pulseward")
	req.Header.Set("X-Test-User", s.user)
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("delete twice: %d", rec.Code)
	}
}

// sourceMapsLimit is an org's source map limit as core/usage hands it out.
type sourceMapsLimitUsage struct {
	kernel.NopUsage
	org   string
	limit int64
}

func (u sourceMapsLimitUsage) Limit(_ context.Context, org, key string) (int64, bool, error) {
	return u.limit, org == u.org && key == sourceMapsLimit, nil
}

func TestSourcemapOrgLimit(t *testing.T) {
	s := smSetup(t)
	var orgID string
	if err := s.pool.QueryRow(context.Background(), `SELECT org_id::text FROM tenancy.projects WHERE id = $1`, s.webID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	s.mod.deps.Usage = sourceMapsLimitUsage{org: orgID, limit: 10}
	if q := s.api("GET", "/api/v1/orgs/"+s.slug+"/projects/web/errors/sourcemaps", s.user, nil)["quota"]; q != float64(10) {
		t.Fatalf("quota = %v, want the org's limit", q)
	}
	if r := s.chunks(s.upKey, false, []byte(strings.Repeat("x", 11))); r.code != 413 || !strings.Contains(r.body, "(0 MiB)") {
		t.Fatalf("chunk over the org's limit: %d %s", r.code, r.body)
	}
	s.mod.deps.Usage = sourceMapsLimitUsage{} // no limit set: the default
	if q := s.api("GET", "/api/v1/orgs/"+s.slug+"/projects/web/errors/sourcemaps", s.user, nil)["quota"]; q != float64(projectQuota) {
		t.Fatalf("quota = %v, want the default", q)
	}
}

// mapBundle is a bundle whose only file is a source map of size bytes, distinct by name.
func mapBundle(t *testing.T, name string, size int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range [][2]string{ // in this order: the same bundle must have the same checksum
		{"manifest.json", `{"files":{"a.map":{"type":"source_map","url":"~/` + name + `.js.map"}}}`},
		{"a.map", strings.Repeat("x", size)},
	} {
		w, err := zw.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, f[1])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSourcemapRotation(t *testing.T) {
	s := smSetup(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// bundles returns "<release>:<bundles>" of a project, sorted.
	bundles := func(project string) string {
		t.Helper()
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(string_agg(release || ':' || n, ' ' ORDER BY release), '') FROM
			(SELECT release, count(*) n FROM errors.artifact_bundles WHERE project_id = $1 GROUP BY 1) r`, project).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := func(web string) {
		t.Helper()
		if got := bundles(s.webID); got != web {
			t.Fatalf("bundles %q, want %q", got, web)
		}
	}
	age := func(release string, days int) {
		t.Helper()
		exec(`UPDATE errors.artifact_bundles SET created_at = now() - make_interval(days => $3), last_used_at = now() - make_interval(days => $3)
			WHERE project_id = $1 AND release = $2`, s.webID, release, days)
	}
	const size = 100_000
	for i, release := range []string{"v1", "v2", "v3"} {
		for _, pkg := range []string{"server", "client", "edge"} {
			s.upload(s.upKey, mapBundle(t, pkg+release, size), release)
		}
		age(release, 30-i)
	}
	// Another project's old release is not touched by this one's uploads.
	other := mapBundle(t, "other", size)
	s.chunks(s.apiUpKey, false, other)
	if res := s.assemble(s.apiUpKey, map[string]any{"checksum": sha(other), "chunks": []string{sha(other)}, "version": "v0", "projects": []string{"api"}}); res.State != "ok" {
		t.Fatal(res)
	}
	exec(`UPDATE errors.artifact_bundles SET created_at = now() - interval '60 days', last_used_at = now() - interval '60 days' WHERE project_id = $1`, s.apiID)

	var orgID string
	if err := s.pool.QueryRow(ctx, `SELECT org_id::text FROM tenancy.projects WHERE id = $1`, s.webID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	s.mod.deps.Usage = sourceMapsLimitUsage{org: orgID, limit: 9*size + size/2}

	// v1 is the oldest, but one of its packages is in use: v2 goes, with all three.
	exec(`UPDATE errors.artifact_bundles SET last_used_at = now() WHERE id = (SELECT id FROM errors.artifact_bundles WHERE project_id = $1 AND release = 'v1' LIMIT 1)`, s.webID)
	for _, pkg := range []string{"server", "client", "edge"} {
		s.upload(s.upKey, mapBundle(t, pkg+"v4", size), "v4")
	}
	want("v1:3 v3:3 v4:3")

	// An old build deployed again (its bundles are here already) counts as used: v1 goes before v3.
	age("v1", 5)
	v3 := mapBundle(t, "serverv3", size)
	if res := s.assemble(s.upKey, map[string]any{"checksum": sha(v3), "chunks": []string{sha(v3)}, "version": "v3"}); res.State != "ok" {
		t.Fatal(res)
	}
	s.upload(s.upKey, mapBundle(t, "serverv5", size), "v5")
	want("v3:3 v4:3 v5:1")

	// More than deleting could free: refused, and nothing is deleted.
	big := mapBundle(t, "big", 7*size)
	s.chunks(s.upKey, false, big)
	if res := s.assemble(s.upKey, map[string]any{"checksum": sha(big), "chunks": []string{sha(big)}, "version": "v6"}); res.State != "error" {
		t.Fatal(res)
	}
	want("v3:3 v4:3 v5:1")

	// Chunks make room too, and are refused when only recent releases are left.
	exec(`DELETE FROM errors.upload_chunks WHERE project_id = $1`, s.webID)
	if r := s.chunks(s.upKey, false, bytes.Repeat([]byte("c"), 4*size)); r.code != 200 {
		t.Fatal(r.code, r.body)
	}
	want("v4:3 v5:1")
	if r := s.chunks(s.upKey, false, bytes.Repeat([]byte("d"), 4*size)); r.code != 413 {
		t.Fatal(r.code, r.body)
	}
	want("v4:3 v5:1")
	if got := bundles(s.apiID); got != "v0:1" {
		t.Fatalf("other project: %q", got)
	}

	// The retention also keeps or deletes a release as a whole.
	age("v4", 100)
	exec(`UPDATE errors.artifact_bundles SET last_used_at = now() WHERE id = (SELECT id FROM errors.artifact_bundles WHERE project_id = $1 AND release = 'v4' LIMIT 1)`, s.webID)
	for _, w := range []string{"v4:3 v5:1", "v5:1"} {
		if _, _, err := s.mod.retainSourcemaps(ctx, time.Now().AddDate(0, 0, -90)); err != nil {
			t.Fatal(err)
		}
		want(w)
		age("v4", 100)
	}
}
