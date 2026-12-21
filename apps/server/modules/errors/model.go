// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The shared contract between ingestion (ingest*.go), the read API (api*.go) and the dashboard
// (apps/web/src/modules/errors/types.ts, keep both in sync). Ingestion turns whatever a Sentry SDK
// sent into an Event and stores it as errors.events.data; the read API returns it unchanged.

// Event is a normalized error event. Optional parts are omitted when empty.
type Event struct {
	EventID     string    `json:"eventId"` // 32 hex characters, as the SDK sent it
	Timestamp   time.Time `json:"timestamp"`
	ReceivedAt  time.Time `json:"receivedAt"`
	Level       string    `json:"level"` // fatal, error, warning, info, debug
	Platform    string    `json:"platform,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Release     string    `json:"release,omitempty"`
	Dist        string    `json:"dist,omitempty"`
	ServerName  string    `json:"serverName,omitempty"`
	Transaction string    `json:"transaction,omitempty"`
	Logger      string    `json:"logger,omitempty"`
	// Message is the formatted message (logentry.formatted, logentry.message or message).
	Message string `json:"message,omitempty"`
	// Exceptions in Sentry order: the last one is the exception that was raised, earlier ones are
	// its causes.
	Exceptions  []Exception       `json:"exceptions,omitempty"`
	Threads     []Thread          `json:"threads,omitempty"` // only threads with a stack trace
	Breadcrumbs []Breadcrumb      `json:"breadcrumbs,omitempty"`
	Request     *Request          `json:"request,omitempty"`
	User        map[string]any    `json:"user,omitempty"`     // id, email, username, ip_address, ...
	Client      *Client           `json:"client,omitempty"`   // derived at ingestion (enrich.go)
	Tags        [][2]string       `json:"tags,omitempty"`     // sorted by key
	Contexts    map[string]any    `json:"contexts,omitempty"` // os, browser, runtime, device, trace, ...
	Extra       map[string]any    `json:"extra,omitempty"`
	SDK         *SDK              `json:"sdk,omitempty"`
	Fingerprint []string          `json:"fingerprint,omitempty"` // as sent, if any
	Modules     map[string]string `json:"modules,omitempty"`     // package versions
	// ProcessingNotes say what ingestion could not do for this event, e.g. minified frames without a
	// matching source map (symbolicate.go), so the dashboard and Copy for AI can say so.
	ProcessingNotes []string `json:"processingNotes,omitempty"`
}

type Exception struct {
	Type       string      `json:"type"`
	Value      string      `json:"value,omitempty"`
	Module     string      `json:"module,omitempty"`
	Mechanism  *Mechanism  `json:"mechanism,omitempty"`
	Stacktrace *Stacktrace `json:"stacktrace,omitempty"`
}

type Mechanism struct {
	Type    string `json:"type"`
	Handled *bool  `json:"handled,omitempty"`
}

type Thread struct {
	ID         string      `json:"id,omitempty"`
	Name       string      `json:"name,omitempty"`
	Crashed    bool        `json:"crashed,omitempty"`
	Current    bool        `json:"current,omitempty"`
	Stacktrace *Stacktrace `json:"stacktrace,omitempty"`
}

// Stacktrace frames in Sentry order: oldest call first, the frame that raised last.
type Stacktrace struct {
	Frames []Frame `json:"frames"`
}

type Frame struct {
	Filename    string         `json:"filename,omitempty"`
	AbsPath     string         `json:"absPath,omitempty"`
	Module      string         `json:"module,omitempty"`
	Function    string         `json:"function,omitempty"`
	Lineno      int            `json:"lineno,omitempty"`
	Colno       int            `json:"colno,omitempty"`
	InApp       bool           `json:"inApp"`
	ContextLine string         `json:"contextLine,omitempty"`
	PreContext  []string       `json:"preContext,omitempty"`
	PostContext []string       `json:"postContext,omitempty"`
	Vars        map[string]any `json:"vars,omitempty"`
	// The minified location, set when a source map rewrote the frame (symbolicate.go).
	RawFilename string `json:"rawFilename,omitempty"`
	RawLineno   int    `json:"rawLineno,omitempty"`
	RawColno    int    `json:"rawColno,omitempty"`
}

type Breadcrumb struct {
	Timestamp time.Time      `json:"timestamp"`
	Type      string         `json:"type,omitempty"`
	Category  string         `json:"category,omitempty"`
	Level     string         `json:"level,omitempty"`
	Message   string         `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

type Request struct {
	Method      string      `json:"method,omitempty"`
	URL         string      `json:"url,omitempty"`
	QueryString string      `json:"queryString,omitempty"`
	Headers     [][2]string `json:"headers,omitempty"`
	Data        any         `json:"data,omitempty"`
}

// Client is what ingestion derived about the end user's client from its IP and user agent.
type Client struct {
	IP          string `json:"ip,omitempty"` // empty with PULSEWARD_ERRORS_STORE_IP=false
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"countryCode,omitempty"`
	Region      string `json:"region,omitempty"`
	City        string `json:"city,omitempty"`
	ASN         uint32 `json:"asn,omitempty"`
	Browser     string `json:"browser,omitempty"`    // name and version
	OS          string `json:"os,omitempty"`         // name and version
	Device      string `json:"device,omitempty"`     // brand and model
	DeviceType  string `json:"deviceType,omitempty"` // desktop, mobile, tablet, bot
	UserAgent   string `json:"userAgent,omitempty"`
}

type SDK struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Issue is the read API's issue representation.
type Issue struct {
	ID           string         `json:"id"`
	Number       int64          `json:"number"` // per project; the short ID <PROJECT SLUG>-<number> is the URL key
	Title        string         `json:"title"`
	Culprit      string         `json:"culprit"`
	Type         string         `json:"type"`
	Level        string         `json:"level"`
	Platform     string         `json:"platform"`
	Status       string         `json:"status"` // unresolved, resolved, ignored
	FirstSeen    time.Time      `json:"firstSeen"`
	LastSeen     time.Time      `json:"lastSeen"`
	EventCount   int64          `json:"eventCount"` // in the selected environment, if one is selected
	FirstRelease string         `json:"firstRelease"`
	LastRelease  string         `json:"lastRelease"`
	UserCount    int64          `json:"userCount"` // distinct affected users, all environments
	AssigneeID   *string        `json:"-"`
	Assignee     *kernel.Person `json:"assignee" db:"-"` // null = unassigned
	ProjectID    string         `json:"-"`
	Project      string         `json:"project" db:"-"` // project slug: the short ID is <PROJECT>-<number>
	ShortID      string         `json:"shortId" db:"-"` // <PROJECT SLUG upper-case>-<number>, e.g. WEB-42: the issue's key in URLs and API paths
	URL          string         `json:"url" db:"-"`     // the dashboard page: absolute with PULSEWARD_BASE_URL, else a path
	// StatusDetails is the condition of a resolved or ignored issue ({} without one), see issue_actions.go.
	StatusDetails statusDetails `json:"statusDetails" db:"-"`
	// The columns StatusDetails is built from (issueSQL).
	Resolution        string     `json:"-"`
	ResolutionRelease string     `json:"-"`
	IgnoreUntil       *time.Time `json:"-"`
	IgnoreEventsLeft  *int64     `json:"-"`
	IgnoreUsersLeft   *int64     `json:"-"`
	IgnoreEscalating  bool       `json:"-"`
	// SampledEvents were counted but not stored: more than PULSEWARD_ERRORS_ISSUE_HOURLY_CAP in one hour.
	SampledEvents int64 `json:"sampledEvents"`
	// Trend is the issue list's ?trend=24h|14d: events per UTC hour or day, oldest first.
	Trend []int64 `json:"trend,omitempty" db:"-"`
	// Links are the issue's external links (tickets), oldest first (links.go).
	Links []IssueLink `json:"links" db:"-"`
}

// Limits on what is stored per event. Ingestion truncates rather than rejects.
const (
	maxEventBytes   = 1 << 20 // normalized JSON
	maxBreadcrumbs  = 100     // the most recent ones
	maxFrames       = 250     // keeps the oldest and newest frames
	maxExceptions   = 50      // of a chain, the ones closest to the raised one
	maxThreads      = 100     // always with the crashed or current one
	maxNameRunes    = 200     // release and environment: indexed, and Sentry's limit for releases
	maxStringBytes  = 16 << 10
	maxContextLines = 5 // per side of the context line
)
