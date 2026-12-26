// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The event contract shared with the SDK (packages/security-sdk/src/types.ts mirrors it).

// eventIn is one event as the SDK sends it.
type eventIn struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Timestamp   time.Time       `json:"timestamp"`
	Outcome     string          `json:"outcome"`
	Severity    string          `json:"severity"`
	Actor       *actorIn        `json:"actor"`
	IP          string          `json:"ip"`
	UserAgent   string          `json:"userAgent"`
	Country     string          `json:"country"` // optional, e.g. Cloudflare's cf-ipcountry; wins over GeoIP
	Route       string          `json:"route"`
	Method      string          `json:"method"`
	Status      *int            `json:"status"`
	Service     string          `json:"service"`
	Environment string          `json:"environment"`
	Attributes  json.RawMessage `json:"attributes"`
}

type actorIn struct {
	ID        string `json:"id"`
	EmailHash string `json:"emailHash"`
}

var (
	typeRe      = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
	uuidRe      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexHashRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ipHashRe    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	countryRe   = regexp.MustCompile(`^([A-Z]{2}|T1)$`)
	outcomes    = []string{"succeeded", "failed", "denied", "blocked", "detected"}
	severities  = []string{"info", "low", "medium", "high", "critical"}
	maxAttrSize = 8 << 10
)

func severityRank(s string) int { return slices.Index(severities, s) }

// deriveOutcome is the outcome of an event type when the sender gave none.
func deriveOutcome(typ string) string {
	switch {
	case strings.HasSuffix(typ, ".failed"), strings.HasSuffix(typ, ".invalid"):
		return "failed"
	case strings.HasSuffix(typ, ".succeeded"):
		return "succeeded"
	case typ == "access.denied", typ == "api.scope.denied", strings.HasSuffix(typ, ".denied"), typ == "redirect.rejected":
		return "denied"
	case typ == "rate.limited", strings.HasSuffix(typ, ".blocked"), strings.HasSuffix(typ, ".locked"):
		return "blocked"
	case strings.HasPrefix(typ, "detection."), typ == wouldBlockType:
		return "detected"
	}
	return ""
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// event is a validated, normalized event ready to store.
type event struct {
	ID, Type, Outcome, Severity     string
	Timestamp                       time.Time
	ActorID, EmailHash              string
	IP                              netip.Addr // invalid when absent
	IPHash, Country                 string
	Client                          map[string]any
	Method, Route                   string
	Status                          *int
	Service, Environment, UserAgent string
	Attributes                      json.RawMessage
	Clamped                         bool // the sender's clock ran ahead: Timestamp is the arrival time
}

// noNUL removes NUL characters: Postgres stores them in neither text nor jsonb, and one such event
// would fail its whole batch.
func noNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// cleanJSON makes a decoded JSON value storable as jsonb: no NUL characters, no numbers outside
// float64's range (decoding already turned lone surrogates into U+FFFD).
func cleanJSON(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return noNUL(x), nil
	case json.Number:
		if !strings.ContainsAny(x.String(), "eE") {
			return x, nil // plain digits keep their precision
		}
		return x.Float64()
	case []any:
		for i := range x {
			c, err := cleanJSON(x[i])
			if err != nil {
				return nil, err
			}
			x[i] = c
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			c, err := cleanJSON(val)
			if err != nil {
				return nil, err
			}
			out[noNUL(k)] = c
		}
		return out, nil
	}
	return v, nil
}

