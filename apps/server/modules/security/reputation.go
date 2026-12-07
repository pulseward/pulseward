// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/config"
)

// IP reputation: free public lists the module downloads itself, only while at least one project
// turned reputation on (Policy page, off by default). Each source's download is claimed first
// (checked_at, one atomic upsert), so however many instances run, a source is fetched at most once an
// hour, also after failures or restarts; every instance reads the entries from the database into
// memory (reload, every minute).
//
// Use: ingest tags the events of projects with reputation on (events.reputation, stored at ingest
// so the tag shows what the lists said at the time and the events filter is a plain column test),
// IP profiles add the lists' current answer, and the policy carries the ranges of the categories a
// project blocks (blockReputation), which the SDKs refuse (or only report) on guarded requests.
//
// Sources (fixed vendor URLs, no user input, so a plain client; content is validated strictly and a
// download that does not parse keeps the previous entries):
//   - tor: Tor Project's exit list, https://check.torproject.org/torbulkexitlist (public data)
//   - spamhaus: Spamhaus DROP v4 and v6 (EDROP was merged into DROP in 2024), free under the DROP
//     terms https://www.spamhaus.org/drop/terms/: each installation downloads itself (at most
//     hourly), the list's date and copyright text stay with the data (reputation_sources, shown on
//     the Policy page with the credit), no use of the Spamhaus name in promotion
//   - botnet: abuse.ch Feodo Tracker recommended C2 blocklist, CC0
//
// datacenter is a tag only: from the event's ASN (clientinfo) and a short list of well-known
// hosting and cloud networks. It is never served as a block: the SDK sees IPs, not ASNs, and the
// ranges of those networks would exceed any sensible policy size.

const (
	repMaxBody     = 4 << 20        // per download
	repMaxEntries  = 100_000        // per source
	repPolicyCap   = 20_000         // ranges in one policy, over all blocked categories
	repEvery       = 24 * time.Hour // a successful download is repeated after this
	repRetry       = time.Hour      // a failed one after this (never sooner: the DROP terms' minimum)
	repFetchTimout = 30 * time.Second
)

// repBlockable are the categories a project can block, in the order the policy fills its cap.
var repBlockable = []string{"tor", "botnet", "spamhaus"}

// repCategories are all tags an event can carry.
var repCategories = append(slices.Clone(repBlockable), "datacenter")

type repSource struct {
	Name, Category, URL string
	Parse               func([]byte) (repList, error)
	AllowEmpty          bool // the list can legitimately be empty (Feodo has had days without C2s)
}

// repList is a parsed download: its ranges plus the list's own metadata where it has some.
type repList struct {
	Prefixes  []netip.Prefix
	Copyright string     // the list's copyright text, kept with the data
	ListedAt  *time.Time // the list's own timestamp
}

var defaultRepSources = []repSource{
	{"tor", "tor", "https://check.torproject.org/torbulkexitlist", parseIPLines, false},
	{"spamhaus_drop_v4", "spamhaus", "https://www.spamhaus.org/drop/drop_v4.json", parseDropJSON, false},
	{"spamhaus_drop_v6", "spamhaus", "https://www.spamhaus.org/drop/drop_v6.json", parseDropJSON, false},
	{"feodo", "botnet", "https://feodotracker.abuse.ch/downloads/ipblocklist_recommended.txt", parseIPLines, true},
}

// datacenterASNs: well-known hosting and cloud networks. Kept short on purpose: a tag, not a block.
var datacenterASNs = map[uint32]string{
	16509: "Amazon AWS", 14618: "Amazon AWS", 396982: "Google Cloud", 8075: "Microsoft Azure",
	31898: "Oracle Cloud", 14061: "DigitalOcean", 24940: "Hetzner", 16276: "OVH", 63949: "Akamai Linode",
	20473: "Vultr", 12876: "Scaleway", 51167: "Contabo", 45102: "Alibaba Cloud", 132203: "Tencent Cloud",
	60781: "Leaseweb", 9009: "M247",
}

// repSpecial4 are IPv4 ranges no reputation list may touch (private, shared/CGNAT, loopback,
// link-local, multicast and reserved); IPv6 must lie in global unicast 2000::/3.
var repSpecial4 = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("224.0.0.0/3")}

var repGlobal6 = netip.MustParsePrefix("2000::/3")

