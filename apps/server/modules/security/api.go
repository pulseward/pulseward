// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Dashboard read API, org-wide (/api/v1/orgs/{org}/security/...): every query is limited to the
// projects the user may see (kernel.ProjectIDs, narrowed by ?project=). types.ts mirrors it.
//
//	GET   /overview?from&to                      -> Overview
//	GET   /events?from&to&type&outcome&severity&ip&account&service&env&route&country&reputation&agent&cursor -> {events, nextCursor, from, to}
//	      (from/to default to the last 24 hours; the response names the applied range)
//	GET   /findings?status&severity&rule&ip&account&wouldBlock&response&from&to&cursor      -> {findings, nextCursor}
//	      (from/to: created in the range, only when given)
//	GET   /findings/{id}                         -> {finding, evidence, actions, appRefused, rule, policy}
//	PATCH /findings/{id} {status?, assignee?}    -> {finding}   (security.findings.manage)
//	PATCH /findings {ids, status?, assignee?}    -> {updated, skipped} (security.findings.manage)
//	DELETE /findings?ids=a,b                     -> {deleted}   (security.settings.manage, audited)
//	GET   /actions?active&finding&type&q&cursor  -> {actions, nextCursor} (q: an IP (also matching ranges), account or text in value/reason)
//	GET   /ips/{ip}                              -> IPProfile (ip: address or 32-hex ip hash)
//	GET   /accounts/{account}                    -> AccountProfile (user ID, email or email hash; account= filters take an email too)
//	GET   /coverage                              -> integration coverage per project (coverage.go)
//	GET   /detection-rules                       -> {rules}: the detection rule catalog (names, titles, descriptions)
func (m *Module) registerAPI(r *kernel.Router) {
	const view = "security.overview.view"
	r.OrgWide("GET", "/overview", view, m.overview)
	r.OrgWide("GET", "/events", view, m.listEvents)
	r.OrgWide("GET", "/findings", view, m.listFindings)
	r.OrgWide("GET", "/findings/{id}", view, m.getFinding)
	r.OrgWide("PATCH", "/findings/{id}", "security.findings.manage", m.updateFinding)
	r.OrgWide("PATCH", "/findings", "security.findings.manage", m.bulkUpdateFindings)
	r.OrgWide("DELETE", "/findings", "security.settings.manage", m.deleteFindings)
	r.OrgWide("GET", "/actions", view, m.listActions)
	r.OrgWide("GET", "/ips/{ip}", view, m.ipProfile)
	r.OrgWide("GET", "/accounts/{account}", view, m.accountProfile)
	r.OrgWide("GET", "/coverage", view, m.coverage)
	r.OrgWide("GET", "/detection-rules", view, m.ruleCatalog)
}

func (m *Module) ruleCatalog(w http.ResponseWriter, r *http.Request) error {
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": allRules()})
	return nil
}

// ruleByName is the catalog entry of a detection rule.
func ruleByName(name string) (ruleInfo, bool) {
	for _, r := range allRules() {
		if r.Name == name {
			return r, true
		}
	}
	return ruleInfo{}, false
}

// checkFilters checks the ip and severity filters shared by /events and /findings: an ?ip= that is
// neither an address nor an ip hash would otherwise match rows without an IP.
func (m *Module) checkFilters(q url.Values) (ipHash string, err error) {
	bad := map[string]string{}
	if v := q.Get("ip"); v != "" {
		if ipHash, _ = m.ipFilter(v); ipHash == "" {
			bad["ip"] = "must be an IP address or IP hash"
		}
	}
	if v := q.Get("severity"); v != "" && !slices.Contains(severities, v) {
		bad["severity"] = "must be one of " + strings.Join(severities, ", ")
	}
	if len(bad) > 0 {
		return "", kernel.Invalid(bad)
	}
	return ipHash, nil
}

type args []any

func (a *args) add(v any) string { *a = append(*a, v); return "$" + strconv.Itoa(len(*a)) }

const pageSize = 50

func timeRange(r *http.Request) (from, to time.Time, err error) {
	q := r.URL.Query()
	to, from = time.Now().UTC(), time.Now().UTC().Add(-24*time.Hour)
	bad := map[string]string{}
	if s := q.Get("from"); s != "" {
		if from, err = time.Parse(time.RFC3339Nano, s); err != nil {
			bad["from"] = "must be an RFC 3339 time"
		}
	}
	if s := q.Get("to"); s != "" {
		if to, err = time.Parse(time.RFC3339Nano, s); err != nil {
			bad["to"] = "must be an RFC 3339 time"
		}
	}
	if len(bad) == 0 && !from.Before(to) {
		bad["from"] = "must be before to"
	}
	if len(bad) > 0 {
		return from, to, kernel.Invalid(bad)
	}
	return from, to, nil
}

// eventJSON is an event in the API (and an evidence snapshot, see snapshotSQL).
type eventJSON struct {
	ID          string          `json:"id"`
	ProjectID   string          `json:"projectId"`
	Project     string          `json:"project"`
	Timestamp   time.Time       `json:"timestamp"`
	Type        string          `json:"type"`
	Outcome     string          `json:"outcome"`
	Severity    string          `json:"severity"`
	ActorID     string          `json:"actorId"`
	EmailHash   string          `json:"emailHash"`
	IP          string          `json:"ip"`
	IPHash      string          `json:"ipHash"`
	Country     string          `json:"country"`
	Client      map[string]any  `json:"client"`
	Method      string          `json:"method"`
	Route       string          `json:"route"`
	Status      *int            `json:"status"`
	Service     string          `json:"service"`
	Environment string          `json:"environment"`
	Attributes  json.RawMessage `json:"attributes"`
	Reputation  []string        `json:"reputation"` // tags at ingest (reputation.go); absent in evidence snapshots taken before
}

// scanEvents reads rows of one snapshotSQL column.
func scanEvents(rows pgx.Rows, slug map[string]string) ([]eventJSON, error) {
	out := []eventJSON{}
	var raw []byte
	_, err := pgx.ForEachRow(rows, []any{&raw}, func() error {
		var e eventJSON
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		e.Project = slug[e.ProjectID]
		out = append(out, e)
		return nil
	})
	return out, err
}

// ipFilter turns an ?ip= value (an address or an ip hash) into the hash, or "" when invalid.
func (m *Module) ipFilter(v string) (hash string, ip string) {
	if ipHashRe.MatchString(v) {
		return v, ""
	}
	a, err := netip.ParseAddr(strings.TrimSpace(v))
	if err != nil {
		return "", ""
	}
	ip = a.Unmap().WithZone("").String()
	return m.ipHash(ip), ip
}

func encodeCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(s string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		ts, id, ok := strings.Cut(string(b), "|")
		if t, perr := time.Parse(time.RFC3339Nano, ts); ok && perr == nil && uuidRe.MatchString(id) {
			return t, id, nil
		}
	}
	return time.Time{}, "", kernel.Invalid(map[string]string{"cursor": "is invalid"})
}

