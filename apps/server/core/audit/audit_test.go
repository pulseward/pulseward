package audit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/a31labs/pulseward/apps/server/internal/db"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// fakeCore: X-Test-User signs in; every org slug resolves to orgs[slug]; Can allows "admin" only.
type fakeCore struct{ orgs map[string]string }

func (fakeCore) Authenticate(r *http.Request) (kernel.Principal, error) {
	if u := r.Header.Get("X-Test-User"); u != "" {
		return kernel.Principal{Kind: kernel.PrincipalUser, UserID: u}, nil
	}
	return kernel.Principal{}, kernel.ErrUnauthenticated
}
func (fakeCore) ResolveKey(context.Context, string, kernel.KeyKind, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}
func (f fakeCore) Org(_ context.Context, slug string) (kernel.Org, error) {
	if id, ok := f.orgs[slug]; ok {
		return kernel.Org{ID: id, Slug: slug}, nil
	}
	return kernel.Org{}, kernel.ErrNotFound
}
func (fakeCore) Project(context.Context, kernel.Org, string) (kernel.Project, error) {
	return kernel.Project{}, kernel.ErrNotFound
}
func (fakeCore) Can(_ context.Context, p kernel.Principal, perm string, _ kernel.Org, _ *kernel.Project) (bool, error) {
	return p.UserID == "admin" && perm == "audit.log.view", nil
}
func (fakeCore) InvitationEmail(context.Context, string) (string, error) {
	return "", kernel.ErrNotFound
}

type fakeDir struct{}

func (fakeDir) Users(_ context.Context, ids []string) (map[string]kernel.UserInfo, error) {
	out := map[string]kernel.UserInfo{}
	for _, id := range ids {
		out[id] = kernel.UserInfo{ID: id, Name: "Name " + id, Email: id + "@example.com"}
	}
	return out, nil
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func TestAuditLog(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	orgA, orgB := uuid(), uuid()
	core := fakeCore{orgs: map[string]string{"a": orgA, "b": orgB}}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler)}
	m := New(deps)
	m.SetDirectory(fakeDir{})
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	p.SetCore(core, core, core)
	if err := p.Add(m); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}

	userCtx := func(id string) context.Context {
		c := kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id})
		return kernel.WithMeta(c, kernel.RequestMeta{IP: "203.0.113.7", UserAgent: "test-agent"})
	}
	// 5 events in A by two actors, one in B, one by a key, one without principal.
	for i := range 5 {
		actor := []string{"u1", "u2"}[i%2]
		m.Record(userCtx(actor), kernel.AuditEvent{Action: fmt.Sprintf("tenancy.thing_%d.done", i), OrgID: orgA,
			TargetType: "thing", TargetID: fmt.Sprint(i), Meta: map[string]any{"n": i}})
	}
	m.Record(userCtx("u1"), kernel.AuditEvent{Action: "tenancy.other.done", OrgID: orgB})
	m.Record(kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalKey, KeyID: "k1"}), kernel.AuditEvent{Action: "errors.event.received", OrgID: orgA})
	m.Record(ctx, kernel.AuditEvent{Action: "system.job.ran", OrgID: orgA})
	m.Record(ctx, kernel.AuditEvent{Action: "bad.org.id", OrgID: "not-a-uuid"}) // logged, never panics or fails

	type page struct {
		Events []struct {
			ID, Action, IP, UserAgent string
			Actor                     struct{ Type, ID, Name, Email string }
			Meta                      map[string]any
		}
		Next *string
	}
	get := func(user, query string) (int, page) {
		req := httptest.NewRequest("GET", "/api/v1/orgs/a/audit"+query, nil)
		req.Header.Set("X-Test-User", user)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var pg page
		_ = json.Unmarshal(rec.Body.Bytes(), &pg)
		return rec.Code, pg
	}

	if code, _ := get("someone", ""); code != 404 {
		t.Fatalf("without audit.log.view: %d", code)
	}
	// Pagination over all 7 A events, newest first.
	var actions []string
	cursor := ""
	for range 10 {
		code, pg := get("admin", "?limit=3"+cursor)
		if code != 200 {
			t.Fatalf("list: %d", code)
		}
		for _, e := range pg.Events {
			actions = append(actions, e.Action)
		}
		if pg.Next == nil {
			break
		}
		cursor = "&before=" + *pg.Next
	}
	want := "system.job.ran,errors.event.received,tenancy.thing_4.done,tenancy.thing_3.done,tenancy.thing_2.done,tenancy.thing_1.done,tenancy.thing_0.done"
	if strings.Join(actions, ",") != want {
		t.Errorf("paged actions = %v", actions)
	}

	_, pg := get("admin", "?action=tenancy.&actor=u1")
	if len(pg.Events) != 3 {
		t.Fatalf("filtered = %+v", pg.Events)
	}
	e := pg.Events[0]
	if e.Actor.Type != "user" || e.Actor.ID != "u1" || e.Actor.Name != "Name u1" || e.Actor.Email != "u1@example.com" ||
		e.IP != "203.0.113.7" || e.UserAgent != "test-agent" || e.Meta["n"] != float64(4) || pg.Next != nil {
		t.Errorf("event = %+v", e)
	}
	// LIKE wildcards in the prefix are literal.
	if _, pg := get("admin", "?action=tenancy.thing%25"); len(pg.Events) != 0 {
		t.Errorf("wildcard matched %d events", len(pg.Events))
	}
	if _, pg := get("admin", "?action=errors."); len(pg.Events) != 1 || pg.Events[0].Actor.Type != "key" || pg.Events[0].Actor.ID != "k1" {
		t.Errorf("key actor = %+v", pg.Events)
	}
	if _, pg := get("admin", "?action=system."); len(pg.Events) != 1 || pg.Events[0].Actor.Type != "system" {
		t.Errorf("system actor = %+v", pg.Events)
	}
	if code, _ := get("admin", "?before=nope"); code != 422 {
		t.Errorf("bad cursor: %d", code)
	}
	if code, _ := get("admin", "?limit=0"); code != 422 {
		t.Errorf("bad limit: %d", code)
	}
}

func (fakeCore) ProjectsWith(context.Context, kernel.Principal, string, kernel.Org) ([]kernel.Project, error) {
	return nil, nil
}