// validate normalizes in; the error says what is wrong (reported per event, never retried).
// Timestamps in the future are clamped to now; ones before cutoff are rejected.
func (in *eventIn) validate(now, cutoff time.Time) (*event, error) {
	if !uuidRe.MatchString(in.ID) {
		return nil, fmt.Errorf("id must be a UUID")
	}
	if len(in.Type) > 100 || !typeRe.MatchString(in.Type) {
		return nil, fmt.Errorf("type must match %s (at most 100 characters)", typeRe)
	}
	if in.Timestamp.IsZero() {
		return nil, fmt.Errorf("timestamp is required")
	}
	ts := in.Timestamp.UTC()
	clamped := ts.After(now)
	if clamped {
		ts = now
	}
	if ts.Before(cutoff) {
		return nil, fmt.Errorf("timestamp is older than the retention period")
	}
	e := &event{ID: strings.ToLower(in.ID), Type: in.Type, Timestamp: ts, Outcome: in.Outcome, Severity: in.Severity, Clamped: clamped}
	if e.Outcome == "" {
		e.Outcome = deriveOutcome(in.Type)
	} else if !slices.Contains(outcomes, e.Outcome) {
		return nil, fmt.Errorf("outcome must be one of %s", strings.Join(outcomes, ", "))
	}
	if e.Severity == "" {
		e.Severity = "info"
	} else if !slices.Contains(severities, e.Severity) {
		return nil, fmt.Errorf("severity must be one of %s", strings.Join(severities, ", "))
	}
	if a := in.Actor; a != nil {
		e.ActorID = cut(strings.TrimSpace(noNUL(a.ID)), 200)
		e.EmailHash = strings.ToLower(strings.TrimSpace(a.EmailHash))
		if e.EmailHash != "" && !hexHashRe.MatchString(e.EmailHash) {
			return nil, fmt.Errorf("actor.emailHash must be a SHA-256 hex digest (the SDK hashes emails; never send them raw)")
		}
	}
	if in.IP != "" {
		ip, err := netip.ParseAddr(strings.TrimSpace(in.IP))
		if err != nil {
			return nil, fmt.Errorf("ip is not an IP address")
		}
		e.IP = ip.Unmap().WithZone("")
	}
	e.UserAgent = cut(noNUL(in.UserAgent), 512)
	if c := strings.ToUpper(strings.TrimSpace(in.Country)); c != "" && c != "XX" { // XX: Cloudflare's "unknown"
		if !countryRe.MatchString(c) {
			return nil, fmt.Errorf("country must be an ISO 3166-1 alpha-2 code or T1 (Tor)")
		}
		e.Country = c
	}
	e.Route = cut(noNUL(strings.SplitN(in.Route, "?", 2)[0]), 300) // never a query string: it may carry tokens
	e.Method = strings.ToUpper(cut(noNUL(in.Method), 16))
	if in.Status != nil && (*in.Status < 100 || *in.Status > 599) {
		return nil, fmt.Errorf("status must be an HTTP status code")
	}
	e.Status = in.Status
	e.Service, e.Environment = cut(noNUL(in.Service), 100), cut(noNUL(in.Environment), 100)
	switch attrs := in.Attributes; {
	case len(attrs) == 0 || string(attrs) == "null":
		e.Attributes = json.RawMessage("{}")
	case len(attrs) > maxAttrSize:
		return nil, fmt.Errorf("attributes must be at most %d bytes of JSON", maxAttrSize)
	case attrs[0] != '{':
		return nil, fmt.Errorf("attributes must be an object")
	default:
		dec := json.NewDecoder(bytes.NewReader(attrs))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("attributes must be an object")
		}
		v, err := cleanJSON(v)
		if err != nil {
			return nil, fmt.Errorf("attributes hold a number out of range")
		}
		if e.Attributes, err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("attributes cannot be stored")
		}
	}
	return e, nil
}

// failedAuth: events that count toward brute force (SQL twin: failedAuthSQL).
func (e *event) failedAuth() bool {
	return e.Outcome == "failed" && (strings.HasPrefix(e.Type, "auth.") || e.Type == "api.key.invalid")
}

const failedAuthSQL = `(outcome = 'failed' AND (type LIKE 'auth.%' OR type = 'api.key.invalid'))`

// account is the key an actor is tracked by: the email hash (also known when a login fails),
// else the user ID.
func (e *event) account() (key, column string) {
	if e.EmailHash != "" {
		return e.EmailHash, "email_hash"
	}
	if e.ActorID != "" {
		return e.ActorID, "actor_id"
	}
	return "", ""
}

// reason is attributes.reason ("" when absent).
func (e *event) reason() string {
	var a struct {
		Reason any `json:"reason"`
	}
	_ = json.Unmarshal(e.Attributes, &a)
	s, _ := a.Reason.(string)
	return s
}

// embedded: a browser loaded the URL as a subresource of another site (attributes.embedded = true,
// set by the SDK's scanner tracking). A third-party page can cause such requests from its visitors.
func (e *event) embedded() bool {
	var a struct {
		Embedded bool `json:"embedded"`
	}
	_ = json.Unmarshal(e.Attributes, &a)
	return a.Embedded
}

// auto: the SDK adapter reported the answer itself (attributes.auto = true), not the app.
func (e *event) auto() bool {
	var a struct {
		Auto bool `json:"auto"`
	}
	_ = json.Unmarshal(e.Attributes, &a)
	return a.Auto
}