func (m *Module) listEvents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	from, to, err := timeRange(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	ipHash, err := m.checkFilters(q)
	if err != nil {
		return err
	}
	// id: one event (the MCP fix target event:<id>); without from it is looked up over the whole
	// retention, a primary key probe per partition.
	id := q.Get("id")
	if id != "" && !uuidRe.MatchString(id) {
		return kernel.Invalid(map[string]string{"id": "must be an event ID (UUID)"})
	}
	if id != "" && q.Get("from") == "" {
		from = m.cutoff(time.Now())
	}
	var a args
	where := `project_id = ANY(` + a.add(kernel.ProjectIDs(ctx)) + `) AND timestamp >= ` + a.add(from) + ` AND timestamp < ` + a.add(to)
	if id != "" {
		where += ` AND id = ` + a.add(id) + `::uuid`
	}
	// type: one or several (comma) types, each exact or a prefix ending in * (auth.*,api.key.invalid
	// with outcome=failed are exactly the failed sign-ins the overview counts).
	if t := q.Get("type"); t != "" {
		list := strings.Split(t, ",")
		if len(list) > 50 {
			return kernel.Invalid(map[string]string{"type": "must list at most 50 types"})
		}
		exact, prefixes := []string{}, []string{}
		for _, v := range list {
			if p, ok := strings.CutSuffix(v, "*"); ok {
				prefixes = append(prefixes, db.EscapeLike(p)+"%")
			} else {
				exact = append(exact, v)
			}
		}
		where += ` AND (type = ANY(` + a.add(exact) + `) OR type LIKE ANY(` + a.add(prefixes) + `))`
	}
	// outcome: one or several (comma).
	if v := q.Get("outcome"); v != "" {
		list := strings.Split(v, ",")
		for _, o := range list {
			if !slices.Contains(outcomes, o) || len(list) > len(outcomes) {
				return kernel.Invalid(map[string]string{"outcome": "must be one or more (comma) of " + strings.Join(outcomes, ", ")})
			}
		}
		where += ` AND outcome = ANY(` + a.add(list) + `)`
	}
	for _, f := range [][2]string{{"severity", "severity"}, {"service", "service"}, {"env", "environment"}, {"route", "route"}, {"country", "country"}} {
		if v := q.Get(f[0]); v != "" {
			where += ` AND ` + f[1] + ` = ` + a.add(v)
		}
	}
	if ipHash != "" {
		where += ` AND ip_hash = ` + a.add(ipHash)
	}
	if v := q.Get("account"); v != "" {
		p := a.add(accountKey(v))
		where += ` AND (actor_id = ` + p + ` OR email_hash = ` + p + `)`
	}
	if v := q.Get("reputation"); v != "" { // a reputation tag (reputation.go)
		if !slices.Contains(repCategories, v) {
			return kernel.Invalid(map[string]string{"reputation": "must be one of " + strings.Join(repCategories, ", ")})
		}
		where += ` AND ` + a.add(v) + ` = ANY(reputation)`
	}
	switch v := q.Get("agent"); { // an AI agent category (agents.go) or any
	case v == "any":
		where += ` AND client->>'agentCategory' IS NOT NULL`
	case slices.Contains(agentCategories, v):
		where += ` AND client->>'agentCategory' = ` + a.add(v)
	case v != "":
		return kernel.Invalid(map[string]string{"agent": "must be one of " + strings.Join(agentCategories, ", ") + " or any"})
	}
	if c := q.Get("cursor"); c != "" {
		t, id, err := decodeCursor(c)
		if err != nil {
			return err
		}
		where += ` AND (timestamp, id) < (` + a.add(t) + `, ` + a.add(id) + `::uuid)`
	}
	// Each project in index order (events_time_idx), a page each, then merged: with project_id = ANY(...)
	// alone Postgres sorts every event in the range.
	page := ` ORDER BY timestamp DESC, id DESC LIMIT ` + strconv.Itoa(pageSize+1)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+snapshotSQL+` FROM unnest(`+a.add(kernel.ProjectIDs(ctx))+`::uuid[]) p(pid),
		LATERAL (SELECT * FROM security.events WHERE project_id = p.pid AND `+where+page+`) events`+page, a...)
	events, err := scanEvents(rows, kernel.ProjectSlugs(ctx))
	if err != nil {
		return fmt.Errorf("list events: %w", err)
	}
	var next *string
	if len(events) > pageSize {
		events = events[:pageSize]
		c := encodeCursor(events[pageSize-1].Timestamp, events[pageSize-1].ID)
		next = &c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "nextCursor": next, "from": from, "to": to})
	return nil
}

// bucket picks a chart interval of about 48 buckets.
func chartInterval(from, to time.Time) time.Duration {
	span := to.Sub(from) / 48
	for _, d := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 24 * time.Hour} {
		if span <= d {
			return d
		}
	}
	return 24 * time.Hour
}

type ipRow struct {
	IPHash  string `json:"ipHash"`
	IP      string `json:"ip"`
	Country string `json:"country"`
	Failed  int    `json:"failed"`
	Total   int    `json:"total"`
}

type accountRow struct {
	Account string `json:"account"`
	ActorID string `json:"actorId"`
	Failed  int    `json:"failed"`
	Total   int    `json:"total"`
}

// reportCount is the number of requests an access.would_block or refusal report (refusalReport)
// stands for (attributes.count, 1 to 1000000; the SDK reports repeats of a subject once a minute).
const reportCount = `CASE WHEN jsonb_typeof(attributes->'count') = 'number' THEN LEAST(GREATEST(round((attributes->>'count')::numeric), 1), 1000000)::bigint ELSE 1 END`

// knownIP is the SQL for an ip hash's raw address: stored in the events, else from a finding.
const knownIP = `COALESCE(max(host(ip)), (SELECT f.ip FROM security.findings f WHERE f.org_id = $4 AND f.project_id = ANY($1) AND f.subject_kind = 'ip'
	AND f.subject = ip_hash AND f.ip <> '' LIMIT 1), '')`