// checkPrefix rejects what no public reputation list contains: overly broad ranges and ranges
// overlapping special addresses (a list naming 10.0.0.0/8 or 172.0.0.0/8 would block internal traffic).
func checkPrefix(p netip.Prefix) (netip.Prefix, error) {
	p = p.Masked()
	a := p.Addr()
	if (a.Is4() && p.Bits() < 8) || (a.Is6() && p.Bits() < 12) {
		return p, fmt.Errorf("%s is too broad", p)
	}
	if a.Is4() && slices.ContainsFunc(repSpecial4, p.Overlaps) || a.Is6() && !repGlobal6.Contains(a) {
		return p, fmt.Errorf("%s is not a public address", p)
	}
	return p, nil
}

func parsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return p, fmt.Errorf("%q is not an IP address or CIDR", cut(s, 60))
		}
		return checkPrefix(p)
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%q is not an IP address or CIDR", cut(s, 60))
	}
	a = a.Unmap()
	return checkPrefix(netip.PrefixFrom(a, a.BitLen()))
}

// parseIPLines reads one IP or CIDR per line; empty lines and # or ; comments are skipped.
func parseIPLines(b []byte) (repList, error) {
	var out []netip.Prefix
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		p, err := parsePrefix(line)
		if err != nil {
			return repList{}, fmt.Errorf("line %d: %w", n, err)
		}
		if out = append(out, p); len(out) > repMaxEntries {
			return repList{}, fmt.Errorf("more than %d entries", repMaxEntries)
		}
	}
	if err := sc.Err(); err != nil {
		return repList{}, fmt.Errorf("read: %w", err)
	}
	return repList{Prefixes: out}, nil
}

// parseDropJSON reads Spamhaus' NDJSON: {"cidr": ..., "sblid": ..., "rir": ...} per line, ending in
// {"type": "metadata", "timestamp": <unix>, "records": n, "copyright": ..., "terms": ...}.
func parseDropJSON(b []byte) (repList, error) {
	var out repList
	meta, records := false, 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r struct {
			CIDR      string `json:"cidr"`
			Type      string `json:"type"`
			Timestamp int64  `json:"timestamp"`
			Records   int    `json:"records"`
			Copyright string `json:"copyright"`
		}
		if err := json.Unmarshal(line, &r); err != nil {
			return repList{}, fmt.Errorf("line %d: not JSON", n)
		}
		if r.Type == "metadata" {
			meta, records, out.Copyright = true, r.Records, cut(strings.TrimSpace(r.Copyright), 200)
			if r.Timestamp > 0 {
				t := time.Unix(r.Timestamp, 0).UTC()
				out.ListedAt = &t
			}
			continue
		}
		p, err := parsePrefix(r.CIDR)
		if err != nil {
			return repList{}, fmt.Errorf("line %d: %w", n, err)
		}
		if out.Prefixes = append(out.Prefixes, p); len(out.Prefixes) > repMaxEntries {
			return repList{}, fmt.Errorf("more than %d entries", repMaxEntries)
		}
	}
	if err := sc.Err(); err != nil {
		return repList{}, fmt.Errorf("read: %w", err)
	}
	if !meta {
		return repList{}, errors.New("no metadata line (truncated download?)")
	}
	if records > 0 && records != len(out.Prefixes) {
		return repList{}, fmt.Errorf("metadata names %d records, the list has %d", records, len(out.Prefixes))
	}
	return out, nil
}

// reputation holds the downloaded lists in memory.
type reputation struct {
	sources []repSource
	client  *http.Client
	kick    chan struct{} // a project turned reputation on: check the sources now

	mu    sync.RWMutex
	stamp string                 // the sources' fetched_at loaded
	nets  map[netip.Prefix]uint8 // category bits by range (IPv6 at most /64)
	lens  [2][]int               // prefix lengths present, IPv4 and IPv6
	lists map[string][]string    // per category, sorted by address, for the policy
}

func newReputation() *reputation {
	client := &http.Client{Timeout: repFetchTimout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 3 { // the sources are fixed https URLs: follow nothing else
			return errors.New("unexpected redirect")
		}
		return nil
	}}
	return &reputation{sources: defaultRepSources, client: client, kick: make(chan struct{}, 1)}
}

