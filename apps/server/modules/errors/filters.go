// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Inbound filters (Sentry's): events matching an enabled filter of their project are answered
// like stored ones (200 with the event ID) but dropped before grouping and storage, and counted
// per filter and UTC day (errors.filter_stats, buffered in memory and flushed every 10 s).
// Filtered events still count towards the per-project rate limit.
//
//	GET /filters  -> {filters: Filters, stats: [{day, filter, count}] (last 30 days)}  errors.settings.manage
//	PUT /filters  Filters -> {filters}, audit errors.filters.updated                     errors.settings.manage
//
// Defaults (a project without a row): browserExtensions and webCrawlers on, the rest off.
// Projects that had received events before migration 0015 got a row with everything off.

const (
	maxFilterPatterns = 50
	maxFilterPattern  = 200 // characters
	filterCacheTTL    = 30 * time.Second
	filterStatsDays   = 30
)

// Filter names, as counted in errors.filter_stats.
const (
	filterLocalhost  = "localhost"
	filterExtensions = "browser_extensions"
	filterLegacy     = "legacy_browsers"
	filterCrawlers   = "web_crawlers"
	filterMessages   = "error_messages"
	filterReleases   = "releases"
)

// Filters are a project's inbound filter settings (types.ts mirrors them).
type Filters struct {
	Localhost         bool     `json:"localhost"`
	BrowserExtensions bool     `json:"browserExtensions"`
	LegacyBrowsers    bool     `json:"legacyBrowsers"`
	WebCrawlers       bool     `json:"webCrawlers"`
	ErrorMessages     []string `json:"errorMessages"` // globs, * matches anything, case-insensitive
	Releases          []string `json:"releases"`      // globs
}

var defaultFilters = Filters{BrowserExtensions: true, WebCrawlers: true, ErrorMessages: []string{}, Releases: []string{}}

type compiledFilters struct {
	Filters
	messages, releases []*regexp.Regexp
	at                 time.Time
}

// filterCache holds each project's compiled filters for filterCacheTTL (saving drops the entry in
// this process; other instances pick the change up within the TTL).
// ponytail: one entry per project that sent events, bounded by the project count.
var filterCache = struct {
	sync.Mutex
	m map[string]*compiledFilters
}{m: map[string]*compiledFilters{}}

// glob compiles a filter pattern: * matches any text, everything else literally, case-insensitive.
func glob(p string) *regexp.Regexp {
	parts := strings.Split(p, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile(`(?is)^` + strings.Join(parts, ".*") + `$`)
}

func compile(f Filters) *compiledFilters {
	c := &compiledFilters{Filters: f, at: time.Now()}
	for _, p := range f.ErrorMessages {
		c.messages = append(c.messages, glob(p))
	}
	for _, p := range f.Releases {
		c.releases = append(c.releases, glob(p))
	}
	return c
}

func (m *Module) loadFilters(ctx context.Context, projectID string) (Filters, error) {
	f := defaultFilters
	err := m.deps.Pool.QueryRow(ctx, `SELECT localhost, browser_extensions, legacy_browsers, web_crawlers, error_messages, releases
		FROM errors.inbound_filters WHERE project_id = $1`, projectID).Scan(&f.Localhost, &f.BrowserExtensions, &f.LegacyBrowsers,
		&f.WebCrawlers, &f.ErrorMessages, &f.Releases)
	if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("load filters: %w", err)
	}
	return f, nil
}

func (m *Module) projectFilters(ctx context.Context, projectID string) (*compiledFilters, error) {
	filterCache.Lock()
	c := filterCache.m[projectID]
	filterCache.Unlock()
	if c != nil && time.Since(c.at) < filterCacheTTL {
		return c, nil
	}
	f, err := m.loadFilters(ctx, projectID)
	if err != nil {
		return nil, err
	}
	c = compile(f)
	filterCache.Lock()
	filterCache.m[projectID] = c
	filterCache.Unlock()
	return c, nil
}

// Known noise from browser extensions and injected scripts (Sentry's browser extension filter):
// the raising frame's URL, or the error message.
var (
	extensionURLRe = regexp.MustCompile(`(?i)^(chrome|chrome-extension|moz-extension|safari-extension|safari-web-extension|ms-browser-extension|resource|webkit-masked-url)://|` +
		`graph\.facebook\.com|connect\.facebook\.net|eatdifferent\.com\.woopra-ns\.com|static\.woopra\.com/js/woopra\.js|` +
		`127\.0\.0\.1:4001/isrunning|webappstoolbarba\.texthelp\.com|metrics\.itunes\.apple\.com\.edgesuite\.net`)
	extensionMessageRe = regexp.MustCompile(`top\.GLOBALS|originalCreateNotification|canvas\.contentDocument|MyApp_RemoveAllHighlights|` +
		`atomicFindClose|jigsaw is not defined|ComboSearch is not defined|http://loading\.retry\.widdit\.com/|fb_xd_fragment|` +
		`bmi_SafeAddOnload|EBCallBackMessageReceived|_gCrWeb|conduitPage|null is not an object \(evaluating 'elt\.parentNode'\)|` +
		`plugin\.setSuspendState is not a function|Can't find variable: gmo|Can't find variable: _AutofillCallbackHandler|` +
		`__firefox__|vid_mate_check is not defined|SecurityError: Blocked a frame with origin`)
	// Crawlers the user agent parser does not flag as bots (Sentry's web crawler list).
	crawlerRe = regexp.MustCompile(`(?i)\bbot\b|bot/|crawler|spider|slurp|mediapartners|facebookexternalhit|ia_archiver|` +
		`pingdom|lytics|sogou|exabot|bingpreview|google-structured-data|googleother|uptimerobot|statuscake`)
)