func (m *Module) overview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	from, to, err := timeRange(r)
	if err != nil {
		return err
	}
	ids, orgID := kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID
	interval := chartInterval(from, to)
	base := `FROM security.events WHERE project_id = ANY($1) AND timestamp >= $2 AND timestamp < $3`
	type point struct {
		T       time.Time `json:"t"`
		Total   int       `json:"total"`
		Failed  int       `json:"failed"`
		Blocked int       `json:"blocked"`
	}
	type country struct {
		Country string `json:"country"`
		Total   int    `json:"total"`
		Failed  int    `json:"failed"`
	}
	var out struct {
		Interval int64 `json:"interval"`
		Totals   struct {
			Events      int `json:"events"`
			FailedAuth  int `json:"failedAuth"`
			Logins      int `json:"logins"`
			Blocked     int `json:"blocked"`
			Denied      int `json:"denied"`
			IPs         int `json:"ips"`
			Accounts    int `json:"accounts"`
			OpenFinding int `json:"openFindings"`
			// ActiveBlocks: block actions in force now (project rows in scope plus the org-wide ones),
			// the rows of /actions?active=true&type=block; not bound to the range.
			ActiveBlocks int `json:"activeBlocks"`
		} `json:"totals"`
		Volume      []point        `json:"volume"`
		TopIPs      []ipRow        `json:"topIps"`
		TopAccounts []accountRow   `json:"topAccounts"`
		Countries   []country      `json:"countries"`
		BySeverity  map[string]int `json:"openBySeverity"`
		Findings    []findingJSON  `json:"recentFindings"`
		// SetUp: the projects in scope ever reported an event, have a finding (any time; events within
		// retention) or used a Security ingest key, e.g. the SDK's policy fetch (kernel.KeyActivity).
		SetUp bool `json:"setUp"`
		// Enforce: the slugs of the projects in scope where some setting blocks (a rule or a list with
		// action block); in the others everything only monitors. Manual blocks apply everywhere.
		Enforce  []string `json:"enforce"`
		Projects int      `json:"projects"`
		// WouldBlock: what rules and lists on monitor would have blocked in the range (or auto block
		// off): requests the SDKs' local rules would have refused (access.would_block events, each
		// carrying a count), findings whose automatic block was not created, and their distinct subjects.
		WouldBlock struct {
			Requests int `json:"requests"`
			Findings int `json:"findings"`
			Subjects int `json:"subjects"`
		} `json:"wouldBlock"`
		// SDK: the projects in scope running an older security SDK than this build's (sdk.go).
		SDK []outdatedSDK `json:"sdk"`
	}
	out.Interval = int64(interval.Seconds())
	t := &out.Totals
	b := &pgx.Batch{}
	b.Queue(`SELECT count(*), count(*) FILTER (WHERE `+failedAuthSQL+`), count(*) FILTER (WHERE type = 'auth.login.succeeded'),
		count(*) FILTER (WHERE outcome = 'blocked' AND `+notRefusedScan+`), count(*) FILTER (WHERE outcome = 'denied'),
		count(DISTINCT NULLIF(ip_hash, '')), count(DISTINCT NULLIF(COALESCE(NULLIF(email_hash, ''), actor_id), '')) `+base,
		ids, from, to).QueryRow(func(row pgx.Row) error {
		return row.Scan(&t.Events, &t.FailedAuth, &t.Logins, &t.Blocked, &t.Denied, &t.IPs, &t.Accounts)
	})
	b.Queue(`SELECT EXISTS (SELECT 1 FROM security.events WHERE project_id = ANY($1)) OR EXISTS (SELECT 1 FROM security.findings WHERE project_id = ANY($1))`,
		ids).QueryRow(func(row pgx.Row) error { return row.Scan(&out.SetUp) })
	b.Queue(`SELECT date_bin($4, timestamp, $2) AS t, count(*), count(*) FILTER (WHERE `+failedAuthSQL+`),
		count(*) FILTER (WHERE outcome IN ('blocked', 'denied') AND `+notRefusedScan+`) `+base+` GROUP BY 1 ORDER BY 1`, ids, from, to, interval).Query(func(rows pgx.Rows) error {
		pts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[point])
		out.Volume = fill(pts, from, to, interval, func(t time.Time) point { return point{T: t} }, func(p point) time.Time { return p.T })
		return err
	})
	b.Queue(`SELECT ip_hash, `+knownIP+`, max(country), count(*) FILTER (WHERE outcome IN ('failed', 'denied', 'blocked') AND `+notRefusedScan+`) AS bad, count(*)
		`+base+` AND ip_hash <> '' GROUP BY ip_hash ORDER BY bad DESC, count(*) DESC LIMIT 10`, ids, from, to, orgID).Query(func(rows pgx.Rows) error {
		var err error
		out.TopIPs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ipRow])
		return err
	})
	b.Queue(`SELECT COALESCE(NULLIF(email_hash, ''), actor_id) AS acc, max(actor_id), count(*) FILTER (WHERE `+failedAuthSQL+`) AS failed, count(*)
		`+base+` AND (email_hash <> '' OR actor_id <> '') GROUP BY acc HAVING count(*) FILTER (WHERE `+failedAuthSQL+`) > 0
		ORDER BY failed DESC, count(*) DESC LIMIT 10`, ids, from, to).Query(func(rows pgx.Rows) error {
		var err error
		out.TopAccounts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[accountRow])
		return err
	})
	b.Queue(`SELECT country, count(*), count(*) FILTER (WHERE `+failedAuthSQL+`) `+base+` AND country <> '' GROUP BY country
		ORDER BY count(*) DESC LIMIT 20`, ids, from, to).Query(func(rows pgx.Rows) error {
		var err error
		out.Countries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[country])
		return err
	})
	wb := &out.WouldBlock
	b.Queue(`WITH ev AS (SELECT `+reportCount+` AS n, CASE WHEN attributes->>'subjectKind' = 'account'
			THEN 'account:' || COALESCE(NULLIF(email_hash, ''), NULLIF(actor_id, '')) ELSE 'ip:' || NULLIF(ip_hash, '') END AS subject
			`+base+` AND type = '`+wouldBlockType+`'),
		fi AS (SELECT subject_kind || ':' || subject AS subject FROM security.findings WHERE project_id = ANY($1) AND details ? 'wouldBlock'
			AND created_at >= $2 AND created_at < $3)
		SELECT COALESCE((SELECT sum(n) FROM ev), 0), (SELECT count(*) FROM fi),
			(SELECT count(DISTINCT subject) FROM (SELECT subject FROM ev UNION ALL SELECT subject FROM fi) x)`,
		ids, from, to).QueryRow(func(row pgx.Row) error { return row.Scan(&wb.Requests, &wb.Findings, &wb.Subjects) })
	out.BySeverity = map[string]int{}
	out.Enforce, out.Projects = []string{}, len(ids)
	b.Queue(`SELECT count(*) FROM security.actions WHERE (project_id = ANY($1) OR org_id = $2) AND type = 'block'
		AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, ids, orgID).QueryRow(func(row pgx.Row) error { return row.Scan(&t.ActiveBlocks) })
	b.Queue(`SELECT severity, count(*) FROM security.findings WHERE project_id = ANY($1) AND `+statusSQL+` = 'open' GROUP BY 1`,
		ids).Query(func(rows pgx.Rows) error {
		var s string
		var n int
		_, err := pgx.ForEachRow(rows, []any{&s, &n}, func() error { out.BySeverity[s] = n; t.OpenFinding += n; return nil })
		return err
	})
	if err := m.deps.Pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("overview: %w", err)
	}
	slugs := kernel.ProjectSlugs(ctx)
	for _, id := range ids { // ponytail: one settings query per project in scope; one query if orgs grow to hundreds
		ps, err := m.settings(ctx, m.deps.Pool, id)
		if err != nil {
			return err
		}
		if ps.blocks() {
			out.Enforce = append(out.Enforce, slugs[id])
		}
	}
	if out.Findings, _, err = m.findings(ctx, statusSQL+` = 'open'`, nil, 5); err != nil {
		return err
	}
	if ka, ok := m.tenancy.(kernel.KeyActivity); ok && !out.SetUp {
		if out.SetUp, err = ka.IngestKeyUsed(ctx, ids, "security"); err != nil {
			return err
		}
	}
	if out.SDK, err = m.outdatedSDKs(ctx, ids); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// fill returns one point per bucket from from to to, taking existing ones from pts.
func fill[T any](pts []T, from, to time.Time, step time.Duration, zero func(time.Time) T, at func(T) time.Time) []T {
	have := map[int64]T{}
	for _, p := range pts {
		have[at(p).Unix()] = p
	}
	out := []T{}
	for t := from; t.Before(to) && len(out) < 1000; t = t.Add(step) {
		if p, ok := have[t.Unix()]; ok {
			out = append(out, p)
		} else {
			out = append(out, zero(t))
		}
	}
	return out
}

// Findings

type findingJSON struct {
	ID          string          `json:"id"`
	ShortID     string          `json:"shortId"` // <PROJECT>-SEC-<n>, addresses the finding like its id
	Number      int64           `json:"-"`
	ProjectID   string          `json:"-"`
	Project     string          `json:"project"`
	Projects    []string        `json:"projects"`
	Rule        string          `json:"rule"`
	Severity    string          `json:"severity"`
	Title       string          `json:"title"`
	SubjectKind string          `json:"subjectKind"`
	Subject     string          `json:"subject"`
	IP          string          `json:"ip"`
	Country     string          `json:"country"`
	Details     json.RawMessage `json:"details"`
	Status      string          `json:"status"`
	Response    string          `json:"response"` // responseSQL: blocked | app_blocked | would_block | none
	AssigneeID  *string         `json:"-"`
	Assignee    *kernel.Person  `json:"assignee"`
	EventCount  int             `json:"eventCount"`
	FirstSeen   time.Time       `json:"firstSeen"`
	LastSeen    time.Time       `json:"lastSeen"`
	StatusAt    time.Time       `json:"statusChangedAt"`
	CreatedAt   time.Time       `json:"createdAt"`
}

const findingCols = `id::text, project_id::text, projects::text[], rule, severity, title, subject_kind, subject, ip, country, details,
	` + statusSQL + `, assignee_id::text, event_count, first_seen, last_seen, status_changed_at, created_at, number, ` + responseSQL

// statusSQL is a finding's status as the API shows it: an open one whose subject was blocked without
// anyone acting is auto_handled. Derived, never stored: detection and the unique index keep treating
// it as open. The newest covering block decides, so it is open again once someone revoked that block
// or the subject went on after it expired; without a block, the SDK's own refusal counts. Rules that
// say the attacker already got in stay open: a block does not undo that.
// shortcut: appBlocked stays set once the SDK refused, so a rule put back on monitor later does not
// reopen its finding; store the last detection's outcome if that matters.
const statusSQL = `CASE WHEN status = 'open' AND rule NOT IN ('account_takeover', 'compromise_after_attack', 'token_reuse')
	AND COALESCE((SELECT a.revoked_at IS NULL AND (a.expires_at IS NULL OR a.expires_at >= security.findings.last_seen)
		FROM security.actions a WHERE a.type = 'block' AND ((a.finding_id = security.findings.id AND a.automatic)
			OR a.id = (security.findings.details->>'blockedBy')::uuid) ORDER BY a.created_at DESC LIMIT 1), details ? 'appBlocked')
	THEN 'auto_handled' ELSE status END`

// responseSQL: what was done about a finding, next to its triage status. blocked: a block action
// names it (automatic or from the dashboard) or its subject was already blocked (details.blockedBy);
// app_blocked: the SDK refused the subject locally (details.appBlocked); would_block: its rule was on
// monitor (details.wouldBlock); none: detected only.
const responseSQL = `CASE WHEN details ? 'blockedBy' OR EXISTS (SELECT 1 FROM security.actions a WHERE a.finding_id = security.findings.id AND a.type = 'block')
	THEN 'blocked' WHEN details ? 'appBlocked' THEN 'app_blocked' WHEN details ? 'wouldBlock' THEN 'would_block' ELSE 'none' END`

var findingResponses = []string{"blocked", "app_blocked", "would_block", "none"}

func scanFinding(row pgx.CollectableRow) (findingJSON, error) {
	var f findingJSON
	err := row.Scan(&f.ID, &f.ProjectID, &f.Projects, &f.Rule, &f.Severity, &f.Title, &f.SubjectKind, &f.Subject, &f.IP, &f.Country,
		&f.Details, &f.Status, &f.AssigneeID, &f.EventCount, &f.FirstSeen, &f.LastSeen, &f.StatusAt, &f.CreatedAt, &f.Number, &f.Response)
	return f, err
}

// findings lists the visible findings matching where (extra args after $1 = project IDs), newest
// activity first, with project slugs and assignees resolved.
func (m *Module) findings(ctx context.Context, where string, extra []any, limit int) ([]findingJSON, bool, error) {
	a := append(args{kernel.ProjectIDs(ctx)}, extra...)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+findingCols+` FROM security.findings WHERE project_id = ANY($1) AND `+where+
		` ORDER BY last_seen DESC, id DESC LIMIT `+strconv.Itoa(limit+1), a...)
	list, err := pgx.CollectRows(rows, scanFinding)
	if err != nil {
		return nil, false, fmt.Errorf("list findings: %w", err)
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	return list, more, m.decorate(ctx, list)
}

// decorate resolves project slugs (only visible ones) and assignees.
func (m *Module) decorate(ctx context.Context, list []findingJSON) error {
	slug := kernel.ProjectSlugs(ctx)
	var ids []string
	for i := range list {
		f := &list[i]
		f.Project = slug[f.ProjectID]
		f.ShortID = kernel.ShortID(f.Project, shortTag, f.Number)
		var vis []string
		for _, p := range f.Projects {
			if s, ok := slug[p]; ok {
				vis = append(vis, s)
			}
		}
		f.Projects = vis
		if f.AssigneeID != nil && !slices.Contains(ids, *f.AssigneeID) {
			ids = append(ids, *f.AssigneeID)
		}
	}
	if len(ids) == 0 || m.dir == nil {
		return nil
	}
	users, err := m.dir.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("assignees: %w", err)
	}
	org := kernel.OrgFrom(ctx)
	for i := range list {
		f := &list[i]
		if f.AssigneeID == nil {
			continue
		}
		u, ok := users[*f.AssigneeID]
		p := &kernel.Person{ID: *f.AssigneeID, Former: !ok}
		if ok {
			proj := kernel.Project{ID: f.ProjectID, OrgID: org.ID}
			can, err := m.tenancy.UserCan(ctx, u.ID, "security.overview.view", org, &proj)
			if err != nil {
				return fmt.Errorf("assignee access: %w", err)
			}
			if can {
				p.Name, p.AvatarURL = u.Name, u.AvatarURL
			} else {
				p.Former = true
			}
		}
		f.Assignee = p
	}
	return nil
}

// findingStatuses are the stored statuses triage can set; the list also filters by auto_handled (statusSQL).
var findingStatuses = []string{"open", "acknowledged", "resolved", "false_positive", "dismissed"}

func (m *Module) listFindings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	ipHash, err := m.checkFilters(q)
	if err != nil {
		return err
	}
	var a args
	a.add(nil) // $1 is the project IDs (findings)
	where := "true"
	switch s := q.Get("status"); s {
	case "", "all":
	case "active":
		where += ` AND ` + statusSQL + ` IN ('open', 'acknowledged')`
	default:
		list := strings.Split(s, ",")
		for _, v := range list {
			if v != "auto_handled" && !slices.Contains(findingStatuses, v) {
				return kernel.Invalid(map[string]string{"status": "is invalid"})
			}
		}
		where += ` AND ` + statusSQL + ` = ANY(` + a.add(list) + `)`
	}
	if s := q.Get("severity"); s != "" {
		where += ` AND severity = ` + a.add(s)
	}
	if s := q.Get("rule"); s != "" {
		if _, ok := ruleByName(s); !ok {
			return kernel.Invalid(map[string]string{"rule": "is not a known rule (GET /detection-rules lists them)"})
		}
		where += ` AND rule = ` + a.add(s)
	}
	if ipHash != "" {
		where += ` AND subject_kind = 'ip' AND subject = ` + a.add(ipHash)
	}
	// q: text in the title, rule ("brute force" finds brute_force_ip) or IP, or an exact IP, account
	// (an email is hashed like stored values) or short ID.
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		if len(s) > 200 {
			return kernel.Invalid(map[string]string{"q": "must be at most 200 characters"})
		}
		text := a.add(db.Contains(strings.ReplaceAll(s, " ", "_")))
		or := `replace(title, ' ', '_') ILIKE ` + text + ` OR rule ILIKE ` + text + ` OR ip ILIKE ` + a.add(db.Contains(s)) +
			` OR (subject_kind = 'account' AND subject = ` + a.add(accountKey(s)) + `)`
		if hash, _ := m.ipFilter(s); hash != "" {
			or += ` OR (subject_kind = 'ip' AND subject = ` + a.add(hash) + `)`
		}
		if p, n, ok := kernel.ResolveShortID(s, shortTag, kernel.ProjectsFrom(ctx)); ok {
			or += ` OR (project_id = ` + a.add(p.ID) + ` AND number = ` + a.add(n) + `)`
		}
		where += ` AND (` + or + `)`
	}
	if s := q.Get("account"); s != "" {
		where += ` AND subject_kind = 'account' AND subject = ` + a.add(accountKey(s))
	}
	switch q.Get("wouldBlock") {
	case "true": // findings whose automatic block was not created (rule on monitor)
		where += ` AND details ? 'wouldBlock'`
	case "":
	default:
		return kernel.Invalid(map[string]string{"wouldBlock": "must be true or absent"})
	}
	if s := q.Get("response"); s != "" {
		list := strings.Split(s, ",")
		for _, v := range list {
			if !slices.Contains(findingResponses, v) {
				return kernel.Invalid(map[string]string{"response": "must be a comma list of blocked, app_blocked, would_block, none"})
			}
		}
		where += ` AND (` + responseSQL + `) = ANY(` + a.add(list) + `)`
	}
	if q.Get("from") != "" || q.Get("to") != "" { // created in the range (the overview's wouldBlock counts)
		from, to, err := timeRange(r)
		if err != nil {
			return err
		}
		where += ` AND created_at >= ` + a.add(from) + ` AND created_at < ` + a.add(to)
	}
	if s := q.Get("assignee"); s != "" {
		if s == "me" {
			pr, _ := kernel.PrincipalFrom(ctx)
			s = pr.UserID
		}
		if !uuidRe.MatchString(s) {
			return kernel.Invalid(map[string]string{"assignee": "is invalid"})
		}
		where += ` AND assignee_id = ` + a.add(s)
	}
	if c := q.Get("cursor"); c != "" {
		t, id, err := decodeCursor(c)
		if err != nil {
			return err
		}
		where += ` AND (last_seen, id) < (` + a.add(t) + `, ` + a.add(id) + `::uuid)`
	}
	limit := pageSize
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > pageSize {
			return kernel.Invalid(map[string]string{"limit": "must be a number from 1 to " + strconv.Itoa(pageSize)})
		}
		limit = n
	}
	list, more, err := m.findings(ctx, where, a[1:], limit)
	if err != nil {
		return err
	}
	var next *string
	if more {
		c := encodeCursor(list[len(list)-1].LastSeen, list[len(list)-1].ID)
		next = &c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"findings": list, "nextCursor": next})
	return nil
}

var errFindingNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Finding not found.")

// shortTag marks a finding's short ID (kernel.ShortID): WEB-SEC-12.
const shortTag = "SEC"

// finding returns the finding with id (UUID or short ID) among the request's projects.
func (m *Module) finding(ctx context.Context, id string) (findingJSON, error) {
	where, arg := `id = $2`, []any{id}
	if p, n, ok := kernel.ResolveShortID(id, shortTag, kernel.ProjectsFrom(ctx)); ok {
		where, arg = `project_id = $2 AND number = $3`, []any{p.ID, n}
	} else if !uuidRe.MatchString(id) {
		return findingJSON{}, errFindingNotFound
	}
	list, _, err := m.findings(ctx, where, arg, 1)
	if err != nil {
		return findingJSON{}, err
	}
	if len(list) == 0 {
		return findingJSON{}, errFindingNotFound
	}
	return list[0], nil
}

func (m *Module) getFinding(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f, err := m.finding(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT event FROM security.finding_events WHERE finding_id = $1 AND project_id = ANY($2)
		ORDER BY timestamp DESC, event_id DESC`, f.ID, kernel.ProjectIDs(ctx))
	evidence, err := scanEvents(rows, kernel.ProjectSlugs(ctx))
	if err != nil {
		return fmt.Errorf("evidence: %w", err)
	}
	// Its actions, and the earlier block that already covered its subject (details.blockedBy).
	var resp struct {
		BlockedBy  string `json:"blockedBy"`
		AppBlocked string `json:"appBlocked"`
	}
	_ = json.Unmarshal(f.Details, &resp)
	actions, _, err := m.actions(ctx, `(finding_id = $2 OR id::text = $3)`, []any{f.ID, resp.BlockedBy}, 100)
	if err != nil {
		return err
	}
	// The requests the SDK refused locally since (its rule on block): access.blocked of the subject with reason rule.
	var appRefused *int64
	if resp.AppBlocked != "" {
		if err := m.deps.Pool.QueryRow(ctx, `SELECT COALESCE(sum(`+reportCount+`), 0)::bigint FROM security.events
			WHERE org_id = $1 AND project_id = ANY($2) AND timestamp >= $3 AND (ip_hash = $4 OR email_hash = $4 OR actor_id = $4)
			AND type = 'access.blocked' AND attributes->>'reason' = 'rule' AND attributes->>'rule' = $5`,
			kernel.OrgFrom(ctx).ID, kernel.ProjectIDs(ctx), f.FirstSeen, f.Subject, resp.AppBlocked).Scan(&appRefused); err != nil {
			return fmt.Errorf("refused by the app: %w", err)
		}
	}
	// The rule's description and its action in the raising project explain what the finding did and
	// did not cause (monitor: detected, not blocked).
	ri, _ := ruleByName(f.Rule)
	ps, err := m.settings(ctx, m.deps.Pool, f.ProjectID)
	if err != nil {
		return err
	}
	// An app block came from an SDK rule: that rule's action, not the one of sdk_detection.
	rules, acting := ps.effectiveRules(), f.Rule
	if _, ok := rules[resp.AppBlocked]; ok {
		acting = resp.AppBlocked
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"finding": f, "evidence": evidence, "actions": actions, "appRefused": appRefused,
		"rule":   map[string]string{"name": f.Rule, "title": ri.Title, "description": ri.Description},
		"policy": map[string]any{"action": rules[acting].Action}})
	return nil
}