// Rules: one format for the SDK (local, real time) and the platform (correlation). The policy
// carries both sets; each side uses the rules it knows.

// wouldBlockType: the SDK's report of requests a rule or list on monitor would have refused
// (attributes rule, reason, subjectKind, count). client.ts reports it.
const wouldBlockType = "access.would_block"

// refusalReport: the SDK's report of requests it refused for a block action (attributes.action), a
// local rule (attributes.rule) or a country list: access.blocked with reason blocklist, rule or
// country, aggregated per minute (attributes.count). Like access.would_block no request of its own
// for detection: a blocked attacker raises no new findings from being refused. SQL twin refusalSQL.
func (e *event) refusalReport() bool {
	if e.Type != "access.blocked" {
		return false
	}
	var a struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(e.Attributes, &a)
	return a.Reason == "blocklist" || a.Reason == "rule" || a.Reason == "country"
}

const refusalSQL = "(type = 'access.blocked' AND COALESCE(attributes->>'reason', '') IN ('blocklist', 'rule', 'country'))"

// notRefusedScan leaves the SDK's refused scanner requests (access.scanner, outcome blocked) out of
// blocked counts: access.blocked reports the same requests.
const notRefusedScan = "type <> 'access.scanner'"

// Rule actions: off (not evaluated), monitor (detects and reports what it would block, never
// blocks) and block (the SDK blocks locally, the rule's findings block their subject automatically).
var ruleActions = []string{"off", "monitor", "block"}

type ruleConfig struct {
	Action string `json:"action"`
	// Enabled mirrors Action (not off); policies saved before actions only stored this.
	Enabled       bool `json:"enabled"`
	Limit         int  `json:"limit"`
	WindowSeconds int  `json:"windowSeconds"`
	// BlockSeconds: the SDK's local block. For platform-only rules, the duration of their automatic
	// blocks; 0 = the project's automatic block duration (autoBlockMinutes).
	BlockSeconds int `json:"blockSeconds"`
	// Severity overrides the rule's severity (low|medium|high|critical); "" = the rule's default
	// (each tier's own: the SDK reports high for blocking detections, medium otherwise).
	Severity string `json:"severity,omitempty"`
	// AutoBlock: stored by policies saved before actions (findings blocked automatically); only
	// legacyAction reads it.
	AutoBlock *bool `json:"autoBlock,omitempty"`
}

// rc is a rule's default config: monitor (or off for opt-in rules).
func rc(enabled bool, limit, window, block int) ruleConfig {
	action := "off"
	if enabled {
		action = "monitor"
	}
	return ruleConfig{Action: action, Enabled: enabled, Limit: limit, WindowSeconds: window, BlockSeconds: block}
}

// same compares two configs by what the policy page sets.
func (c ruleConfig) same(d ruleConfig) bool {
	return c.Action == d.Action && c.Limit == d.Limit && c.WindowSeconds == d.WindowSeconds && c.BlockSeconds == d.BlockSeconds && c.Severity == d.Severity
}

var ruleSeverities = []string{"low", "medium", "high", "critical"}

type ruleInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Where       string `json:"where"` // sdk | platform | both
	// Severity: the platform rule's default severity ("" for SDK-only rules and sdk_detection, whose
	// findings take the SDK's severity).
	Severity string     `json:"severity"`
	Default  ruleConfig `json:"default"`
	// Needs: the coverage checks (coverage.go) whose events the rule counts; empty = nothing to report
	// beyond the SDK's middleware (or a call like recordAccess).
	Needs []string `json:"needs"`
	// ReportOnly: findings only, never a block (the action is off or monitor), because strangers can
	// cause the rule's events (cross_site_probing).
	ReportOnly bool `json:"reportOnly"`
}

