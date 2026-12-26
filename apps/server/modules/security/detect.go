// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Platform detection: after a batch is stored (in the background, see detector), every rule a new event matches is evaluated for the
// event's subject (IP or account) over the rule's window, across all projects (apps) of the
// organization. A rule over its limit raises a finding, or updates the open one for the same
// rule and subject (dedup). A subject whose finding was marked a false positive in the last 24
// hours, or resolved in the last 30 minutes, raises nothing (suppression, cooldown).
//
// The SDK runs its own rules in the app and blocks there in real time (model.go sdkRules); its
// detections arrive as detection.* events. One of a rule that is also a platform rule joins that
// rule's finding (sharedRule), the others become findings through sdk_detection.

type platformRule struct {
	Name, Title, Description string
	Severity                 string // "" = the event's severity (sdk_detection)
	Subject                  string // ip | account
	// Victim: the subject is the target of others' failures, which strangers can cause. Its
	// automatic account blocks let through IPs the account signed in from (exceptKnownIps). Not for
	// takeover or token reuse: the attacker already signed in, so their IP is known.
	Victim bool
	// ReportOnly: its findings never block (see ruleInfo.ReportOnly).
	ReportOnly bool
	Unit       string // what Measure counts, for the evidence summary
	Match      func(*event) bool
	Where      string // SQL predicate on security.events
	// Measure is the SQL aggregate compared with the limit. It may use $4 (the event's country)
	// and $5 (the event's id); {col} in Where and Measure is the subject's column.
	Measure string
	Default ruleConfig
}

