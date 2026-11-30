// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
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
	if ts.After(now) {
		ts = now
	}
	if ts.Before(cutoff) {
		return nil, fmt.Errorf("timestamp is older than the retention period")
	}
	e := &event{ID: strings.ToLower(in.ID), Type: in.Type, Timestamp: ts, Outcome: in.Outcome, Severity: in.Severity}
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
		e.ActorID = cut(strings.TrimSpace(a.ID), 200)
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
	e.UserAgent = cut(in.UserAgent, 512)
	if c := strings.ToUpper(strings.TrimSpace(in.Country)); c != "" && c != "XX" { // XX: Cloudflare's "unknown"
		if !countryRe.MatchString(c) {
			return nil, fmt.Errorf("country must be an ISO 3166-1 alpha-2 code or T1 (Tor)")
		}
		e.Country = c
	}
	e.Route = cut(strings.SplitN(in.Route, "?", 2)[0], 300) // never a query string: it may carry tokens
	e.Method = strings.ToUpper(cut(in.Method, 16))
	if in.Status != nil && (*in.Status < 100 || *in.Status > 599) {
		return nil, fmt.Errorf("status must be an HTTP status code")
	}
	e.Status = in.Status
	e.Service, e.Environment = cut(in.Service, 100), cut(in.Environment, 100)
	switch attrs := in.Attributes; {
	case len(attrs) == 0 || string(attrs) == "null":
		e.Attributes = json.RawMessage("{}")
	case len(attrs) > maxAttrSize:
		return nil, fmt.Errorf("attributes must be at most %d bytes of JSON", maxAttrSize)
	case attrs[0] != '{':
		return nil, fmt.Errorf("attributes must be an object")
	default:
		e.Attributes = attrs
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

// Rules: one format for the SDK (local, real time) and the platform (correlation). The policy
// carries both sets; each side uses the rules it knows.

// wouldBlockType: the SDK's report of requests a local rule would have refused in enforce mode
// (monitor mode; attributes rule, reason, subjectKind, count). client.ts reports it.
const wouldBlockType = "access.would_block"

type ruleConfig struct {
	Enabled       bool `json:"enabled"`
	Limit         int  `json:"limit"`
	WindowSeconds int  `json:"windowSeconds"`
	// BlockSeconds: the SDK's local block. For platform-only rules, the duration of their automatic
	// blocks; 0 = the project's automatic block duration (autoBlockMinutes).
	BlockSeconds int `json:"blockSeconds"`
	// Severity overrides the rule's severity (low|medium|high|critical); "" = the rule's default
	// (each tier's own: the SDK reports high for blocking detections, medium otherwise).
	Severity string `json:"severity,omitempty"`
	// AutoBlock (rules with a platform side): findings of the rule block their subject automatically
	// (still only in enforce mode with the project's autoBlock on). Absent = the default: on for
	// high and critical severities (mergeRules fills it in).
	AutoBlock *bool `json:"autoBlock,omitempty"`
}

func rc(enabled bool, limit, window, block int) ruleConfig {
	return ruleConfig{Enabled: enabled, Limit: limit, WindowSeconds: window, BlockSeconds: block}
}

// same compares two configs by value (AutoBlock is a pointer).
func (c ruleConfig) same(d ruleConfig) bool {
	b := func(p *bool) int {
		if p == nil {
			return -1
		}
		if *p {
			return 1
		}
		return 0
	}
	return c.Enabled == d.Enabled && c.Limit == d.Limit && c.WindowSeconds == d.WindowSeconds && c.BlockSeconds == d.BlockSeconds &&
		c.Severity == d.Severity && b(c.AutoBlock) == b(d.AutoBlock)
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
}

// sdkRules are evaluated by the SDK in the app (packages/security-sdk/src/engine.ts has the same defaults).
var sdkRules = []ruleInfo{
	{"brute_force_ip", "Brute force from an IP", "Failed sign-ins and code checks from one IP; blocks the IP.", "sdk", "", rc(true, 20, 600, 3600)},
	{"brute_force_account", "Brute force on an account", "Failed sign-ins for one account; blocks sign-ins to that account.", "sdk", "", rc(true, 10, 600, 900)},
	{"authz_probe", "Permission probing", "Access denials for one signed-in user; blocks the user.", "sdk", "", rc(true, 30, 600, 3600)},
	{"harvest", "Record harvesting", "Distinct records one user viewed (recordAccess); alerts at 60%, blocks at the limit.", "sdk", "", rc(true, 1000, 86400, 0)},
	{"hammering", "Request hammering", "Guarded requests from one IP; blocks the IP briefly.", "sdk", "", rc(true, 300, 60, 300)},
	// Shared with platform rules of the same name (detect.go): keep the defaults equal.
	{"credential_stuffing", "Credential stuffing", "Failed sign-ins for many different accounts from one IP; blocks the IP.", "sdk", "", rc(true, 5, 600, 3600)},
	{"probing", "Unusual denials (probing)", "Denials, unauthenticated calls, rejected input and unknown routes from one IP; blocks the IP.", "sdk", "", rc(true, 30, 600, 900)},
	{"scanner", "Vulnerability scanner", "Requests for files no app serves (/.env, /.git/, ...) from one IP; blocks the IP.", "sdk", "", rc(true, 3, 600, 3600)},
	{"enumeration", "Account enumeration", "Auth requests for accounts that do not exist (reason unknown_user) from one IP; blocks the IP.", "sdk", "", rc(true, 10, 600, 3600)},
	{"signup_flood", "Sign-up flood", "Sign-ups from one IP; blocks further sign-ups where the app checks this rule.", "sdk", "", rc(true, 10, 3600, 3600)},
	{"reset_flood", "Reset and link flood", "Password reset and magic link requests per account and per IP (mail bombing); blocks further requests where the app checks this rule.", "sdk", "", rc(true, 5, 3600, 3600)},
}

func allRules() []ruleInfo {
	out := slices.Clone(sdkRules)
	for _, r := range platformRules {
		if i := slices.IndexFunc(out, func(x ruleInfo) bool { return x.Name == r.Name }); i >= 0 {
			out[i].Where = "both" // one config for both tiers
			continue
		}
		out = append(out, ruleInfo{r.Name, r.Title, r.Description, "platform", "", r.Default})
	}
	for i := range out {
		if r := platformRuleByName(out[i].Name); r != nil {
			out[i].Severity = r.Severity
			out[i].Default.AutoBlock = defaultAutoBlock(r, "")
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

// defaultAutoBlock: today's behaviour, automatic blocks for high and critical findings. sdk_detection
// takes the SDK's severity per finding, so it defaults to on and evaluate checks the severity.
func defaultAutoBlock(r *platformRule, severity string) *bool {
	if severity == "" {
		severity = r.Severity
	}
	on := severity == "" || severityRank(severity) >= severityRank("high")
	return &on
}

// mergeRules overlays stored overrides on the defaults; unknown names are dropped.
func mergeRules(overrides map[string]ruleConfig) map[string]ruleConfig {
	out := map[string]ruleConfig{}
	for _, r := range allRules() {
		c := r.Default
		if o, ok := overrides[r.Name]; ok {
			c = o
		}
		if p := platformRuleByName(r.Name); p != nil && c.AutoBlock == nil {
			c.AutoBlock = defaultAutoBlock(p, c.Severity)
		}
		if r.Where == "sdk" {
			c.AutoBlock = nil // no platform side
		}
		out[r.Name] = c
	}
	return out
}