// wake asks the download loop to check the sources now (non-blocking).
func (r *reputation) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// lookup returns the categories whose lists contain ip (nil when none or ip is invalid).
func (r *reputation) lookup(ip netip.Addr) []string {
	if !ip.IsValid() {
		return nil
	}
	ip = ip.Unmap()
	fam := 0
	if ip.Is6() {
		fam = 1
	}
	r.mu.RLock()
	var bits uint8
	for _, l := range r.lens[fam] {
		p, _ := ip.Prefix(l)
		bits |= r.nets[p]
	}
	r.mu.RUnlock()
	var out []string
	for i, c := range repBlockable {
		if bits&(1<<i) != 0 {
			out = append(out, c)
		}
	}
	return out
}

// tags are the reputation tags of an event: the listed categories plus datacenter by ASN.
func (r *reputation) tags(ip netip.Addr, asn uint32) []string {
	out := r.lookup(ip)
	if _, ok := datacenterASNs[asn]; ok {
		out = append(out, "datacenter")
	}
	if out == nil {
		return []string{}
	}
	return out
}

// blocked returns the ranges of the categories the policy blocks and of those it only monitors,
// at most repPolicyCap in all (filled in repBlockable order; a category in both lists blocks).
func (r *reputation) blocked(block, monitor []string) (blocked, monitored map[string][]string) {
	blocked, monitored = map[string][]string{}, map[string][]string{}
	left := repPolicyCap
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, c := range repBlockable {
		out := blocked
		switch {
		case slices.Contains(block, c):
		case slices.Contains(monitor, c):
			out = monitored
		default:
			continue
		}
		list := r.lists[c]
		if len(list) > left {
			list = list[:left]
		}
		out[c], left = list, left-len(list)
	}
	return blocked, monitored
}

// reload reads the entries into memory when a download landed since the last reload.
func (r *reputation) reload(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) error {
	// Every source's fetched_at, not their maximum: instances download different sources at once, so a
	// later commit can carry an earlier time.
	var stamp string
	if err := q.QueryRow(ctx, `SELECT COALESCE(string_agg(source || '=' || COALESCE(fetched_at::text, ''), ',' ORDER BY source), '')
		FROM security.reputation_sources`).Scan(&stamp); err != nil {
		return fmt.Errorf("reputation stamp: %w", err)
	}
	r.mu.RLock()
	same := stamp == r.stamp
	r.mu.RUnlock()
	if same {
		return nil
	}
	rows, _ := q.Query(ctx, `SELECT category, cidr FROM security.reputation_entries`)
	nets := map[netip.Prefix]uint8{}
	var cat string
	var p netip.Prefix
	if _, err := pgx.ForEachRow(rows, []any{&cat, &p}, func() error {
		i := slices.Index(repBlockable, cat)
		if i < 0 {
			return nil
		}
		if p.Addr().Is6() && p.Bits() > 64 { // the SDKs key IPv6 by its /64, so do the lists
			p, _ = p.Addr().Prefix(64)
		}
		nets[p.Masked()] |= 1 << i
		return nil
	}); err != nil {
		return fmt.Errorf("reputation entries: %w", err)
	}
	var lens [2]map[int]bool
	lens[0], lens[1] = map[int]bool{}, map[int]bool{}
	byCat := map[string][]netip.Prefix{}
	for p, bits := range nets {
		fam := 0
		if p.Addr().Is6() {
			fam = 1
		}
		lens[fam][p.Bits()] = true
		for i, c := range repBlockable {
			if bits&(1<<i) != 0 {
				byCat[c] = append(byCat[c], p)
			}
		}
	}
	lists := map[string][]string{}
	for c, l := range byCat {
		slices.SortFunc(l, comparePrefix)
		lists[c] = make([]string, len(l))
		for i, p := range l {
			lists[c][i] = p.String()
		}
	}
	r.mu.Lock()
	r.stamp, r.nets, r.lists = stamp, nets, lists
	for fam := range lens {
		r.lens[fam] = slices.Sorted(maps.Keys(lens[fam]))
	}
	r.mu.Unlock()
	return nil
}

