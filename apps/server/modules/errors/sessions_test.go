// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"fmt"
	"testing"
	"time"
)

// Sessions are counted per release and environment: started once, crashed once however often the
// SDK sends the ended session again; a release needs no event to be listed.
func TestReleaseSessions(t *testing.T) {
	a := newAlertEnv(t)
	send := func(typ, body string) {
		t.Helper()
		if code, b := a.apiEnv.raw("POST", envelopePath, a.key, "", []byte("{}\n{\"type\":\""+typ+"\"}\n"+body+"\n")); code != 200 {
			t.Fatalf("%s: %d %s", body, code, b)
		}
	}
	one := func(sid, more, env string) {
		t.Helper()
		send("session", fmt.Sprintf(`{"sid":%q,%s,"started":"2026-12-01T10:00:00Z","attrs":{"release":"shop@2","environment":%q}}`, sid, more, env))
	}
	one("s1", `"init":true,"status":"ok"`, "production")
	one("s1", `"status":"unhandled","errors":1`, "production")
	one("s1", `"status":"unhandled","errors":1`, "production") // sent again on a user change
	one("s2", `"init":true,"status":"ok"`, "")                 // production
	one("s2", `"status":"exited","errors":1`, "")
	one("s3", `"init":true,"status":"crashed"`, "staging")
	send("sessions", `{"aggregates":[{"started":"2026-12-01T10:00:00Z","exited":90,"errored":5,"crashed":2,"unhandled":1},{"exited":-5}],"attrs":{"release":"api@1"}}`)
	send("sessions", `{"aggregates":[{"crashed":1e30},{"exited":1e30}],"attrs":{"release":"huge@1"}}`)
	send("session", `{"sid":"x","init":true,"attrs":{}}`) // no release
	send("session", `{"init":"yes"}`)                     // malformed
	send("session", `nonsense`)

	list := func(q string) map[string]Release {
		t.Helper()
		out := map[string]Release{}
		for _, r := range apiGet[struct{ Releases []Release }](a.apiEnv, a.o.base("web")+"/releases"+q, a.o.owner).Releases {
			out[r.Version] = r
		}
		return out
	}
	check := func(what string, r Release, sessions, crashed int64) {
		t.Helper()
		if r.Sessions != sessions || r.CrashedSessions != crashed {
			t.Errorf("%s: %d sessions, %d crashed, want %d, %d", what, r.Sessions, r.CrashedSessions, sessions, crashed)
		}
	}
	all := list("")
	if len(all) != 3 {
		t.Fatalf("releases %+v", all)
	}
	check("shop@2", all["shop@2"], 3, 2)
	check("api@1", all["api@1"], 98, 3)
	check("huge@1", all["huge@1"], maxSessionCount, maxSessionCount)
	a.ingest(a.key, ev("E", "x", map[string]any{"release": "shop@2", "environment": "staging"}))
	staging := list("?env=staging")
	if len(staging) != 1 || staging["shop@2"].EventCount != 1 {
		t.Errorf("staging %+v", staging)
	}
	check("staging", staging["shop@2"], 1, 1)
	check("production", list("?env=production")["shop@2"], 2, 1)
	for q, want := range map[string][2]int64{"": {3, 2}, "?env=production": {2, 1}} {
		d := apiGet[ReleaseDetail](a.apiEnv, a.o.base("web")+"/releases/shop@2"+q, a.o.owner)
		check("detail "+q, d.Releases[0], want[0], want[1])
	}
	other := a.org("web")
	a.want("GET", other.base("web")+"/releases/shop@2", other.owner, nil, 404)

	// Known pairs keep counting once the project has too many rows for the day; new ones do not.
	a.exec(`INSERT INTO errors.release_sessions (project_id, day, release, environment)
		SELECT $1, (now() AT TIME ZONE 'UTC')::date, 'shop@2', 'e' || g FROM generate_series(1, $2::int) g`, a.webID, maxSessionRows)
	one("s4", `"init":true`, "production")
	one("s5", `"init":true`, "new")
	check("full", list("")["shop@2"], 4, 2)

	// Retention deletes old days, deleting the release the rest.
	a.exec(`UPDATE errors.release_sessions SET day = day - 100 WHERE project_id = $1 AND environment = 'staging'`, a.webID)
	if _, _, _, err := a.m.retain(t.Context(), time.Now().AddDate(0, 0, -90), a.webID); err != nil {
		t.Fatal(err)
	}
	check("after retention", list("")["shop@2"], 3, 1)
	a.exec(`DELETE FROM errors.releases WHERE project_id = $1`, a.webID)
	if got := a.raw(t, `SELECT count(*) FROM errors.release_sessions WHERE project_id = $1`); got != 0 {
		t.Errorf("%d rows left", got)
	}
}