// sdkRules are evaluated by the SDK in the app (packages/security-sdk/src/engine.ts has the same defaults).
var sdkRules = []ruleInfo{
	{"brute_force_ip", "Brute force from an IP", "Failed sign-ins and code checks from one IP; blocks the IP.", "sdk", "", rc(true, 20, 600, 3600), nil, false},
	{"brute_force_account", "Brute force on an account", "Failed sign-ins for one account; blocks sign-ins to that account.", "sdk", "", rc(true, 10, 600, 900), nil, false},
	{"authz_probe", "Permission probing", "Access denials for one signed-in user; blocks the user.", "sdk", "", rc(true, 30, 600, 3600), nil, false},
	{"harvest", "Record harvesting", "Distinct records one user viewed (recordAccess); alerts at 60%, blocks at the limit.", "sdk", "", rc(true, 1000, 86400, 0), nil, false},
	{"hammering", "Request hammering", "Guarded requests from one IP; blocks the IP briefly.", "sdk", "", rc(true, 300, 60, 300), nil, false},
	// Shared with platform rules of the same name (detect.go): keep the defaults equal.
	{"credential_stuffing", "Credential stuffing", "Failed sign-ins for many different accounts from one IP; blocks the IP.", "sdk", "", rc(true, 5, 600, 3600), nil, false},
	{"probing", "Unusual denials (probing)", "Denials, unauthenticated calls, rejected input and unknown routes from one IP; blocks the IP.", "sdk", "", rc(true, 30, 600, 900), nil, false},
	{"scanner", "Vulnerability scanner", "Requests for files no app serves (/.env, /.git/, ...) from one IP; blocks the IP.", "sdk", "", rc(true, 3, 600, 3600), nil, false},
	{"adaptive_probing", "Rapid probing of many endpoints", "Many different failing routes from one IP in a short time (not signed-in users' events or the adapters' automatic 401/403 reports); blocks the IP.", "sdk", "", rc(true, 15, 120, 3600), nil, false},
	{"enumeration", "Account enumeration", "Auth requests for accounts that do not exist (reason unknown_user) from one IP; blocks the IP.", "sdk", "", rc(true, 10, 600, 3600), nil, false},
	{"signup_flood", "Sign-up flood", "Sign-ups from one IP; blocks further sign-ups where the app checks this rule.", "sdk", "", rc(true, 10, 3600, 3600), nil, false},
	{"reset_flood", "Reset and link flood", "Password reset and magic link requests per account and per IP (mail bombing); blocks further requests where the app checks this rule.", "sdk", "", rc(true, 5, 3600, 3600), nil, false},
}

func allRules() []ruleInfo {
	out := slices.Clone(sdkRules)
	for _, r := range platformRules {
		if i := slices.IndexFunc(out, func(x ruleInfo) bool { return x.Name == r.Name }); i >= 0 {
			out[i].Where = "both" // one config for both tiers
			continue
		}
		out = append(out, ruleInfo{r.Name, r.Title, r.Description, "platform", "", r.Default, nil, r.ReportOnly})
	}
	for i := range out {
		out[i].Needs = ruleNeeds[out[i].Name]
		if r := platformRuleByName(out[i].Name); r != nil {
			out[i].Severity = r.Severity
		}
	}
	return out
}

func platformRuleByName(name string) *platformRule {
	for _, r := range platformRules {
		if r.Name == name {
			return r
		}
	}
	return nil
}

// legacyAction is the action matching a rule's behaviour in a policy saved before actions, from
// the global mode and auto block: enforce mode blocked in the SDK, and findings blocked their
// subject with auto block on for rules whose autoBlock was on (default: high and critical).
// putPolicy stores every action and resets mode and auto block, so this only reads old policies.
func legacyAction(s policySettings, r ruleInfo, c ruleConfig) string {
	switch {
	case !c.Enabled:
		return "off"
	case s.Mode != "enforce":
		return "monitor"
	case r.Where != "platform":
		return "block"
	}
	auto := c.AutoBlock
	if auto == nil {
		sev := c.Severity
		if sev == "" {
			sev = r.Severity
		}
		on := sev == "" || severityRank(sev) >= severityRank("high") ||
			(c.Severity == "" && r.Name == "sensitive_admin_action") // its default was high back then
		auto = &on
	}
	if s.AutoBlock && *auto {
		return "block"
	}
	return "monitor"
}

// effectiveRules overlays the stored overrides on the defaults, every rule with its action; unknown
// names are dropped.
func (s policySettings) effectiveRules() map[string]ruleConfig {
	out := map[string]ruleConfig{}
	for _, r := range allRules() {
		c := r.Default
		if o, ok := s.Rules[r.Name]; ok {
			c = o
		} else {
			c.Action = "" // a default of an old policy follows its mode (new policies: monitor)
		}
		if c.Action == "" {
			c.Action = legacyAction(s, r, c)
		}
		if r.ReportOnly && c.Action == "block" {
			c.Action = "monitor"
		}
		c.Enabled, c.AutoBlock = c.Action != "off", nil
		out[r.Name] = c
	}
	return out
}