var platformRules = []*platformRule{
	{
		Name: "brute_force_ip", Title: "Brute force from an IP", Severity: "high", Subject: "ip", Unit: "failed sign-ins",
		Description: "Failed sign-ins and code checks from one IP across all apps.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(*)",
		Default: rc(true, 20, 600, 3600), // shared with the SDK: same defaults

	},
	{
		Name: "brute_force_account", Title: "Brute force on an account", Severity: "high", Subject: "account", Victim: true, Unit: "failed sign-ins",
		Description: "Failed sign-ins for one account across all apps.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(*)",
		Default: rc(true, 10, 600, 900), // shared with the SDK: same defaults

	},
	{
		Name: "credential_stuffing", Title: "Credential stuffing", Severity: "critical", Subject: "ip", Unit: "accounts",
		Description: "Failed sign-ins for many different accounts from one IP.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL,
		Measure: "count(DISTINCT NULLIF(COALESCE(NULLIF(email_hash, ''), actor_id), ''))",
		Default: rc(true, 5, 600, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "distributed_attack", Title: "Distributed attack on an account", Severity: "high", Subject: "account", Victim: true, Unit: "IPs",
		Description: "Failed sign-ins for one account from many different IPs.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(DISTINCT NULLIF(ip_hash, ''))",
		Default: rc(true, 5, 1800, 0),
	},
	{
		Name: "multi_app", Title: "Attack across several apps", Severity: "high", Subject: "ip", Unit: "apps",
		Description: "Failed sign-ins from one IP in several projects (at least 5 failures).",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL,
		Measure: "CASE WHEN count(*) >= 5 THEN count(DISTINCT project_id) ELSE 0 END",
		Default: rc(true, 2, 1800, 0),
	},
	{
		Name: "impossible_travel", Title: "Impossible travel", Severity: "medium", Subject: "account", Unit: "countries",
		Description: "Successful sign-ins of one account from different countries within the window (needs IP geolocation, on by default).",
		Match:       func(e *event) bool { return e.Type == "auth.login.succeeded" && e.Country != "" },
		Where:       "type = 'auth.login.succeeded' AND country <> ''", Measure: "count(DISTINCT country)",
		Default: rc(true, 2, 7200, 0),
	},
	{
		Name: "new_country", Title: "Sign-in from a new country", Severity: "low", Subject: "account", Unit: "new country",
		Description: "A successful sign-in from a country the account has not signed in from within the window (needs IP geolocation, on by default).",
		Match:       func(e *event) bool { return e.Type == "auth.login.succeeded" && e.Country != "" },
		Where:       "type = 'auth.login.succeeded' AND country <> ''",
		Measure:     "(count(*) FILTER (WHERE country <> $4::text) > 0 AND count(*) FILTER (WHERE country = $4::text AND timestamp < $5::timestamptz) = 0)::int",
		Default:     rc(true, 1, 30*86400, 0),
	},
	{
		Name: "api_hammering", Title: "API hammering", Severity: "medium", Subject: "ip", Unit: "rate limited requests",
		Description: "Rate limited or abusive API requests from one IP.",
		Match:       func(e *event) bool { return e.Type == "rate.limited" || e.Type == "api.abuse" },
		Where:       "type IN ('rate.limited', 'api.abuse')", Measure: "count(*)",
		Default: rc(true, 20, 300, 0),
	},
	{
		Name: "probing", Title: "Unusual denials (probing)", Severity: "medium", Subject: "ip", Unit: "denied requests",
		Description: "Access denials, unauthenticated calls, rejected input and unknown routes from one IP: endpoint enumeration or permission probing.",
		// Not embedded cross-site loads: a third-party page could otherwise get its visitors blocked.
		Match:   func(e *event) bool { return probingEvent(e) && !e.embedded() },
		Where:   probingSQL + " AND attributes->'embedded' IS DISTINCT FROM 'true'::jsonb",
		Measure: "count(*)", Default: rc(true, 30, 600, 900), // shared with the SDK: same defaults
	},
	{
		Name: "scanner", Title: "Vulnerability scanner", Severity: "high", Subject: "ip", Unit: "scanner requests",
		Description: "Requests for files no app serves (/.env, /.git/, ...) from one IP, reported as access.scanner or with such a route.",
		Match:       scannerEvent, Where: scannerSQL, Measure: "count(*)",
		Default: rc(true, 3, 600, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "adaptive_probing", Title: "Rapid probing of many endpoints", Severity: "high", Subject: "ip", Unit: "distinct routes",
		Description: "Many different failing routes from one IP in a short time (denials, unauthenticated calls, rejected input, unknown routes, scanner paths): the breadth of an automated or AI-driven reconnaissance. A search engine crawling broken links can trip it: raise the limit or turn the rule off for such traffic.",
		// The events of probing and scanner, but only with a route, never embedded cross-site
		// subresource loads (a third-party page could otherwise open findings against its visitors,
		// whichever event type it provokes) and never SDK reports (detection.*): no requests of their own. Signed-in actors are left to
		// authz_probe and the adapters' automatic 401/403 reports (attributes.auto) are skipped: an
		// expired session or a missing permission on a page of many resources is no recon.
		Match: func(e *event) bool {
			return e.Route != "" && e.ActorID == "" && e.EmailHash == "" && !e.auto() && !e.embedded() && !strings.HasPrefix(e.Type, "detection.") &&
				(probingEvent(e) || scannerEvent(e))
		},
		Where: "route <> '' AND actor_id = '' AND email_hash = '' AND attributes->'auto' IS DISTINCT FROM 'true'::jsonb AND attributes->'embedded' IS DISTINCT FROM 'true'::jsonb AND type NOT LIKE 'detection.%' AND (" +
			probingSQL + " OR " + scannerSQL + ")",
		Measure: "count(DISTINCT route)",
		Default: rc(true, 15, 120, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "cross_site_probing", Title: "Cross-site probing", Severity: "medium", Subject: "ip", Unit: "cross-site requests", ReportOnly: true,
		Description: "Scanner paths and failing routes loaded as cross-site subresources (attributes.embedded) from one IP, which scanner and rapid probing leave out: a scanner faking the Sec-Fetch headers, or a third-party page making its visitors' browsers load them. Findings only, never an automatic block, since a stranger's page can cause these events: check the evidence and block the IP from the finding if it is a scanner.",
		// The embedded twin of scanner and adaptive_probing; the adapters' automatic 401/403
		// reports (a hotlinked protected image) and SDK reports do not count.
		Match: func(e *event) bool {
			return e.embedded() && e.Route != "" && !e.auto() && !strings.HasPrefix(e.Type, "detection.") &&
				(probingEvent(e) || e.Type == "access.scanner" || scannerRoute.MatchString(e.Route))
		},
		Where: "attributes->'embedded' = 'true'::jsonb AND route <> '' AND attributes->'auto' IS DISTINCT FROM 'true'::jsonb AND type NOT LIKE 'detection.%' AND (" +
			probingSQL + " OR type = 'access.scanner' OR route ~ '" + scannerRoutePattern + "')",
		Measure: "count(*)",
		Default: rc(true, 30, 600, 0), // ten times scanner's limit
	},
	{
		Name: "enumeration", Title: "Account enumeration", Severity: "high", Subject: "ip", Unit: "unknown accounts",
		Description: "Sign-ins, resets or links requested for accounts that do not exist (attributes.reason unknown_user) from one IP.",
		Match:       func(e *event) bool { return strings.HasPrefix(e.Type, "auth.") && e.reason() == "unknown_user" },
		Where:       "type LIKE 'auth.%' AND attributes->>'reason' = 'unknown_user'", Measure: "count(*)",
		Default: rc(true, 10, 600, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "signup_flood", Title: "Sign-up flood", Severity: "medium", Subject: "ip", Unit: "sign-ups",
		Description: "Many sign-ups from one IP: fake accounts.",
		Match:       func(e *event) bool { return e.Type == "auth.signup" }, Where: "type = 'auth.signup'", Measure: "count(*)",
		Default: rc(true, 10, 3600, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "reset_flood", Title: "Reset and link flood", Severity: "medium", Subject: "account", Unit: "requests",
		Description: "Many password reset or magic link requests for one account: mail bombing or a takeover attempt.",
		Match:       func(e *event) bool { return resetTypes[e.Type] },
		Where:       "type IN ('auth.password_reset.requested', 'auth.magic_link.requested')", Measure: "count(*)",
		Default: rc(true, 5, 3600, 3600), // shared with the SDK: same defaults
	},
	{
		Name: "account_takeover", Title: "Account takeover", Severity: "high", Subject: "account", Unit: "takeover signals",
		Description: "A sensitive account change (password, email, 2FA disabled, passkey added) after a sign-in from an IP and country the account never used in 30 days.",
		Match:       func(e *event) bool { return takeoverChanges[e.Type] },
		Where:       "type IN ('auth.login.succeeded', 'auth.password.changed', 'auth.email.changed', 'auth.2fa.disabled', 'auth.passkey.added')",
		// ponytail: both within the window, in either order; a strictly ordered sequence needs a window function.
		Measure: `(count(*) FILTER (WHERE type <> 'auth.login.succeeded') > 0 AND count(*) FILTER (WHERE type = 'auth.login.succeeded' AND ip_hash <> ''
			AND EXISTS (SELECT 1 FROM security.events o WHERE o.org_id = $1 AND o.{col} = $2 AND o.type = 'auth.login.succeeded'
				AND o.timestamp < events.timestamp AND o.timestamp > now() - interval '30 days')
			AND NOT EXISTS (SELECT 1 FROM security.events o WHERE o.org_id = $1 AND o.{col} = $2 AND o.type = 'auth.login.succeeded'
				AND o.timestamp < events.timestamp AND o.timestamp > now() - interval '30 days'
				AND (o.ip_hash = events.ip_hash OR (events.country <> '' AND o.country = events.country)))) > 0)::int`,
		Default: rc(true, 1, 3600, 0),
	},
	{
		// Subject is the attacker's IP, not the account: the auto block then stops the IP. An
		// account block would lock out the owner, and its exceptKnownIps would even spare the
		// attacker, whose successful sign-in made the IP known to the account.
		Name: "compromise_after_attack", Title: "Sign-in after an attack", Severity: "critical", Subject: "ip", Unit: "successful sign-ins",
		Description: "A successful sign-in from an IP with an open brute force, credential stuffing or cross-app attack finding: the attack likely succeeded.",
		Match:       func(e *event) bool { return e.Type == "auth.login.succeeded" && e.Outcome == "succeeded" },
		Where:       "type = 'auth.login.succeeded' AND outcome = 'succeeded'",
		// Only sign-ins at or after the attack's first event count, so an earlier sign-in of the owner from a shared IP does not.
		Measure: `count(*) FILTER (WHERE EXISTS (SELECT 1 FROM security.findings f WHERE f.org_id = $1 AND f.subject_kind = 'ip' AND f.subject = $2
			AND f.rule IN ('brute_force_ip', 'credential_stuffing', 'multi_app') AND f.status IN ('open', 'acknowledged') AND f.first_seen <= events.timestamp))`,
		Default: rc(true, 1, 3600, 0),
	},
	{
		Name: "token_reuse", Title: "Session token reused", Severity: "high", Subject: "account", Unit: "reused tokens",
		Description: "A rotated refresh or session token was presented again (auth.token.reused): it was copied.",
		Match:       func(e *event) bool { return e.Type == "auth.token.reused" }, Where: "type = 'auth.token.reused'", Measure: "count(*)",
		Default: rc(true, 1, 600, 0),
	},
	{
		Name: "bulk_export", Title: "Bulk data export", Severity: "medium", Subject: "account", Unit: "exports",
		Description: "Many data exports by one account (data.export): exfiltration with legitimate access.",
		Match:       func(e *event) bool { return e.Type == "data.export" }, Where: "type = 'data.export'", Measure: "count(*)",
		Default: rc(true, 10, 86400, 0),
	},
	{
		Name: "webhook_forgery", Title: "Forged webhooks", Severity: "medium", Subject: "ip", Unit: "invalid signatures",
		Description: "Webhook calls with an invalid or stale signature from one IP.",
		Match:       func(e *event) bool { return e.Type == "webhook.signature_invalid" }, Where: "type = 'webhook.signature_invalid'", Measure: "count(*)",
		Default: rc(true, 5, 3600, 0),
	},
	{
		Name: "admin_burst", Title: "Burst of admin actions", Severity: "medium", Subject: "account", Unit: "admin actions",
		Description: "Many administrative actions by one account in a short time.",
		Match:       func(e *event) bool { return e.Type == "admin.action" }, Where: "type = 'admin.action'", Measure: "count(*)",
		Default: rc(true, 20, 600, 0),
	},
	{
		Name: "sensitive_admin_action", Title: "Sensitive admin action", Severity: "medium", Subject: "account", Unit: "sensitive admin actions",
		Description: "An administrative action the app marked high or critical (role changes, disabling 2FA for others, bulk exports).",
		Match: func(e *event) bool {
			return e.Type == "admin.action" && severityRank(e.Severity) >= severityRank("high")
		},
		Where: "type = 'admin.action' AND severity IN ('high', 'critical')", Measure: "count(*)",
		Default: rc(true, 1, 600, 0),
	},
	{
		// Stack-neutral: the user agent of any event. Scanners stay their own rule; SDK reports
		// (detection.*; access.would_block for every rule) are not requests of their own.
		Name: "bot_traffic", Title: "Bot traffic", Severity: "medium", Subject: "ip", Unit: "bot requests",
		Description: "Requests from bots and automation clients (curl, python-requests, Go-http-client, headless browsers) from one IP. Known search crawlers (Googlebot, Bingbot by user agent, which can be faked) count only on sign-in and API key endpoints. Your own services, monitors and test runs using such clients count too: raise the limit or turn the rule off for them.",
		Match:       botEvent,
		Where: "client->>'deviceType' = 'bot' AND type <> 'access.scanner' AND route !~ '" + scannerRoutePattern + "' AND type NOT LIKE 'detection.%'" +
			" AND (type LIKE 'auth.%' OR type LIKE 'api.key.%' OR COALESCE(client->>'client', '') !~* '" + goodCrawlerPattern + "')",
		Measure: "count(*)",
		Default: rc(true, 20, 600, 0),
	},
	{
		Name: "sdk_detection", Title: "Detected by the SDK", Subject: "ip", Unit: "SDK detections",
		Description: "A rule of the SDK tripped in the app (detection.* events); the SDK blocked locally where the rule is on Block.",
		Match:       func(e *event) bool { return strings.HasPrefix(e.Type, "detection.") },
		Where:       "type LIKE 'detection.%'", Measure: "count(*)",
		Default: rc(true, 1, 600, 0),
	},
}

// scannerRoutePattern: paths no app serves, in RE2 and Postgres ARE syntax alike. Stack-neutral on
// purpose (a PHP app may serve /wp-admin); the SDK adds stack-specific ones for Node apps.
const scannerRoutePattern = `(^|/)(\.(env|git|svn|hg|aws|ssh|htpasswd|htaccess|DS_Store|npmrc|dockerenv)|eval-stdin\.php)`

var (
	scannerRoute    = regexp.MustCompile(scannerRoutePattern)
	resetTypes      = map[string]bool{"auth.password_reset.requested": true, "auth.magic_link.requested": true}
	takeoverChanges = map[string]bool{"auth.password.changed": true, "auth.email.changed": true, "auth.2fa.disabled": true, "auth.passkey.added": true}
)

// goodCrawlerPattern: search crawlers welcome on public pages, matched case-insensitively on the
// user agent (Go and Postgres alike). A user agent can be faked, so they still count on auth endpoints,
// and the exemption is bot_traffic's only: every other rule counts a "Googlebot" like anyone.
const goodCrawlerPattern = `googlebot|bingbot`

var (
	goodCrawler = regexp.MustCompile(`(?i)` + goodCrawlerPattern)
	// automationUA: HTTP libraries and headless browsers that clientinfo does not flag as bots.
	automationUA = regexp.MustCompile(`(?i)^(curl|wget|python-requests|python-urllib|python-httpx|httpx|aiohttp|go-http-client|okhttp|java/|apache-httpclient|libwww-perl|node-fetch|axios|undici|scrapy|httpie)|headlesschrome|phantomjs|puppeteer|playwright|selenium`)
)

// botEvent: what counts toward bot_traffic (SQL twin in the rule's Where). enrich marks automation
// clients as bots (client.deviceType).
func botEvent(e *event) bool {
	if e.Client["deviceType"] != "bot" || e.Type == "access.scanner" || scannerRoute.MatchString(e.Route) ||
		strings.HasPrefix(e.Type, "detection.") {
		return false
	}
	ua, _ := e.Client["client"].(string)
	return strings.HasPrefix(e.Type, "auth.") || strings.HasPrefix(e.Type, "api.key.") || !goodCrawler.MatchString(ua)
}

// probingEvent: what counts toward probing (SQL twin probingSQL; SDK twin in client.ts).
func probingEvent(e *event) bool {
	return e.Outcome == "denied" || e.Type == "access.unauthenticated" || e.Type == "input.rejected" || e.Type == "access.not_found"
}

// scannerEvent: what counts toward scanner (SQL twin scannerSQL). Embedded hits (a cross-site page
// loading scanner URLs as subresources) count only toward cross_site_probing, which never blocks: a
// third-party page could otherwise get its visitors blocked.
func scannerEvent(e *event) bool {
	return (e.Type == "access.scanner" || scannerRoute.MatchString(e.Route)) && !e.embedded()
}

const (
	probingSQL = "(outcome = 'denied' OR type IN ('access.unauthenticated', 'input.rejected', 'access.not_found'))"
	scannerSQL = "((type = 'access.scanner' OR route ~ '" + scannerRoutePattern + "') AND attributes->'embedded' IS DISTINCT FROM 'true'::jsonb)"
)

// victim: automatic blocks of this check's account let through the account's known IPs.
func (c *check) victim() bool {
	return c.kind == "account" && (c.rule.Victim || c.ev.Type == "detection.brute_force_account")
}

// flood: strangers can cause the rule's events for any account or from a shared IP (see evaluate).
func (r *platformRule) flood() bool { return r.Name == "signup_flood" || r.Name == "reset_flood" }

// neverBlocks: no finding of the rule may block its subject, whatever the policy says.
func (r *platformRule) neverBlocks() bool { return r.ReportOnly || r.flood() }

// sharedRule is the platform rule of the same name as the SDK rule behind a detection.* event, when
// it tracks the same subject (reset_flood: accounts here, also IPs in the SDK); else nil.
func sharedRule(e *event, kind, subject string) *platformRule {
	r := platformRuleByName(strings.TrimPrefix(e.Type, "detection."))
	if r == nil {
		return nil
	}
	if k, s, _ := r.subjectOf(e); k != kind || s != subject {
		return nil
	}
	return r
}

type check struct {
	rule                  *platformRule
	kind, subject, column string
	ev                    *event // the matching event to judge (supersedes)
}

// subjectOf returns the subject a rule tracks for e, or "" when e has none.
func (r *platformRule) subjectOf(e *event) (kind, subject, column string) {
	kind = r.Subject
	if r.Name == "sdk_detection" {
		var a struct {
			SubjectKind string `json:"subjectKind"`
		}
		_ = json.Unmarshal(e.Attributes, &a)
		if a.SubjectKind == "user" || a.SubjectKind == "account" || !e.IP.IsValid() {
			kind = "account"
		}
	}
	if kind == "ip" {
		return kind, e.IPHash, "ip_hash"
	}
	subject, column = e.account()
	return "account", subject, column
}

// Background detection: ingest answers once its events are committed and queues one check per
// (project, rule, subject) its new events match; detectWorkers evaluate them. The queue is bounded:
// a check already waiting absorbs later events of its subject (coalescing, so a flood costs one
// evaluation), and when maxPendingChecks distinct checks wait, new ones are dropped, counted and
// logged. Dropped or unfinished checks (shutdown) miss nothing permanently: the events are stored,
// and the subject's next event evaluates the whole window again.
const (
	detectWorkers    = 4
	maxPendingChecks = 10_000
	checkTimeout     = 10 * time.Second
)

type detectJob struct {
	org  kernel.Org
	proj kernel.Project
	c    *check
}

type detector struct {
	log     *slog.Logger
	max     int
	mu      sync.Mutex
	pending map[string]*detectJob
	keys    chan string // FIFO of pending keys; never fuller than pending
	dropped int64
	lastLog time.Time
	busy    sync.WaitGroup // queued and running checks (tests wait for an idle queue)
}

func newDetector(log *slog.Logger, max int) *detector {
	return &detector{log: log, max: max, pending: map[string]*detectJob{}, keys: make(chan string, max)}
}

// add queues a check for e, or folds e into the one already waiting.
func (d *detector) add(org kernel.Org, proj kernel.Project, r *platformRule, e *event) {
	kind, subject, column := r.subjectOf(e)
	if subject == "" {
		return
	}
	key := proj.ID + "|" + r.Name + "|" + kind + "|" + subject
	if r.Name == "sdk_detection" {
		// Per shared rule: one that joins its rule's finding must not absorb the others.
		if sr := sharedRule(e, kind, subject); sr != nil {
			key += "|" + sr.Name
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if j := d.pending[key]; j != nil {
		if r.supersedes(e, j.c.ev) {
			j.c.ev = e
		}
		return
	}
	if len(d.pending) >= d.max {
		d.dropped++
		if time.Since(d.lastLog) > time.Minute {
			d.lastLog = time.Now()
			d.log.Warn("security detection queue full, checks dropped", "dropped", d.dropped, "pending", len(d.pending))
		}
		return
	}
	d.pending[key] = &detectJob{org, proj, &check{rule: r, kind: kind, subject: subject, column: column, ev: e}}
	d.busy.Add(1)
	d.keys <- key // cannot block: the channel holds at most len(pending) keys
}

// supersedes reports whether a waiting check judges e instead of old: the latest event, except where
// the rule reads more than the subject from it. sdk_detection keeps the most severe detection (a
// blocked one among equals), new_country the first sign-in from a country.
func (r *platformRule) supersedes(e, old *event) bool {
	switch r.Name {
	case "sdk_detection":
		if a, b := severityRank(e.Severity), severityRank(old.Severity); a != b {
			return a > b
		}
		return old.Outcome != "blocked" || e.Outcome == "blocked"
	case "new_country":
		return e.Country != old.Country || e.Timestamp.Before(old.Timestamp)
	}
	return true
}

// take removes a queued check; later events of its subject queue a new one.
func (d *detector) take(key string) *detectJob {
	d.mu.Lock()
	defer d.mu.Unlock()
	j := d.pending[key]
	delete(d.pending, key)
	return j
}

// detect queues the checks of newly stored events (called after their commit). The SDK's monitor
// mode reports (access.would_block) and refusal reports (refusalReport) are no requests of their
// own: no rule counts them (also excluded in check.filter), so settings on monitor raise no findings
// from their own reports and blocks none from the requests they refuse.
func (m *Module) detect(org kernel.Org, proj kernel.Project, events []*event) {
	for _, e := range events {
		if e.Type == wouldBlockType || e.refusalReport() {
			continue
		}
		for _, r := range platformRules {
			if r.Match(e) {
				m.det.add(org, proj, r, e)
			}
		}
	}
}

// runDetect evaluates queued checks until ctx is done; a running check finishes first (own timeout).
func (m *Module) runDetect(ctx context.Context) {
	var wg sync.WaitGroup
	for range detectWorkers {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case key := <-m.det.keys:
					if j := m.det.take(key); j != nil {
						cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkTimeout)
						m.runCheck(cctx, j)
						cancel()
					}
					m.det.busy.Done()
				}
			}
		})
	}
	wg.Wait()
	if n := len(m.det.keys); n > 0 {
		m.deps.Log.Info("security detection stopped with checks pending", "pending", n)
	}
}

// runCheck evaluates one check with its project's current settings. Errors are logged.
func (m *Module) runCheck(ctx context.Context, j *detectJob) {
	s, err := m.settings(ctx, m.deps.Pool, j.proj.ID)
	if err != nil {
		m.deps.Log.Error("security detection settings", "project", j.proj.ID, "err", err)
		return
	}
	rules := s.effectiveRules()
	// run reports whether the rule reached its limit (also when its finding is suppressed).
	run := func(c *check) bool {
		cfg := rules[c.rule.Name]
		if !cfg.Enabled || cfg.Limit < 1 || cfg.WindowSeconds < 1 {
			return false
		}
		met, err := m.evaluate(ctx, j.org, j.proj, s, c, cfg)
		if err != nil {
			m.deps.Log.Error("security rule", "rule", c.rule.Name, "project", j.proj.ID, "err", err)
		}
		return met
	}
	if j.c.rule.Name == "sdk_detection" {
		// One attack, one finding: a detection of a shared rule joins that rule's finding. It keeps its
		// own when the stored events do not reach the limit, or when only sdk_detection is on block.
		if r := sharedRule(j.c.ev, j.c.kind, j.c.subject); r != nil && (rules["sdk_detection"].Action != "block" || rules[r.Name].Action == "block") {
			c := *j.c
			c.rule = r
			if run(&c) {
				return
			}
		}
	}
	run(j.c)
}

// filter is the WHERE clause selecting a check's events in its window ($1 org, $2 subject, $3 since).
func (c *check) filter() string {
	return `org_id = $1 AND ` + c.column + ` = $2 AND timestamp > $3 AND type <> '` + wouldBlockType + `' AND NOT ` + refusalSQL + ` AND (` + strings.ReplaceAll(c.rule.Where, "{col}", c.column) + `)`
}

func (c *check) args(orgID string, cfg ruleConfig) []any {
	a := []any{orgID, c.subject, time.Now().Add(-time.Duration(cfg.WindowSeconds) * time.Second)}
	if strings.Contains(c.rule.Measure, "$4") {
		a = append(a, c.ev.Country, c.ev.Timestamp)
	}
	return a
}

// evaluate measures a check and raises or updates its finding; met: the rule reached its limit.
func (m *Module) evaluate(ctx context.Context, org kernel.Org, proj kernel.Project, s policySettings, c *check, cfg ruleConfig) (met bool, err error) {
	var measured, count int
	var projects []string
	var first, last time.Time
	if err := m.deps.Pool.QueryRow(ctx, `SELECT `+strings.ReplaceAll(c.rule.Measure, "{col}", c.column)+`, count(*), COALESCE(array_agg(DISTINCT project_id::text), '{}'),
		COALESCE(min(timestamp), now()), COALESCE(max(timestamp), now()) FROM security.events WHERE `+c.filter(),
		c.args(org.ID, cfg)...).Scan(&measured, &count, &projects, &first, &last); err != nil {
		return false, fmt.Errorf("measure: %w", err)
	}
	if measured < cfg.Limit {
		return false, nil
	}
	sev := cfg.Severity // the project's override
	if sev == "" {
		sev = c.rule.Severity
	}
	fromSDK := sev == "" // sdk_detection without override: the SDK's severity
	if fromSDK {
		sev = c.ev.Severity
		if severityRank(sev) < severityRank("medium") {
			sev = "medium"
		}
	}
	// The SDK's detection of this rule (see runCheck): its severity counts when it is higher.
	joined := c.ev.Type == "detection."+c.rule.Name
	if joined && cfg.Severity == "" && severityRank(c.ev.Severity) > severityRank(sev) {
		sev = c.ev.Severity
	}
	// A finding blocks its subject when the rule's action is block, else a new one records what it
	// would have blocked; with the SDK's severity only high and critical detections do either. Sign-up
	// and reset floods do neither (like the SDK's OPT_IN_RULES): strangers can cause them for any
	// account, or from a shared IP, and must not lock anyone out of signing in.
	acts := !c.rule.flood() && (!fromSDK || severityRank(sev) >= severityRank("high"))
	title := c.rule.Title
	if c.rule.Name == "sdk_detection" {
		title = "SDK: " + strings.ReplaceAll(strings.TrimPrefix(c.ev.Type, "detection."), "_", " ")
	}
	ip := ""
	if c.kind == "ip" && c.ev.IP.IsValid() {
		ip = c.ev.IP.String()
	}
	details := map[string]any{"measured": measured, "limit": cfg.Limit, "windowSeconds": cfg.WindowSeconds, "unit": c.rule.Unit}
	// The SDK already refused the subject locally (its rule on block): the SDK rule, so the finding
	// can count the requests it refused since (access.blocked, reason rule).
	if (joined || c.rule.Name == "sdk_detection") && c.ev.Outcome == "blocked" {
		details["appBlocked"] = strings.TrimPrefix(c.ev.Type, "detection.")
	}
	var findingID, prevSev string
	var prevLast time.Time
	var inserted, alertSkipped bool
	var auto *autoBlock
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var suppressed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security.findings WHERE org_id = $1 AND rule = $2 AND subject_kind = $3
			AND subject = $4 AND ((status IN ('false_positive', 'dismissed') AND status_changed_at > now() - interval '24 hours')
				OR (status = 'resolved' AND status_changed_at > now() - interval '30 minutes')))`,
			org.ID, c.rule.Name, c.kind, c.subject).Scan(&suppressed); err != nil {
			return fmt.Errorf("suppression: %w", err)
		}
		if suppressed {
			return nil
		}
		// The open finding's severity before this update tells an escalation (raised in place).
		if err := tx.QueryRow(ctx, `SELECT severity, last_seen, alert_skipped FROM security.findings WHERE org_id = $1 AND rule = $2 AND subject_kind = $3
			AND subject = $4 AND status IN ('open', 'acknowledged') FOR UPDATE`, org.ID, c.rule.Name, c.kind, c.subject).Scan(&prevSev, &prevLast, &alertSkipped); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("previous severity: %w", err)
		}
		// An open finding grows by the window's events after its last_seen only: an earlier check may
		// already have counted events that queued this one.
		// ponytail: events arriving with an older timestamp than last_seen are not counted.
		added := count
		if prevSev != "" {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM security.events WHERE `+c.filter()+` AND timestamp > $4`,
				append(c.args(org.ID, cfg)[:3], prevLast)...).Scan(&added); err != nil {
				return fmt.Errorf("new events: %w", err)
			}
		}
		// A number only for a new finding: an open one is locked above, so its upsert updates (0 is never
		// stored) and the counter row stays untouched for the many checks of an ongoing attack. A finding
		// opened concurrently by another project's check makes this one update it: that number is skipped.
		var number int64
		if prevSev == "" {
			if err := tx.QueryRow(ctx, `INSERT INTO security.finding_counters (project_id, last_number) VALUES ($1, 1)
				ON CONFLICT (project_id) DO UPDATE SET last_number = security.finding_counters.last_number + 1
				RETURNING last_number`, proj.ID).Scan(&number); err != nil {
				return fmt.Errorf("allocate finding number: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO security.findings AS f (org_id, project_id, rule, severity, title, subject_kind, subject, ip,
				country, projects, details, event_count, first_seen, last_seen, number)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::uuid[], $11, $12, $13, $14, $17)
			ON CONFLICT (org_id, rule, subject_kind, subject) WHERE status IN ('open', 'acknowledged') DO UPDATE SET
				last_seen = GREATEST(f.last_seen, EXCLUDED.last_seen),
				severity = CASE WHEN array_position($15::text[], EXCLUDED.severity) > array_position($15::text[], f.severity)
					THEN EXCLUDED.severity ELSE f.severity END,
				projects = ARRAY(SELECT DISTINCT unnest(f.projects || EXCLUDED.projects)),
				ip = CASE WHEN EXCLUDED.ip <> '' THEN EXCLUDED.ip ELSE f.ip END,
				country = CASE WHEN EXCLUDED.country <> '' THEN EXCLUDED.country ELSE f.country END,
				-- the response is kept from the insert; appBlocked once any detection was blocked
				details = jsonb_strip_nulls(jsonb_build_object('appBlocked', f.details->'appBlocked')) || EXCLUDED.details
					|| jsonb_strip_nulls(jsonb_build_object('wouldBlock', f.details->'wouldBlock', 'blockedBy', f.details->'blockedBy')),
				event_count = f.event_count + $16
			RETURNING id::text, xmax = 0`,
			org.ID, proj.ID, c.rule.Name, sev, title, c.kind, c.subject, ip, c.ev.Country, projects, details, count,
			first, last, severities, added, number).Scan(&findingID, &inserted); err != nil {
			return fmt.Errorf("upsert finding: %w", err)
		}
		if inserted && number == 0 {
			return errors.New("upsert finding: inserted without a number")
		}
		// Evidence: the newest matching events, up to 200 per finding ($4: the filter never uses the measure's extra args).
		if _, err := tx.Exec(ctx, `INSERT INTO security.finding_events (finding_id, event_id, project_id, timestamp, event)
			SELECT $4::uuid, id, project_id, timestamp, `+snapshotSQL+` FROM security.events WHERE `+c.filter()+`
			ORDER BY timestamp DESC LIMIT LEAST(50, 200 - (SELECT count(*) FROM security.finding_events WHERE finding_id = $4::uuid))
			ON CONFLICT DO NOTHING`, append(c.args(org.ID, cfg)[:3], findingID)...); err != nil {
			return fmt.Errorf("evidence: %w", err)
		}
		// An open finding whose subject goes on blocks it again: its block may have expired, or the rule
		// was on monitor when it was opened (autoBlock leaves an active or revoked block alone).
		if !acts || (!inserted && cfg.Action != "block") {
			return nil
		}
		var err error
		auto, err = m.autoBlock(ctx, tx, cfg.Action == "block", org, proj, findingID, blockMinutes(s, cfg, c.rule), title, c, ip, len(projects) > 1)
		return err
	})
	if err != nil {
		return true, err
	}
	switch {
	case inserted:
		m.notifyFinding(ctx, org, proj, findingID, "finding.opened", auto != nil)
	case findingID != "" && prevSev != "" && severityRank(sev) > severityRank(prevSev):
		m.notifyFinding(ctx, org, proj, findingID, "finding.escalated", auto != nil)
	case alertSkipped:
		m.notifyFinding(ctx, org, proj, findingID, reopenedEvent, auto != nil)
	}
	if auto != nil {
		pid := proj.ID
		if auto.orgWide {
			pid = ""
		}
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.action.created", OrgID: org.ID, ProjectID: pid,
			TargetType: "action", TargetID: auto.id, Meta: map[string]any{"type": "block", "kind": auto.kind, "automatic": true,
				"finding": findingID, "minutes": auto.minutes, "orgWide": auto.orgWide}})
	}
	return true, nil
}

type autoBlock struct {
	id, kind string
	orgWide  bool
	minutes  int
}

// blockMinutes: a platform-only rule's own block duration (blockSeconds, rounded up to minutes),
// else the project's automatic block duration. A shared rule's blockSeconds is the SDK's local block.
func blockMinutes(s policySettings, cfg ruleConfig, r *platformRule) int {
	if cfg.BlockSeconds > 0 && !slices.ContainsFunc(sdkRules, func(x ruleInfo) bool { return x.Name == r.Name }) {
		return (cfg.BlockSeconds + 59) / 60
	}
	return s.AutoBlockMinutes
}

// blockTarget is what a block of c's subject names: the account, or its IP.
func blockTarget(c *check, ip string) (kind, value string) {
	if c.kind != "ip" {
		return "account", c.subject
	}
	// IPv6 is grouped by /64 (ipGroup), so the block covers the /64 too: else the attacker's
	// next address in it walks past.
	if a, err := netip.ParseAddr(ip); err == nil && a.Unmap().Is6() {
		return "cidr", netip.PrefixFrom(a.Unmap(), 64).Masked().String()
	}
	return "ip", ip
}

// autoBlock blocks the subject of a finding for minutes when block (the rule's action in the
// project that raised it is block). Otherwise (monitor) it records in the finding's details what it
// would have blocked (wouldBlock: kind, value, seconds) and creates no action. Temporary and revocable by
// design: a detection alone never justifies an irreversible action. A finding whose events span
// several projects of the org (multi_app always, any rule once the subject hit two apps) blocks
// org-wide when the org opted in too (auto_block_org_wide), else in the raising project only;
// every project's SDK enforces the block list.
func (m *Module) autoBlock(ctx context.Context, tx pgx.Tx, block bool, org kernel.Org, proj kernel.Project, findingID string, minutes int, title string,
	c *check, ip string, orgWide bool) (*autoBlock, error) {
	if c.kind == "ip" && ip == "" {
		return nil, nil
	}
	kind, value := blockTarget(c, ip)
	if !block {
		if _, err := tx.Exec(ctx, `UPDATE security.findings SET details = details || jsonb_build_object('wouldBlock', $2::jsonb) WHERE id = $1`,
			findingID, map[string]any{"kind": kind, "value": value, "seconds": minutes * 60}); err != nil {
			return nil, fmt.Errorf("would block: %w", err)
		}
		return nil, nil
	}
	// A user ID names a person only within one app ("42" in app A is someone else in app B), so
	// only IPs and email hashes are blocked org-wide, and only when the org opted in (a project's
	// settings alone never act on the other projects).
	if c.column == "actor_id" {
		orgWide = false
	}
	if orgWide {
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT auto_block_org_wide FROM security.org_policies WHERE org_id = $1), false)`,
			org.ID).Scan(&orgWide); err != nil {
			return nil, fmt.Errorf("org auto block: %w", err)
		}
	}
	projectID, orgID := nullIf(proj.ID), (*string)(nil)
	if orgWide {
		projectID, orgID = nil, &org.ID
	}
	var id string
	// Someone lifted a block of this subject since the finding was opened: their decision stands.
	var lifted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security.actions a, security.findings f WHERE f.id = $1
		AND (a.project_id = $2::uuid OR a.org_id = $3) AND a.type = 'block' AND a.kind = $4 AND a.value = $5 AND a.revoked_at > f.created_at)`,
		findingID, proj.ID, org.ID, kind, value).Scan(&lifted); err != nil {
		return nil, fmt.Errorf("lifted block: %w", err)
	}
	if lifted {
		return nil, nil
	}
	// One active block per subject: another finding on an already blocked subject adds none but names
	// that block (details.blockedBy), so the finding shows it is blocked; an org-wide block covers
	// every project, so a project block is not added next to it ($2 project or NULL, $3 org or NULL, $4 org).
	err := tx.QueryRow(ctx, `UPDATE security.findings SET details = details || CASE WHEN a.finding_id = $1 THEN '{}' ELSE jsonb_build_object('blockedBy', a.id::text) END
		FROM (SELECT id, finding_id FROM security.actions WHERE (project_id = $2::uuid OR org_id = $3::uuid OR org_id = $4) AND type = 'block' AND kind = $5 AND value = $6
			AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) ORDER BY created_at LIMIT 1) a
		WHERE security.findings.id = $1 RETURNING a.id::text`, findingID, projectID, orgID, org.ID, kind, value).Scan(&id)
	if err == nil {
		return nil, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("existing block: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO security.actions (project_id, org_id, finding_id, type, kind, value, reason, automatic, expires_at, except_known_ips)
		VALUES ($1::uuid, $8::uuid, $2, 'block', $3, $4, $5, true, now() + make_interval(mins => $6), $7)
		RETURNING id::text`, projectID, findingID, kind, value, "Automatic: "+title, minutes, c.victim(), orgID).Scan(&id)
	if err != nil {
		return nil, fmt.Errorf("auto block: %w", err)
	}
	if orgWide {
		proj.ID = ""
	}
	if err := bumpScope(ctx, tx, org.ID, proj.ID); err != nil {
		return nil, err
	}
	return &autoBlock{id, kind, orgWide, minutes}, nil
}