// legacyBelow: browsers older than these major versions (roughly before 2018) are legacy; 0 = every version.
var legacyBelow = map[string]int{
	"Internet Explorer": 0, "MSIE": 0, "Trident": 0, "Edge": 79, "Safari": 12, "Mobile Safari": 12, "Firefox": 60, "Chrome": 64,
	"Opera": 50, "Opera Mini": 8, "Samsung Browser": 8,
}

func legacyBrowser(name, version string) bool {
	below, ok := legacyBelow[name]
	if !ok {
		return false
	}
	if below == 0 {
		return true
	}
	major, err := strconv.Atoi(strings.SplitN(version, ".", 2)[0])
	return err == nil && major < below
}

// filterEvent returns the name of the first enabled filter n matches, "" if none. raw is the
// payload as sent; requestIP and requestUA come from the ingest request (as for enrich).
func filterEvent(f *compiledFilters, n *normalized, raw map[string]any, requestIP, requestUA string) string {
	ev := &n.Event
	browser := isBrowser(ev)
	if f.Localhost {
		if ip := clientIP(ev, raw, requestIP, browser); ip.IsLoopback() {
			return filterLocalhost
		}
		if ev.Request != nil {
			if u, err := url.Parse(ev.Request.URL); err == nil {
				h := strings.ToLower(u.Hostname())
				if a, err := netip.ParseAddr(h); h == "localhost" || strings.HasSuffix(h, ".localhost") || (err == nil && a.IsLoopback()) {
					return filterLocalhost
				}
			}
		}
	}
	if f.BrowserExtensions && extensionNoise(ev) {
		return filterExtensions
	}
	if f.LegacyBrowsers || f.WebCrawlers {
		ua := header(ev.Request, "User-Agent")
		if ua == "" && browser {
			ua = requestUA
		}
		if ua != "" {
			info := clientinfo.Lookup(netip.Addr{}, ua)
			if f.WebCrawlers && (info.DeviceType == "bot" || crawlerRe.MatchString(ua)) {
				return filterCrawlers
			}
			if f.LegacyBrowsers && legacyBrowser(info.Browser, info.BrowserVersion) {
				return filterLegacy
			}
		}
	}
	if len(f.messages) > 0 {
		for _, s := range messages(ev) {
			if slices.ContainsFunc(f.messages, func(re *regexp.Regexp) bool { return re.MatchString(s) }) {
				return filterMessages
			}
		}
	}
	if ev.Release != "" && slices.ContainsFunc(f.releases, func(re *regexp.Regexp) bool { return re.MatchString(ev.Release) }) {
		return filterReleases
	}
	return ""
}

// messages are the texts error message patterns match: the message and each exception as
// "Type: value" (or whichever of both it has).
func messages(ev *Event) []string {
	var out []string
	if ev.Message != "" {
		out = append(out, ev.Message)
	}
	for _, e := range ev.Exceptions {
		switch {
		case e.Type == "":
			out = append(out, e.Value)
		case e.Value == "":
			out = append(out, e.Type)
		default:
			out = append(out, e.Type+": "+e.Value)
		}
	}
	return out
}

// extensionNoise: the frame that raised the error belongs to a browser extension or a known
// injected script, or the message is a known extension error. Frames further down the stack
// do not count, so an app error merely called from an extension is kept.
func extensionNoise(ev *Event) bool {
	if len(ev.Exceptions) > 0 {
		e := ev.Exceptions[len(ev.Exceptions)-1]
		if st := e.Stacktrace; st != nil && len(st.Frames) > 0 {
			f := st.Frames[len(st.Frames)-1]
			if extensionURLRe.MatchString(f.AbsPath) || extensionURLRe.MatchString(f.Filename) || extensionURLRe.MatchString(f.RawFilename) {
				return true
			}
		}
	}
	return slices.ContainsFunc(messages(ev), extensionMessageRe.MatchString)
}

// Filtered event counts, buffered per (project, UTC day, filter) and flushed by runFilterStats.
type statKey struct{ project, day, filter string }

var filterStats = struct {
	sync.Mutex
	m map[statKey]int64
}{m: map[statKey]int64{}}

func countFiltered(projectID, filter string, now time.Time) {
	filterStats.Lock()
	filterStats.m[statKey{projectID, now.UTC().Format(time.DateOnly), filter}]++
	filterStats.Unlock()
}