// updateFinding is triage: status and assignee (not audited, like issue triage in Errors). An
// assignee must be able to see the finding's project.
// findingUpdate is the body of PATCH /findings[/{id}]: a new status and/or assignee.
type findingUpdate struct {
	Status   *string `json:"status"`
	Assignee *string `json:"assignee"` // user ID, "me", "" unassigns
}

// checkUpdate validates in for the findings it applies to (the assignee must see each of their
// projects) and turns "me" into the caller's ID.
func (m *Module) checkUpdate(ctx context.Context, in *findingUpdate, list []findingJSON) error {
	bad := map[string]string{}
	if in.Status == nil && in.Assignee == nil {
		bad["status"] = "set status or assignee"
	}
	if in.Status != nil && !slices.Contains(findingStatuses, *in.Status) {
		bad["status"] = "must be open, acknowledged, resolved, false_positive or dismissed"
	}
	if in.Assignee != nil && *in.Assignee != "" {
		if *in.Assignee == "me" {
			pr, _ := kernel.PrincipalFrom(ctx)
			*in.Assignee = pr.UserID
		}
		org := kernel.OrgFrom(ctx)
		ok := uuidRe.MatchString(*in.Assignee)
		var seen []string
		for _, f := range list {
			if !ok || slices.Contains(seen, f.ProjectID) {
				continue
			}
			seen = append(seen, f.ProjectID)
			proj := kernel.Project{ID: f.ProjectID, OrgID: org.ID}
			var err error
			ok, err = m.tenancy.UserCan(ctx, *in.Assignee, "security.overview.view", org, &proj)
			if err != nil {
				return fmt.Errorf("assignee access: %w", err)
			}
		}
		if !ok {
			bad["assignee"] = "must be a member who can see the project of every selected finding"
			if len(list) == 1 {
				bad["assignee"] = "must be a member who can see this project"
			}
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	return nil
}

// applyUpdate stores a checked update; conflict = reopening would duplicate an open finding.
func (m *Module) applyUpdate(ctx context.Context, f findingJSON, in findingUpdate) (conflict bool, err error) {
	_, err = m.deps.Pool.Exec(ctx, `UPDATE security.findings SET
		status_changed_at = CASE WHEN $2::text IS NOT NULL AND $2 <> status THEN now() ELSE status_changed_at END,
		status = COALESCE($2, status),
		assignee_id = CASE WHEN $3::text IS NULL THEN assignee_id ELSE NULLIF($3, '')::uuid END
		WHERE id = $1`, f.ID, in.Status, in.Assignee)
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "23505" {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("update finding: %w", err)
	}
	if in.Status != nil && *in.Status == "resolved" && f.Status != "resolved" {
		proj := kernel.Project{ID: f.ProjectID, OrgID: kernel.OrgFrom(ctx).ID, Slug: f.Project}
		for _, p := range kernel.ProjectsFrom(ctx) {
			if p.ID == f.ProjectID {
				proj = p
			}
		}
		m.notifyFinding(ctx, kernel.OrgFrom(ctx), proj, f.ID, "finding.resolved", false)
	}
	return false, nil
}

func (m *Module) updateFinding(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f, err := m.finding(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in findingUpdate
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := m.checkUpdate(ctx, &in, []findingJSON{f}); err != nil {
		return err
	}
	conflict, err := m.applyUpdate(ctx, f, in)
	if err != nil {
		return err
	}
	if conflict {
		return kernel.Errorf(http.StatusConflict, "conflict", "Another open finding exists for this rule and subject.")
	}
	m.notifyAssigned(ctx, f, in.Assignee)
	if f, err = m.finding(ctx, f.ID); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"finding": f})
	return nil
}

// maxBulkFindings caps the findings of one bulk request (the list loads 50 per page).
const maxBulkFindings = 500

// bulkIDs checks the finding IDs of a bulk request.
func bulkIDs(ids []string) error {
	if len(ids) == 0 || len(ids) > maxBulkFindings {
		return kernel.Invalid(map[string]string{"ids": fmt.Sprintf("select 1 to %d findings", maxBulkFindings)})
	}
	for _, id := range ids {
		if !uuidRe.MatchString(id) {
			return kernel.Invalid(map[string]string{"ids": "must be finding IDs"})
		}
	}
	return nil
}

// bulkUpdateFindings applies one update to several findings. Findings outside the projects where the
// caller may triage (the router narrows ProjectIDs) and reopenings that would duplicate an open
// finding are skipped.
func (m *Module) bulkUpdateFindings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		IDs []string `json:"ids"`
		findingUpdate
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := bulkIDs(in.IDs); err != nil {
		return err
	}
	list, _, err := m.findings(ctx, `id = ANY($2)`, []any{in.IDs}, maxBulkFindings)
	if err != nil {
		return err
	}
	if err := m.checkUpdate(ctx, &in.findingUpdate, list); err != nil {
		return err
	}
	updated := 0
	var assigned []findingJSON // newly assigned to in.Assignee: one summary notice for all of them
	for _, f := range list {
		conflict, err := m.applyUpdate(ctx, f, in.findingUpdate)
		if err != nil {
			return err
		}
		if !conflict {
			updated++
			if in.Assignee != nil && *in.Assignee != "" && (f.AssigneeID == nil || *f.AssigneeID != *in.Assignee) {
				assigned = append(assigned, f)
			}
		}
	}
	m.notifyBulkAssigned(ctx, assigned, in.findingUpdate)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"updated": updated, "skipped": len(in.IDs) - updated})
	return nil
}