// bumpScope increments the policy version of a project, or of the org's org-wide part when projectID is "".
func bumpScope(ctx context.Context, tx pgx.Tx, orgID, projectID string) error {
	if projectID != "" {
		return bumpPolicy(ctx, tx, projectID)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO security.org_policies (org_id, version) VALUES ($1, 1)
		ON CONFLICT (org_id) DO UPDATE SET version = security.org_policies.version + 1, updated_at = now()`, orgID); err != nil {
		return fmt.Errorf("bump org policy: %w", err)
	}
	return nil
}

// bumpPolicy increments the project's policy version (creating the row with defaults).
func bumpPolicy(ctx context.Context, tx pgx.Tx, projectID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO security.policies (project_id) VALUES ($1)
		ON CONFLICT (project_id) DO UPDATE SET version = security.policies.version + 1, updated_at = now()`, projectID); err != nil {
		return fmt.Errorf("bump policy: %w", err)
	}
	return nil
}

// snapshotSQL is an events row as the API's eventJSON (evidence snapshots).
const snapshotSQL = `jsonb_build_object('id', id, 'projectId', project_id, 'timestamp', timestamp, 'type', type, 'outcome', outcome,
	'severity', severity, 'actorId', actor_id, 'emailHash', email_hash, 'ip', COALESCE(host(ip), ''), 'ipHash', ip_hash,
	'country', country, 'client', client, 'method', method, 'route', route, 'status', status, 'service', service,
	'environment', environment, 'attributes', attributes, 'reputation', reputation)`