// flushFilterStats writes the buffered counts; on failure they are put back, except those of a
// project deleted meanwhile.
func (m *Module) flushFilterStats(ctx context.Context) error {
	filterStats.Lock()
	buf := filterStats.m
	filterStats.m = map[statKey]int64{}
	filterStats.Unlock()
	if len(buf) == 0 {
		return nil
	}
	err := m.writeFilterStats(ctx, buf)
	if isForeignKey(err) { // one deleted project fails the whole statement: write each row alone
		err = nil
		for k, n := range buf {
			e := m.writeFilterStats(ctx, map[statKey]int64{k: n})
			if e == nil || isForeignKey(e) {
				delete(buf, k)
			} else {
				err = e
			}
		}
	}
	if err != nil {
		filterStats.Lock()
		for k, n := range buf {
			filterStats.m[k] += n
		}
		filterStats.Unlock()
		return fmt.Errorf("flush filter stats: %w", err)
	}
	return nil
}

func (m *Module) writeFilterStats(ctx context.Context, buf map[statKey]int64) error {
	var projects, days, filters []string
	var counts []int64
	for k, n := range buf {
		projects, days, filters, counts = append(projects, k.project), append(days, k.day), append(filters, k.filter), append(counts, n)
	}
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.filter_stats AS s (project_id, day, filter, count)
		SELECT * FROM unnest($1::uuid[], $2::date[], $3::text[], $4::bigint[])
		ON CONFLICT (project_id, day, filter) DO UPDATE SET count = s.count + EXCLUDED.count`, projects, days, filters, counts)
	return err
}

func isForeignKey(err error) bool {
	pe, ok := stderrors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "23503"
}

func (m *Module) runFilterStats(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := m.flushFilterStats(context.WithoutCancel(ctx)); err != nil {
				m.deps.Log.Error("errors filter stats", "err", err)
			}
			return
		case <-t.C:
		}
		if err := m.flushFilterStats(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("errors filter stats", "err", err)
		}
	}
}

func (m *Module) registerFilters(r *kernel.Router) {
	r.Project("GET", "/filters", "errors.settings.manage", m.getFilters)
	r.Project("PUT", "/filters", "errors.settings.manage", m.putFilters)
}

type filterStat struct {
	Day    string `json:"day"`
	Filter string `json:"filter"`
	Count  int64  `json:"count"`
}

func (m *Module) getFilters(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	f, err := m.loadFilters(ctx, p.ID)
	if err != nil {
		return err
	}
	if err := m.flushFilterStats(ctx); err != nil {
		m.deps.Log.Error("errors filter stats", "err", err)
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT day::text, filter, count FROM errors.filter_stats
		WHERE project_id = $1 AND day > (now() AT TIME ZONE 'UTC')::date - $2::int ORDER BY day DESC, filter`, p.ID, filterStatsDays)
	stats, err := pgx.CollectRows(rows, pgx.RowToStructByPos[filterStat])
	if err != nil {
		return fmt.Errorf("filter stats: %w", err)
	}
	if stats == nil {
		stats = []filterStat{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"filters": f, "stats": stats})
	return nil
}

// cleanPatterns trims, drops empty and duplicate patterns and checks the limits.
func cleanPatterns(in []string, field string, bad map[string]string) []string {
	out := []string{}
	for _, p := range in {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	switch {
	case len(out) > maxFilterPatterns:
		bad[field] = fmt.Sprintf("at most %d patterns", maxFilterPatterns)
	case slices.ContainsFunc(out, func(p string) bool { return utf8.RuneCountInString(p) > maxFilterPattern }):
		bad[field] = fmt.Sprintf("each pattern at most %d characters", maxFilterPattern)
	case slices.ContainsFunc(out, func(p string) bool { return strings.Trim(p, "*") == "" }):
		bad[field] = "a pattern of only * would drop every event"
	}
	return out
}

func (m *Module) putFilters(w http.ResponseWriter, r *http.Request) error {
	var in Filters
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.ErrorMessages = cleanPatterns(in.ErrorMessages, "errorMessages", bad)
	in.Releases = cleanPatterns(in.Releases, "releases", bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.inbound_filters AS f (project_id, localhost, browser_extensions, legacy_browsers,
			web_crawlers, error_messages, releases) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (project_id) DO UPDATE SET localhost = $2, browser_extensions = $3, legacy_browsers = $4, web_crawlers = $5,
			error_messages = $6, releases = $7, updated_at = now()`,
		p.ID, in.Localhost, in.BrowserExtensions, in.LegacyBrowsers, in.WebCrawlers, in.ErrorMessages, in.Releases); err != nil {
		return fmt.Errorf("save filters: %w", err)
	}
	filterCache.Lock()
	delete(filterCache.m, p.ID)
	filterCache.Unlock()
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.filters.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"localhost": in.Localhost, "browserExtensions": in.BrowserExtensions,
			"legacyBrowsers": in.LegacyBrowsers, "webCrawlers": in.WebCrawlers, "errorMessages": in.ErrorMessages, "releases": in.Releases}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"filters": in})
	return nil
}
