// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"slices"
	"strings"
	"testing"
)

const (
	chromeMac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	iphone    = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
	ingestIP  = "203.0.113.50"
)

func enriched(t *testing.T, raw map[string]any, requestUA string) Event {
	t.Helper()
	n := process(t, raw)
	enrich(&n.Event, raw, ingestIP, requestUA, storeIP.On())
	return n.Event
}

func tag(ev Event, k string) string {
	for _, t := range ev.Tags {
		if t[0] == k {
			return t[1]
		}
	}
	return ""
}

func TestEnrichBrowserAuto(t *testing.T) {
	// js_browser.json: platform javascript, user.ip_address "{{auto}}", a browser context, UA header "X11; Linux".
	raw := fixture(t, "js_browser.json")
	raw["request"].(map[string]any)["headers"] = map[string]any{"User-Agent": iphone}
	ev := enriched(t, raw, chromeMac)
	if ev.User["ip_address"] != ingestIP || ev.Client == nil || ev.Client.IP != ingestIP {
		t.Fatalf("auto IP: user %v client %+v", ev.User, ev.Client)
	}
	c := ev.Client
	if c.Browser != "Safari 18.1" || c.OS != "iOS 18.1" || c.Device != "Apple iPhone" || c.DeviceType != "mobile" || c.UserAgent != iphone {
		t.Errorf("client %+v", c)
	}
	// The SDK's browser context wins; os and device are derived.
	if b := ev.Contexts["browser"].(map[string]any); b["name"] != "Chrome" {
		t.Errorf("browser context overwritten: %v", b)
	}
	if os := ev.Contexts["os"].(map[string]any); os["name"] != "iOS" || os["version"] != "18.1" {
		t.Errorf("os context %v", os)
	}
	if d := ev.Contexts["device"].(map[string]any); d["model"] != "iPhone" || d["brand"] != "Apple" {
		t.Errorf("device context %v", ev.Contexts["device"])
	}
	for k, want := range map[string]string{
		"browser": "Chrome 131.0.0", "browser.name": "Chrome", "os": "iOS 18.1", "os.name": "iOS", "device": "iPhone",
		"device.family": "iPhone", "device.type": "mobile", "url": "https://app.example.com/settings/profile", "user": "id:42",
		"feature": "profile", "client_os": "",
	} {
		if got := tag(ev, k); got != want {
			t.Errorf("tag %s = %q, want %q", k, got, want)
		}
	}
	if !slices.IsSortedFunc(ev.Tags, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) }) {
		t.Errorf("tags not sorted: %v", ev.Tags)
	}
}

func TestEnrichBrowserUAFromIngestRequest(t *testing.T) {
	raw := map[string]any{"platform": "javascript", "message": "x", "request": map[string]any{"url": "https://a.example/p?q=1#h"}}
	ev := enriched(t, raw, chromeMac)
	if ev.Client == nil || ev.Client.Browser != "Chrome 131.0.0.0" || ev.Client.IP != "" || ev.User != nil {
		t.Fatalf("client %+v user %v", ev.Client, ev.User)
	}
	if tag(ev, "url") != "https://a.example/p" || tag(ev, "os") != "macOS 10.15.7" {
		t.Errorf("tags %v", ev.Tags)
	}
}

func TestEnrichServerSDK(t *testing.T) {
	// node.json: platform node, runtime and os contexts, no user IP: the ingest IP and UA are the app server's.
	ev := enriched(t, fixture(t, "node.json"), "sentry.javascript.node/8.42.0")
	if ev.Client != nil || ev.User != nil {
		t.Fatalf("server event got client %+v user %v", ev.Client, ev.User)
	}
	if tag(ev, "runtime") != "node v22.11.0" || tag(ev, "runtime.name") != "node" || tag(ev, "os.name") != "linux" || tag(ev, "browser") != "" {
		t.Errorf("tags %v", ev.Tags)
	}

	// The end user's request handled by the server: its UA, REMOTE_ADDR and an explicit user IP.
	raw := fixture(t, "node.json")
	raw["request"] = map[string]any{"url": "https://api.example/users/1", "headers": map[string]any{"user-agent": chromeMac}, "env": map[string]any{"REMOTE_ADDR": "198.51.100.4"}}
	ev = enriched(t, raw, "sentry.javascript.node/8.42.0")
	if ev.Client == nil || ev.Client.IP != "198.51.100.4" || ev.User["ip_address"] != "198.51.100.4" || ev.Client.Browser != "Chrome 131.0.0.0" {
		t.Fatalf("REMOTE_ADDR: client %+v user %v", ev.Client, ev.User)
	}
	if cos, _ := ev.Contexts["client_os"].(map[string]any); cos["name"] != "macOS" || tag(ev, "client_os") != "macOS 10.15.7" || tag(ev, "os") != "linux" {
		t.Errorf("client_os %v tags %v", ev.Contexts["client_os"], ev.Tags)
	}
	raw["user"] = map[string]any{"id": "7", "ip_address": "2001:db8::7"}
	if ev = enriched(t, raw, ""); ev.Client.IP != "2001:db8::7" || tag(ev, "user") != "id:7" {
		t.Errorf("explicit IP: %+v", ev.Client)
	}
	// "{{auto}}" from a server SDK is honoured: it asked for it.
	raw["user"] = map[string]any{"ip_address": "{{auto}}"}
	if ev = enriched(t, raw, ""); ev.Client.IP != ingestIP || tag(ev, "user") != "ip:"+ingestIP {
		t.Errorf("server auto: %+v %v", ev.Client, ev.Tags)
	}
	// REMOTE_ADDR "{{auto}}" only means the ingest IP for browser events.
	raw["user"] = nil
	raw["request"].(map[string]any)["env"] = map[string]any{"REMOTE_ADDR": "{{auto}}"}
	if ev = enriched(t, raw, ""); ev.Client.IP != "" || ev.User != nil {
		t.Errorf("server REMOTE_ADDR auto: %+v %v", ev.Client, ev.User)
	}
}

func TestEnrichNoStoreIP(t *testing.T) {
	storeIP.Set(0)
	t.Cleanup(func() { storeIP.Set(1) })
	raw := fixture(t, "js_browser.json")
	raw["request"].(map[string]any)["headers"] = map[string]any{"User-Agent": iphone, "X-Forwarded-For": ingestIP, "X-Real-IP": ingestIP}
	ev := enriched(t, raw, "")
	if _, ok := ev.User["ip_address"]; ok || ev.User["id"] != "42" {
		t.Errorf("user %v", ev.User)
	}
	if ev.Client == nil || ev.Client.IP != "" || ev.Client.OS != "iOS 18.1" {
		t.Errorf("client %+v", ev.Client)
	}
	if header(ev.Request, "X-Forwarded-For") != "" || header(ev.Request, "X-Real-IP") != "" {
		t.Errorf("IP headers kept: %v", ev.Request.Headers)
	}
	for _, tg := range ev.Tags {
		if tg[1] == ingestIP || tg[1] == "ip:"+ingestIP {
			t.Errorf("IP in tag %v", tg)
		}
	}
}

func TestEnrichBot(t *testing.T) {
	raw := map[string]any{"platform": "javascript", "message": "x", "request": map[string]any{"headers": map[string]any{"User-Agent": "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"}}}
	ev := enriched(t, raw, "")
	if ev.Client.DeviceType != "bot" || ev.Contexts["browser"] != nil || tag(ev, "device.type") != "bot" {
		t.Errorf("bot: %+v %v", ev.Client, ev.Contexts)
	}
}