// deleteFindings deletes findings with their evidence (?ids=a,b); actions keep their rows without the
// link. Audited: a deleted false positive no longer suppresses its rule and subject.
func (m *Module) deleteFindings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if err := bulkIDs(ids); err != nil {
		return err
	}
	org := kernel.OrgFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `DELETE FROM security.findings WHERE project_id = ANY($1) AND id = ANY($2)
		RETURNING id::text, project_id::text, rule, severity, title, status`, kernel.ProjectIDs(ctx), ids)
	var deleted []kernel.AuditEvent
	var id, pid, rule, severity, title, status string
	if _, err := pgx.ForEachRow(rows, []any{&id, &pid, &rule, &severity, &title, &status}, func() error {
		deleted = append(deleted, kernel.AuditEvent{Action: "security.finding.deleted", OrgID: org.ID, ProjectID: pid,
			TargetType: "finding", TargetID: id, Meta: map[string]any{"rule": rule, "severity": severity, "title": title, "status": status}})
		return nil
	}); err != nil {
		return fmt.Errorf("delete findings: %w", err)
	}
	for _, d := range deleted {
		m.deps.Audit.Record(ctx, d)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deleted": len(deleted)})
	return nil
}

// Profiles: everything about one IP or account across the visible projects.

type countRow struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type profileStats struct {
	FirstSeen *time.Time     `json:"firstSeen"`
	LastSeen  *time.Time     `json:"lastSeen"`
	Events    int            `json:"events"`
	Failed    int            `json:"failedAuth"`
	Succeeded int            `json:"logins"`
	Denied    int            `json:"denied"`
	Blocked   int            `json:"blocked"`
	Types     []countRow     `json:"types"`
	Countries []countRow     `json:"countries"`
	Projects  []string       `json:"projects"`
	Client    map[string]any `json:"client"` // of the latest event
}

