// SPDX-License-Identifier: AGPL-3.0-only

// Package clientinfo derives what is known about a client from its IP address and user agent:
// geolocation from MaxMind-format databases (DB-IP Lite downloaded monthly by Run, or the files
// named by PULSEWARD_GEOIP_DB) and browser, OS and device from the user agent. Shared by every module that records client events (Errors, Security).
package clientinfo

import (
	"container/list"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/mileusna/useragent"
	"github.com/oschwald/maxminddb-golang/v2"
)

// Info is what Lookup found. Fields it could not determine stay empty.
type Info struct {
	IP          string `json:"ip,omitempty"`
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"countryCode,omitempty"` // ISO 3166-1 alpha-2
	Region      string `json:"region,omitempty"`
	City        string `json:"city,omitempty"`
	ASN         uint32 `json:"asn,omitempty"`
	ASOrg       string `json:"asOrg,omitempty"`

	Browser        string `json:"browser,omitempty"` // for bots: the bot's name
	BrowserVersion string `json:"browserVersion,omitempty"`
	OS             string `json:"os,omitempty"`
	OSVersion      string `json:"osVersion,omitempty"`
	DeviceType     string `json:"deviceType,omitempty"` // desktop, mobile, tablet, bot, unknown
	DeviceBrand    string `json:"deviceBrand,omitempty"`
	DeviceModel    string `json:"deviceModel,omitempty"`
	Client         string `json:"client,omitempty"` // the user agent string as sent
}

const (
	maxUA      = 512  // longer user agents are cut before parsing and caching
	cacheSize  = 4096 // parsed user agents kept
	envGeoIPDB = "PULSEWARD_GEOIP_DB"
)

var (
	geoOnce sync.Once
	geoMu   sync.RWMutex // guards geoDBs: Run swaps in new databases and closes the old ones
	geoDBs  []*maxminddb.Reader
	uaCache = newLRU(cacheSize)
)

// withDBs runs f with the current databases; they stay open until f returns.
func withDBs(f func([]*maxminddb.Reader)) {
	geoOnce.Do(func() {
		if v := os.Getenv(envGeoIPDB); v != "off" {
			install(openDBs(v))
		}
	})
	geoMu.RLock()
	defer geoMu.RUnlock()
	f(geoDBs)
}

// install replaces the databases and closes the previous ones (no lookup holds them then).
func install(dbs []*maxminddb.Reader) {
	geoMu.Lock()
	defer geoMu.Unlock()
	for _, db := range geoDBs {
		if !slices.Contains(dbs, db) {
			_ = db.Close()
		}
	}
	geoDBs = dbs
}

// Lookup returns the geolocation of ip (none for private, loopback and other non-public
// addresses) and the parsed user agent. Either may be zero.
func Lookup(ip netip.Addr, userAgent string) Info {
	info := parseUA(userAgent)
	if ip.IsValid() {
		ip = ip.Unmap()
		info.IP = ip.String()
		if public(ip) {
			withDBs(func(dbs []*maxminddb.Reader) {
				for _, db := range dbs {
					geo(db, ip, &info)
				}
			})
		}
	}
	return info
}

// openDBs opens the comma-separated database files (e.g. a city and an ASN database). A file that
// does not open is logged and skipped: geolocation is optional.
func openDBs(paths string) []*maxminddb.Reader {
	var dbs []*maxminddb.Reader
	for p := range strings.SplitSeq(paths, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		db, err := maxminddb.Open(p)
		if err != nil {
			slog.Error("open geoip database", "path", p, "err", err)
			continue
		}
		dbs = append(dbs, db)
	}
	return dbs
}

// Source names the provider of the configured geolocation data, for the attribution its license
// asks for where the data is shown (DB-IP Lite: CC BY 4.0).
type Source struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Attribution returns the providers of the configured databases (from their metadata), or nil
// without a database.
func Attribution() []Source {
	var out []Source
	withDBs(func(dbs []*maxminddb.Reader) {
		for _, db := range dbs {
			s := sourceOf(db.Metadata.DatabaseType, db.Metadata.Description["en"])
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	})
	return out
}

// sourceOf maps a database's type and description to its provider.
func sourceOf(dbType, description string) Source {
	t := strings.ToLower(dbType + " " + description)
	switch {
	case strings.Contains(t, "dbip") || strings.Contains(t, "db-ip"):
		return Source{Name: "DB-IP", URL: "https://db-ip.com"}
	case strings.Contains(t, "geolite") || strings.Contains(t, "geoip"):
		return Source{Name: "MaxMind", URL: "https://www.maxmind.com"}
	}
	name := dbType
	if name == "" {
		name = "a MaxMind-format database"
	}
	return Source{Name: name}
}

func public(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// record covers the MaxMind GeoLite2/GeoIP2 City, Country and ASN layouts, which DB-IP's lite
// databases share.
type record struct {
	Country struct {
		ISOCode string            `maxminddb:"iso_code"`
		Names   map[string]string `maxminddb:"names"`
	} `maxminddb:"country"`
	Subdivisions []struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
	ASN   uint32 `maxminddb:"autonomous_system_number"`
	ASOrg string `maxminddb:"autonomous_system_organization"`
}

// geo fills the fields of info that are still empty from db.
func geo(db *maxminddb.Reader, ip netip.Addr, info *Info) {
	var r record
	if err := db.Lookup(ip).Decode(&r); err != nil {
		return // not found decodes nothing; a corrupt record is not worth more than no geo
	}
	set := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	set(&info.CountryCode, r.Country.ISOCode)
	set(&info.Country, r.Country.Names["en"])
	if len(r.Subdivisions) > 0 {
		set(&info.Region, r.Subdivisions[0].Names["en"])
	}
	set(&info.City, r.City.Names["en"])
	set(&info.ASOrg, r.ASOrg)
	if info.ASN == 0 {
		info.ASN = r.ASN
	}
}

func parseUA(s string) Info {
	s = strings.TrimSpace(s)
	if len(s) > maxUA {
		s = s[:maxUA]
	}
	if s == "" {
		return Info{}
	}
	if info, ok := uaCache.get(s); ok {
		return info
	}
	ua := useragent.Parse(s)
	info := Info{Client: s, Browser: ua.Name, BrowserVersion: ua.Version, OS: ua.OS, OSVersion: ua.OSVersion, DeviceModel: ua.Device}
	switch {
	case ua.Bot:
		info.DeviceType = "bot"
	case ua.Tablet:
		info.DeviceType = "tablet"
	case ua.Mobile:
		info.DeviceType = "mobile"
	case ua.Desktop:
		info.DeviceType = "desktop"
	default:
		info.DeviceType = "unknown"
	}
	if v := info.OSVersion; v != "" && (v[0] < '0' || v[0] > '9') {
		info.OSVersion = "" // "x86_64" on Linux is the architecture
	}
	info.DeviceBrand = brand(info)
	uaCache.put(s, info)
	return info
}

// brand guesses the maker from the OS or a well-known model prefix.
// ponytail: a handful of prefixes; a device database if brands ever matter beyond a label.
func brand(i Info) string {
	m := i.DeviceModel
	switch {
	case i.OS == useragent.IOS || i.OS == useragent.MacOS || m == "iPhone" || m == "iPad":
		return "Apple"
	case strings.HasPrefix(m, "SM-") || strings.HasPrefix(m, "GT-") || strings.HasPrefix(m, "Galaxy"):
		return "Samsung"
	case strings.HasPrefix(m, "Pixel"):
		return "Google"
	case strings.HasPrefix(m, "Redmi") || strings.HasPrefix(m, "Mi ") || strings.HasPrefix(m, "M2"):
		return "Xiaomi"
	case strings.HasPrefix(m, "moto"):
		return "Motorola"
	}
	return ""
}

// lru is a bounded, mutex-guarded least-recently-used cache of parsed user agents.
type lru struct {
	mu    sync.Mutex
	max   int
	ll    *list.List // front = most recent; values are *entry
	items map[string]*list.Element
}

type entry struct {
	key  string
	info Info
}

func newLRU(n int) *lru { return &lru{max: n, ll: list.New(), items: map[string]*list.Element{}} }

func (c *lru) get(k string) (Info, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*entry).info, true
	}
	return Info{}, false
}

func (c *lru) put(k string, v Info) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return
	}
	c.items[k] = c.ll.PushFront(&entry{k, v})
	if c.ll.Len() > c.max {
		old := c.ll.Back()
		c.ll.Remove(old)
		delete(c.items, old.Value.(*entry).key)
	}
}

// Device names the browser and system for people: "Chrome on Android"; "" when neither is known.
func (i Info) Device() string {
	if i.Browser == "" || i.OS == "" {
		return i.Browser + i.OS
	}
	return i.Browser + " on " + i.OS
}
