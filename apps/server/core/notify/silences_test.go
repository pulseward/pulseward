// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type product string

func (p product) Info() kernel.Info              { return kernel.Info{ID: string(p), Label: string(p)} }
func (product) Migrations() fs.FS                { return nil }
func (product) Permissions() []kernel.Permission { return nil }
func (product) Register(*kernel.Router) error    { return nil }
func (e *env) project(o org, slug string) kernel.Project {
	e.t.Helper()
	e.want("POST", "/api/v1/orgs/"+o.Slug+"/projects", o.owner, map[string]string{"name": slug, "slug": slug}, 201)
	p, err := e.ten.Project(context.Background(), o.Org, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) silence(o org, body map[string]any) silenceJSON {
	e.t.Helper()
	var r struct{ Silence silenceJSON }
	if err := json.Unmarshal(e.want("POST", base(o)+"/silences", o.owner, body, 201), &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Silence
}

// lastDelivery is the status and silence of the newest delivery to channel id.
func (e *env) lastDelivery(id string) (status string, silence *string) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT status, silence_id::text FROM notify.deliveries WHERE channel_id = $1
		ORDER BY created_at DESC, id DESC LIMIT 1`, id).Scan(&status, &silence); err != nil {
		e.t.Fatal(err)
	}
	return status, silence
}

func TestSilences(t *testing.T) {
	e := setup(t)
	e.m.SetCore(nil, e.ten, []kernel.Module{e.m, product("errors"), product("uptime")})
	ctx := context.Background()
	o := e.org()
	b := base(o)
	web, api := e.project(o, "web"), e.project(o, "api")
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in"})
	in := time.Now().Add(time.Hour)

	// Permissions: viewers list, only the manage permission creates; strangers see nothing.
	viewer := e.member(o, kernel.RoleViewer)
	e.want("GET", b+"/silences", viewer, nil, 200)
	e.want("POST", b+"/silences", viewer, map[string]any{"endsAt": in}, 404)
	e.want("GET", b+"/silences", e.user(), nil, 404)

	// Validation.
	for body, field := range map[string]string{
		`{}`:                                 "endsAt",
		`{"endsAt": "2020-01-01T00:00:00Z"}`: "endsAt",
		`{"endsAt": "` + time.Now().Add(31*24*time.Hour).Format(time.RFC3339) + `"}`:                                  "endsAt",
		`{"endsAt": "` + in.Format(time.RFC3339) + `", "startsAt": "` + in.Add(time.Hour).Format(time.RFC3339) + `"}`: "endsAt",
		`{"endsAt": "` + in.Format(time.RFC3339) + `", "sources": ["notify"]}`:                                        "sources",
		`{"endsAt": "` + in.Format(time.RFC3339) + `", "projectIds": ["00000000-0000-7000-8000-000000000001"]}`:       "projectIds",
		`{"endsAt": "` + in.Format(time.RFC3339) + `", "name": "` + strings.Repeat("x", 101) + `"}`:                   "name",
	} {
		var v map[string]any
		_ = json.Unmarshal([]byte(body), &v)
		var res struct {
			Error struct{ Fields map[string]string }
		}
		_ = json.Unmarshal(e.want("POST", b+"/silences", o.owner, v, 422), &res)
		if res.Error.Fields[field] == "" {
			t.Errorf("%s: fields %v, want %s", body, res.Error.Fields, field)
		}
	}

	notify := func(source string, p *kernel.Project) (string, *string) {
		t.Helper()
		n := sample.Notification
		n.Source, n.Project = source, p
		if err := e.m.Notify(ctx, o.Org, []string{hook.ID}, n); err != nil {
			t.Fatal(err)
		}
		return e.lastDelivery(hook.ID)
	}

	// Errors in project web only.
	s := e.silence(o, map[string]any{"name": "Deploy", "endsAt": in, "sources": []string{"errors", "errors"}, "projectIds": []string{web.ID}})
	if s.State != "active" || len(s.Sources) != 1 || len(s.ProjectIDs) != 1 {
		t.Fatalf("created %+v", s)
	}
	if st, sid := notify("errors", &web); st != "silenced" || sid == nil || *sid != s.ID {
		t.Fatalf("errors/web: %s %v", st, sid)
	}
	for _, c := range []struct {
		source string
		p      *kernel.Project
	}{{"uptime", &web}, {"errors", &api}, {"errors", nil}} {
		if st, _ := notify(c.source, c.p); st != "pending" {
			t.Errorf("%s/%v: %s, want pending", c.source, c.p, st)
		}
	}
	// Tests are never silenced, neither rule tests through Notify nor channel tests.
	n := sample.Notification
	n.Event = "test"
	_ = e.m.Notify(ctx, o.Org, []string{hook.ID}, n)
	if st, _ := e.lastDelivery(hook.ID); st != "pending" {
		t.Errorf("rule test: %s", st)
	}
	e.want("POST", b+"/channels/"+hook.ID+"/test", o.owner, nil, 200)
	if st, _ := e.lastDelivery(hook.ID); st != "sent" {
		t.Errorf("channel test: %s", st)
	}

	// The silenced delivery is never sent, and the log filters it.
	before := e.rc.count()
	e.due()
	_ = e.m.deliverDue(ctx)
	var res struct{ Deliveries []deliveryJSON }
	_ = json.Unmarshal(e.want("GET", b+"/deliveries?status=silenced", o.owner, nil, 200), &res)
	if len(res.Deliveries) != 1 || res.Deliveries[0].SilenceName == nil || *res.Deliveries[0].SilenceName != "Deploy" {
		t.Fatalf("silenced log: %+v", res.Deliveries)
	}
	if got := e.rc.count() - before; got != 4 { // the 4 pending ones (3 + rule test)
		t.Fatalf("sent %d, want 4", got)
	}

	// An org-wide silence covers notifications without a project too.
	all := e.silence(o, map[string]any{"endsAt": in})
	if st, sid := notify("uptime", nil); st != "silenced" || *sid != all.ID {
		t.Fatalf("org-level: %s", st)
	}

	// Another org: neither visible nor applied.
	o2 := e.org()
	hook2 := e.create(o2, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in"})
	_ = e.m.Notify(ctx, o2.Org, []string{hook2.ID}, sample.Notification)
	if st, _ := e.lastDelivery(hook2.ID); st != "pending" {
		t.Fatalf("other org silenced: %s", st)
	}
	var l2 struct{ Silences []silenceJSON }
	_ = json.Unmarshal(e.want("GET", base(o2)+"/silences", o2.owner, nil, 200), &l2)
	if len(l2.Silences) != 0 {
		t.Fatalf("other org lists %d silences", len(l2.Silences))
	}
	e.want("POST", base(o2)+"/silences/"+all.ID+"/end", o2.owner, nil, 404)
	e.want("DELETE", base(o2)+"/silences/"+all.ID, o2.owner, nil, 404)
	e.want("POST", base(o2)+"/silences", o2.owner, map[string]any{"endsAt": in, "projectIds": []string{web.ID}}, 422)

	// End now: delivered again; ending twice or deleting an active one is a conflict.
	e.want("POST", b+"/silences/"+all.ID+"/end", o.owner, nil, 200)
	e.want("POST", b+"/silences/"+all.ID+"/end", o.owner, nil, 409)
	e.want("DELETE", b+"/silences/"+s.ID, o.owner, nil, 409)
	e.want("POST", b+"/silences/"+s.ID+"/end", o.owner, nil, 200)
	if st, _ := notify("errors", &web); st != "pending" {
		t.Fatalf("after end: %s", st)
	}

	// Window edges: upcoming does not apply yet and can be deleted (not ended); past ends do not apply.
	up := e.silence(o, map[string]any{"startsAt": in, "endsAt": in.Add(time.Hour)})
	if up.State != "upcoming" {
		t.Fatalf("state %s", up.State)
	}
	if st, _ := notify("errors", nil); st != "pending" {
		t.Fatalf("upcoming applied: %s", st)
	}
	e.want("POST", b+"/silences/"+up.ID+"/end", o.owner, nil, 409)
	if _, err := e.pool.Exec(ctx, `UPDATE notify.silences SET starts_at = now() - interval '2 hours', ends_at = now() - interval '1 second' WHERE id = $1`, up.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notify("errors", nil); st != "pending" {
		t.Fatalf("expired applied: %s", st)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE notify.silences SET starts_at = now(), ends_at = now() + interval '1 minute' WHERE id = $1`, up.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notify("errors", nil); st != "silenced" {
		t.Fatalf("starting now not applied: %s", st)
	}
	del := e.silence(o, map[string]any{"startsAt": in, "endsAt": in.Add(time.Hour), "name": "Later"})
	e.want("DELETE", b+"/silences/"+del.ID, o.owner, nil, 204)

	var l struct{ Silences []silenceJSON }
	_ = json.Unmarshal(e.want("GET", b+"/silences", viewer, nil, 200), &l)
	if len(l.Silences) != 3 || l.Silences[0].ID != up.ID || l.Silences[0].State != "active" || l.Silences[1].EndedAt == nil {
		t.Fatalf("list %+v", l.Silences)
	}

	a := e.aud.json()
	for _, want := range []string{`"notify.silence.created"`, `"notify.silence.ended"`, `"notify.silence.deleted"`, `"name":"Deploy"`, `"projects":1`, `"sources":["errors"]`} {
		if !strings.Contains(a, want) {
			t.Errorf("audit lacks %s", want)
		}
	}
}

type fakeDir map[string]kernel.UserInfo

func (d fakeDir) Users(context.Context, []string) (map[string]kernel.UserInfo, error) { return d, nil }

func TestSilenceHidesFormerMembers(t *testing.T) {
	e := setup(t)
	o := e.org()
	gone := e.user()
	e.m.SetCore(fakeDir{o.owner: {ID: o.owner, Name: "Olga"}, gone: {ID: gone, Name: "Gina"}}, e.ten, nil)
	sl := e.silence(o, map[string]any{"name": "Deploy", "endsAt": time.Now().Add(time.Hour)})
	if sl.CreatedBy == nil || sl.CreatedBy.Name != "Olga" {
		t.Fatalf("created by %+v", sl.CreatedBy)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE notify.silences SET created_by = $2 WHERE id = $1`, sl.ID, gone); err != nil {
		t.Fatal(err)
	}
	if b := string(e.want("GET", base(o)+"/silences", o.owner, nil, 200)); strings.Contains(b, "Gina") || !strings.Contains(b, `"former":true`) {
		t.Errorf("former member: %s", b)
	}
}

// A silence holds back alerts, but not the recovery of an alert that went out before it: an
// incident at the receiver would stay open.
func TestSilenceLetsRecoveriesThrough(t *testing.T) {
	e := setup(t)
	e.m.SetCore(nil, e.ten, []kernel.Module{e.m, product("uptime")})
	o := e.org()
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in"})
	send := func(key string, sev kernel.Severity) string {
		t.Helper()
		n := sample.Notification
		n.Source, n.Project, n.DedupKey, n.Severity = "uptime", nil, key, sev
		if err := e.m.Notify(context.Background(), o.Org, []string{hook.ID}, n); err != nil {
			t.Fatal(err)
		}
		st, _ := e.lastDelivery(hook.ID)
		return st
	}
	send("before", kernel.SeverityCritical)
	e.silence(o, map[string]any{"endsAt": time.Now().Add(time.Hour)})
	for _, c := range []struct {
		key  string
		sev  kernel.Severity
		want string
	}{
		{"before", kernel.SeverityCritical, "silenced"}, // a repeat
		{"before", kernel.SeverityResolved, "pending"},
		{"before", kernel.SeverityResolved, "silenced"}, // already resolved
		{"during", kernel.SeverityCritical, "silenced"},
		{"during", kernel.SeverityResolved, "silenced"}, // nobody heard of the alert
		{"", kernel.SeverityResolved, "silenced"},
	} {
		if got := send(c.key, c.sev); got != c.want {
			t.Errorf("%q %s: %s, want %s", c.key, c.sev, got, c.want)
		}
	}
}
