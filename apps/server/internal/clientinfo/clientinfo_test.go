// SPDX-License-Identifier: AGPL-3.0-only

package clientinfo

import (
	"net/netip"
	"testing"
)

// testdata/test.mmdb holds documentation-range networks only, written with
// github.com/maxmind/mmdbwriter (not a dependency of this module):
// 192.0.2.0/24 AT/Vienna/Vienna AS64500 "Example Net", 198.51.100.0/24 US, 2001:db8::/32 DE/Berlin.
func useTestDB(t *testing.T) {
	geoOnce.Do(func() {})
	geoDBs = openDBs("testdata/test.mmdb")
	if len(geoDBs) != 1 {
		t.Fatal("test database did not open")
	}
	t.Cleanup(func() { geoDBs = nil })
}

func TestUserAgents(t *testing.T) {
	tests := []struct {
		name, ua                           string
		browser, os, osVersion, typ, brand string
	}{
		{"chrome windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", "Chrome", "Windows", "10.0", "desktop", ""},
		{"firefox linux", "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0", "Firefox", "Linux", "", "desktop", ""},
		{"safari macos", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15", "Safari", "macOS", "10.15.7", "desktop", "Apple"},
		{"edge windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.2903.70", "Edge", "Windows", "10.0", "desktop", ""},
		{"safari iphone", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1", "Safari", "iOS", "18.1", "mobile", "Apple"},
		{"chrome ipad", "Mozilla/5.0 (iPad; CPU OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/131.0.6778.73 Mobile/15E148 Safari/604.1", "Chrome", "iOS", "17.6", "tablet", "Apple"},
		{"chrome android", "Mozilla/5.0 (Linux; Android 14; SM-S918B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.6778.81 Mobile Safari/537.36", "Chrome", "Android", "14", "mobile", "Samsung"},
		{"firefox android", "Mozilla/5.0 (Android 14; Mobile; rv:133.0) Gecko/133.0 Firefox/133.0", "Firefox", "Android", "14", "mobile", ""},
		{"googlebot", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "Googlebot", "", "", "bot", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Lookup(netip.Addr{}, tt.ua)
			if got.Browser != tt.browser || got.OS != tt.os || got.OSVersion != tt.osVersion || got.DeviceType != tt.typ || got.DeviceBrand != tt.brand {
				t.Errorf("got browser %q os %q %q type %q brand %q", got.Browser, got.OS, got.OSVersion, got.DeviceType, got.DeviceBrand)
			}
			if got.Client != tt.ua || got.BrowserVersion == "" && tt.typ != "bot" {
				t.Errorf("client %q, browser version %q", got.Client, got.BrowserVersion)
			}
		})
	}
	if got := Lookup(netip.Addr{}, ""); got != (Info{}) {
		t.Errorf("empty user agent: %+v", got)
	}
}

func TestGeo(t *testing.T) {
	useTestDB(t)
	got := Lookup(netip.MustParseAddr("192.0.2.10"), "")
	want := Info{IP: "192.0.2.10", Country: "Austria", CountryCode: "AT", Region: "Vienna", City: "Vienna", ASN: 64500, ASOrg: "Example Net"}
	if got != want {
		t.Errorf("got %+v", got)
	}
	if got := Lookup(netip.MustParseAddr("::ffff:198.51.100.7"), ""); got.IP != "198.51.100.7" || got.CountryCode != "US" || got.City != "" {
		t.Errorf("mapped v4: %+v", got)
	}
	if got := Lookup(netip.MustParseAddr("2001:db8::1"), ""); got.CountryCode != "DE" || got.City != "Berlin" {
		t.Errorf("v6: %+v", got)
	}
	if got := Lookup(netip.MustParseAddr("203.0.113.1"), ""); got != (Info{IP: "203.0.113.1"}) {
		t.Errorf("not in database: %+v", got)
	}
}

func TestPrivateNotLookedUp(t *testing.T) {
	useTestDB(t)
	for _, ip := range []string{"10.1.2.3", "192.168.0.1", "127.0.0.1", "::1", "fe80::1", "fd00::1", "169.254.1.1"} {
		if got := Lookup(netip.MustParseAddr(ip), ""); got != (Info{IP: ip}) {
			t.Errorf("%s: %+v", ip, got)
		}
	}
}

func TestLRU(t *testing.T) {
	c := newLRU(2)
	c.put("a", Info{OS: "a"})
	c.put("b", Info{OS: "b"})
	c.get("a")
	c.put("c", Info{OS: "c"}) // evicts b, the least recently used
	if _, ok := c.get("b"); ok {
		t.Error("b not evicted")
	}
	if v, ok := c.get("a"); !ok || v.OS != "a" {
		t.Error("a evicted")
	}
}

func TestAttribution(t *testing.T) {
	for _, c := range []struct{ typ, desc, want string }{
		{"DBIP-City-Lite", "", "DB-IP"},
		{"", "dbip-asn-lite 2026-11", "DB-IP"},
		{"GeoLite2-City", "GeoLite2 City database", "MaxMind"},
		{"GeoIP2-Country", "", "MaxMind"},
		{"Custom-Geo", "", "Custom-Geo"},
	} {
		if got := sourceOf(c.typ, c.desc); got.Name != c.want {
			t.Errorf("%q %q: got %+v", c.typ, c.desc, got)
		}
	}
	geoOnce.Do(func() {})
	geoDBs = nil
	if got := Attribution(); got != nil {
		t.Errorf("no database: %+v", got)
	}
	useTestDB(t)
	if got := Attribution(); len(got) != 1 {
		t.Errorf("test database: %+v", got)
	}
}