func comparePrefix(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

// fetch downloads and parses one source.
func (r *reputation) fetch(ctx context.Context, s repSource) (repList, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return repList{}, err
	}
	req.Header.Set("User-Agent", "pulseward/"+config.Version)
	res, err := r.client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok { // url.Error repeats the URL; the source name says enough
			err = ue.Err
		}
		return repList{}, fmt.Errorf("download failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return repList{}, fmt.Errorf("download answered %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, repMaxBody+1))
	if err != nil {
		return repList{}, fmt.Errorf("download failed: %w", err)
	}
	if len(b) > repMaxBody {
		return repList{}, fmt.Errorf("larger than %d MB", repMaxBody>>20)
	}
	list, err := s.Parse(b)
	if err != nil {
		return repList{}, err
	}
	if len(list.Prefixes) == 0 && !s.AllowEmpty {
		return repList{}, errors.New("empty list")
	}
	return list, nil
}

// refreshDue downloads every source that is due, but only while a project has reputation on. A
// download is claimed first: one upsert sets checked_at only when the last attempt is old enough
// (repEvery after a success, repRetry after a failure or before a first success), so concurrent
// instances never fetch a source twice and a crash or restart mid-download still waits repRetry. No transaction stays open during
// the download; the entries are replaced in one short transaction afterwards.
func (m *Module) refreshDue(ctx context.Context) error {
	var on bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security.policies WHERE reputation)`).Scan(&on); err != nil {
		return fmt.Errorf("reputation enabled: %w", err)
	}
	if !on {
		return nil
	}
	for _, s := range m.rep.sources {
		var claimed bool
		err := m.deps.Pool.QueryRow(ctx, `INSERT INTO security.reputation_sources AS r (source, category, checked_at) VALUES ($1, $2, now())
			ON CONFLICT (source) DO UPDATE SET checked_at = now(), category = $2
			WHERE r.checked_at <= now() - CASE WHEN r.error = '' AND r.fetched_at IS NOT NULL THEN $3::interval ELSE $4::interval END RETURNING true`,
			s.Name, s.Category, repEvery, repRetry).Scan(&claimed)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // not due, or another instance claimed it
		}
		if err != nil {
			return fmt.Errorf("reputation %s: claim: %w", s.Name, err)
		}
		list, ferr := m.rep.fetch(ctx, s)
		if ferr != nil {
			m.deps.Log.Warn("security: reputation list download failed", "source", s.Name, "err", ferr)
			if _, err := m.deps.Pool.Exec(ctx, `UPDATE security.reputation_sources SET error = $2 WHERE source = $1`, s.Name, cut(ferr.Error(), 300)); err != nil {
				return fmt.Errorf("reputation %s: %w", s.Name, err)
			}
			continue
		}
		slices.SortFunc(list.Prefixes, comparePrefix)
		ps := slices.Compact(list.Prefixes)
		err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE security.reputation_sources SET fetched_at = now(), entries = $2, error = '', copyright = $3, listed_at = $4
				WHERE source = $1`, s.Name, len(ps), list.Copyright, list.ListedAt); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM security.reputation_entries WHERE source = $1`, s.Name); err != nil {
				return err
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"security", "reputation_entries"}, []string{"source", "category", "cidr"},
				pgx.CopyFromSlice(len(ps), func(i int) ([]any, error) { return []any{s.Name, s.Category, ps[i]}, nil }))
			return err
		})
		if err != nil {
			return fmt.Errorf("reputation %s: %w", s.Name, err)
		}
	}
	return nil
}

// runReputation reloads the lists every minute and downloads due sources (also right after a
// project turned reputation on).
func (m *Module) runReputation(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if err := m.refreshDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("security: reputation refresh", "err", err)
		}
		if err := m.rep.reload(ctx, m.deps.Pool); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("security: reputation reload", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.rep.kick:
		}
	}
}

// repSourceJSON is a source's state for the Policy page.
type repSourceJSON struct {
	Source    string     `json:"source"`
	Category  string     `json:"category"`
	FetchedAt *time.Time `json:"fetchedAt"`
	CheckedAt time.Time  `json:"checkedAt"`
	Entries   int        `json:"entries"`
	Error     string     `json:"error"`
	Copyright string     `json:"copyright"` // the list's own copyright text (Spamhaus DROP)
	ListedAt  *time.Time `json:"listedAt"`  // the list's own date (Spamhaus DROP)
}

func (m *Module) repSources(ctx context.Context) ([]repSourceJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT source, category, fetched_at, checked_at, entries, error, copyright, listed_at
		FROM security.reputation_sources ORDER BY source`)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repSourceJSON])
	if err != nil {
		return nil, fmt.Errorf("reputation sources: %w", err)
	}
	return out, nil
}