// stats aggregates the visible events matching where ($1 project IDs, $2 org ID, $3 value).
func (m *Module) stats(ctx context.Context, where string, value string, b *pgx.Batch, s *profileStats) {
	a := []any{kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID, value}
	base := ` FROM security.events WHERE org_id = $2 AND project_id = ANY($1) AND ` + where
	slug := kernel.ProjectSlugs(ctx)
	b.Queue(`SELECT min(timestamp), max(timestamp), count(*), count(*) FILTER (WHERE `+failedAuthSQL+`),
		count(*) FILTER (WHERE type = 'auth.login.succeeded'), count(*) FILTER (WHERE outcome = 'denied'),
		count(*) FILTER (WHERE outcome = 'blocked' AND `+notRefusedScan+`), COALESCE(array_agg(DISTINCT project_id::text), '{}')`+base, a...).QueryRow(func(row pgx.Row) error {
		var ids []string
		err := row.Scan(&s.FirstSeen, &s.LastSeen, &s.Events, &s.Failed, &s.Succeeded, &s.Denied, &s.Blocked, &ids)
		s.Projects = []string{}
		for _, id := range ids {
			s.Projects = append(s.Projects, slug[id])
		}
		return err
	})
	b.Queue(`SELECT type, count(*)`+base+` GROUP BY 1 ORDER BY 2 DESC LIMIT 15`, a...).Query(func(rows pgx.Rows) error {
		var err error
		s.Types, err = pgx.CollectRows(rows, pgx.RowToStructByPos[countRow])
		return err
	})
	b.Queue(`SELECT country, count(*)`+base+` AND country <> '' GROUP BY 1 ORDER BY 2 DESC LIMIT 15`, a...).Query(func(rows pgx.Rows) error {
		var err error
		s.Countries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[countRow])
		return err
	})
	b.Queue(`SELECT client`+base+` ORDER BY timestamp DESC LIMIT 1`, a...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			if err := rows.Scan(&s.Client); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// appBlockedUntil is when the last local block of the subject ends that an app's SDK reported
// (detection.<rule>, outcome blocked), nil without one in force. A block ends early when its rule
// leaves block or when someone lifts the subject's local blocks (a clear, or revoking a block).
func (m *Module) appBlockedUntil(ctx context.Context, where, value, kind string, actions []actionJSON) (*time.Time, error) {
	var lifted time.Time
	for _, a := range actions {
		if a.Type == "clear" && a.CreatedAt.After(lifted) {
			lifted = a.CreatedAt
		}
		if a.Type == "block" && a.RevokedAt != nil && a.RevokedAt.After(lifted) {
			lifted = *a.RevokedAt
		}
	}
	// The attributes come from the app: only numbers count, capped at the longest block a rule may have.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT project_id::text, type,
			max(timestamp + make_interval(secs => LEAST(GREATEST((attributes->>'blockSeconds')::numeric, 0), 2592000)::float8))
		FROM security.events WHERE org_id = $2 AND project_id = ANY($1) AND `+where+` AND type LIKE 'detection.%' AND outcome = 'blocked'
		AND attributes->>'subjectKind' = $4 AND jsonb_typeof(attributes->'blockSeconds') = 'number' AND timestamp > $5
		GROUP BY 1, 2`, kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID, value, kind, lifted)
	type block struct {
		Project, Type string
		Until         time.Time
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[block])
	if err != nil {
		return nil, fmt.Errorf("local blocks: %w", err)
	}
	var last *time.Time
	for _, b := range blocks {
		if !b.Until.After(time.Now()) || (last != nil && !b.Until.After(*last)) {
			continue
		}
		ps, err := m.settings(ctx, m.deps.Pool, b.Project)
		if err != nil {
			return nil, err
		}
		if ps.effectiveRules()[strings.TrimPrefix(b.Type, "detection.")].Action == "block" {
			last = &b.Until
		}
	}
	return last, nil
}

func (m *Module) ipProfile(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	hash, ip := m.ipFilter(r.PathValue("ip"))
	if hash == "" {
		return kernel.Invalid(map[string]string{"ip": "must be an IP address or IP hash"})
	}
	var out struct {
		IP       string        `json:"ip"`
		IPHash   string        `json:"ipHash"`
		Stats    profileStats  `json:"stats"`
		Accounts []accountRow  `json:"accounts"`
		Findings []findingJSON `json:"findings"`
		Actions  []actionJSON  `json:"actions"`
		// Reputation: tags the IP's events got at ingest plus, when a project in view has reputation
		// on, what the lists say now (datacenter by the latest event's ASN).
		Reputation []string `json:"reputation"`
		// AppBlockedUntil: see appBlockedUntil.
		AppBlockedUntil *time.Time `json:"appBlockedUntil"`
	}
	out.IPHash = hash
	var stored []string
	var repOn bool
	b := &pgx.Batch{}
	m.stats(ctx, `ip_hash = $3`, hash, b, &out.Stats)
	b.Queue(`SELECT COALESCE(NULLIF(email_hash, ''), actor_id) AS acc, max(actor_id), count(*) FILTER (WHERE `+failedAuthSQL+`), count(*)
		FROM security.events WHERE org_id = $2 AND project_id = ANY($1) AND ip_hash = $3 AND (email_hash <> '' OR actor_id <> '')
		GROUP BY acc ORDER BY 4 DESC LIMIT 20`, kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID, hash).Query(func(rows pgx.Rows) error {
		var err error
		out.Accounts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[accountRow])
		return err
	})
	b.Queue(`SELECT COALESCE(array_agg(DISTINCT t), '{}') FROM security.events, unnest(reputation) t WHERE org_id = $2 AND project_id = ANY($1) AND ip_hash = $3`,
		kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID, hash).QueryRow(func(row pgx.Row) error { return row.Scan(&stored) })
	// The lists' current answer only where a project in view uses reputation: the lists are downloaded
	// for any org that turned it on, and an org that did not should not see them.
	b.Queue(`SELECT EXISTS (SELECT 1 FROM security.policies WHERE project_id = ANY($1) AND reputation)`, kernel.ProjectIDs(ctx)).
		QueryRow(func(row pgx.Row) error { return row.Scan(&repOn) })
	if ip == "" {
		b.Queue(`SELECT COALESCE((SELECT host(ip) FROM security.events WHERE org_id = $1 AND project_id = ANY($3) AND ip_hash = $2 AND ip IS NOT NULL LIMIT 1),
			(SELECT f.ip FROM security.findings f WHERE f.org_id = $1 AND project_id = ANY($3) AND f.subject_kind = 'ip' AND f.subject = $2 AND f.ip <> '' LIMIT 1), '')`,
			kernel.OrgFrom(ctx).ID, hash, kernel.ProjectIDs(ctx)).QueryRow(func(row pgx.Row) error { return row.Scan(&ip) })
	}
	if err := m.deps.Pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("ip profile: %w", err)
	}
	out.IP = ip
	var now []string
	if repOn {
		addr, _ := netip.ParseAddr(ip)
		asn, _ := out.Stats.Client["asn"].(float64)
		now = m.rep.tags(addr, uint32(asn))
	}
	out.Reputation = []string{}
	for _, c := range repCategories { // fixed order
		if slices.Contains(stored, c) || slices.Contains(now, c) {
			out.Reputation = append(out.Reputation, c)
		}
	}
	var err error
	if out.Findings, _, err = m.findings(ctx, `subject_kind = 'ip' AND subject = $2`, []any{hash}, 50); err != nil {
		return err
	}
	out.Actions = []actionJSON{}
	if ip != "" {
		if out.Actions, _, err = m.actions(ctx, `((kind = 'ip' AND value = $2) OR (kind = 'cidr' AND $2::inet <<= value::cidr))`, []any{ip}, 50); err != nil {
			return err
		}
	}
	if out.AppBlockedUntil, err = m.appBlockedUntil(ctx, `ip_hash = $3`, hash, "ip", out.Actions); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// accountKey is how events store an account: an email as its hash (like the SDK), else the user ID
// or hash as given. Lets the dashboard address an account by email.
func accountKey(v string) string {
	if strings.Contains(v, "@") {
		sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(v))))
		return hex.EncodeToString(sum[:])
	}
	return v
}

type userLink struct {
	Project string `json:"project"`
	UserID  string `json:"userId"`
	URL     string `json:"url"`
}

func (m *Module) accountProfile(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	acc := strings.TrimSpace(r.PathValue("account"))
	if acc == "" || len(acc) > 200 {
		return kernel.Invalid(map[string]string{"account": "is invalid"})
	}
	var out struct {
		Account     string        `json:"account"`
		ActorIDs    []string      `json:"actorIds"`
		EmailHashes []string      `json:"emailHashes"`
		Stats       profileStats  `json:"stats"`
		IPs         []ipRow       `json:"ips"`
		Findings    []findingJSON `json:"findings"`
		Actions     []actionJSON  `json:"actions"`
		UserLinks   []userLink    `json:"userLinks"` // the user's page in each app that set a user link
		// AppBlockedUntil: see appBlockedUntil.
		AppBlockedUntil *time.Time `json:"appBlockedUntil"`
	}
	acc = accountKey(acc)
	out.Account = acc
	where := `(actor_id = $3 OR email_hash = $3)`
	ids, orgID := kernel.ProjectIDs(ctx), kernel.OrgFrom(ctx).ID
	b := &pgx.Batch{}
	m.stats(ctx, where, acc, b, &out.Stats)
	b.Queue(`SELECT COALESCE(array_agg(DISTINCT actor_id) FILTER (WHERE actor_id <> ''), '{}'),
		COALESCE(array_agg(DISTINCT email_hash) FILTER (WHERE email_hash <> ''), '{}')
		FROM security.events WHERE org_id = $2 AND project_id = ANY($1) AND `+where, ids, orgID, acc).QueryRow(func(row pgx.Row) error {
		return row.Scan(&out.ActorIDs, &out.EmailHashes)
	})
	b.Queue(`SELECT ip_hash, `+strings.Replace(knownIP, "$4", "$2", 1)+`, max(country), count(*) FILTER (WHERE `+failedAuthSQL+`), count(*)
		FROM security.events WHERE org_id = $2 AND project_id = ANY($1) AND `+where+` AND ip_hash <> ''
		GROUP BY ip_hash ORDER BY 5 DESC LIMIT 20`, ids, orgID, acc).Query(func(rows pgx.Rows) error {
		var err error
		out.IPs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ipRow])
		return err
	})
	out.UserLinks = []userLink{}
	slug := kernel.ProjectSlugs(ctx)
	b.Queue(`SELECT DISTINCT e.project_id::text, e.actor_id, p.user_link FROM security.events e
		JOIN security.policies p ON p.project_id = e.project_id AND p.user_link <> ''
		WHERE e.org_id = $2 AND e.project_id = ANY($1) AND e.actor_id <> '' AND (e.actor_id = $3 OR e.email_hash = $3) LIMIT 20`,
		ids, orgID, acc).Query(func(rows pgx.Rows) error {
		var l userLink
		var projectID, tmpl string
		_, err := pgx.ForEachRow(rows, []any{&projectID, &l.UserID, &tmpl}, func() error {
			l.Project, l.URL = slug[projectID], userURL(tmpl, l.UserID)
			out.UserLinks = append(out.UserLinks, l)
			return nil
		})
		return err
	})
	if err := m.deps.Pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("account profile: %w", err)
	}
	keys := slices.Compact(slices.Sorted(slices.Values(append(append([]string{acc}, out.ActorIDs...), out.EmailHashes...))))
	var err error
	if out.Findings, _, err = m.findings(ctx, `subject_kind = 'account' AND subject = ANY($2)`, []any{keys}, 50); err != nil {
		return err
	}
	if out.Actions, _, err = m.actions(ctx, `kind = 'account' AND value = ANY($2)`, []any{keys}, 50); err != nil {
		return err
	}
	if out.AppBlockedUntil, err = m.appBlockedUntil(ctx, where, acc, "account", out.Actions); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}
