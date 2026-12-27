// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Enrichment adds what Sentry derives server-side: the client IP, geolocation and parsed user
// agent (Event.Client), browser/os/device contexts the SDK did not send, and the derived tags
// that show in an issue's tag breakdown. It runs after scrubbing and never affects grouping.

const autoIP = "{{auto}}"

// storeIP: PULSEWARD_ERRORS_STORE_IP=false keeps only what is derived from the IP (country),
// never the IP itself.
var storeIP = kernel.NewSwitch("errors.store_ip", "Errors", "PULSEWARD_ERRORS_STORE_IP")

// enrich completes ev. raw is the event payload as sent (for request.env, which ev does not keep);
// requestIP and requestUA come from the ingest request;
// storeIP is the instance setting unless the project's privacy rules hide the IP.
func enrich(ev *Event, raw map[string]any, requestIP, requestUA string, storeIP bool) {
	browser := isBrowser(ev)
	ip := clientIP(ev, raw, requestIP, browser)
	ua := header(ev.Request, "User-Agent")
	if ua == "" && browser {
		ua = requestUA // the browser SDK posts from the browser itself
	}
	info := clientinfo.Lookup(ip, ua)

	if ev.User != nil {
		delete(ev.User, "ip_address")
		if storeIP && ip.IsValid() {
			ev.User["ip_address"] = info.IP
		}
		if len(ev.User) == 0 {
			ev.User = nil
		}
	} else if storeIP && ip.IsValid() {
		ev.User = map[string]any{"ip_address": info.IP}
	}
	if !storeIP {
		info.IP = ""
		dropIPHeaders(ev.Request)
	}

	deriveContexts(ev, info)
	ev.Tags = mergeTags(ev.Tags, derivedTags(ev, info))

	c := &Client{
		IP: info.IP, Country: info.Country, CountryCode: info.CountryCode, Region: info.Region, City: info.City, ASN: info.ASN,
		Browser: join(info.Browser, info.BrowserVersion), OS: join(info.OS, info.OSVersion), Device: join(info.DeviceBrand, info.DeviceModel),
		UserAgent: info.Client,
	}
	if info.DeviceType != "unknown" {
		c.DeviceType = info.DeviceType
	}
	if *c != (Client{}) {
		ev.Client = c
	}
}

// isBrowser: a JavaScript event from a browser. Server-side JavaScript SDKs send platform "node"
// or a runtime context (node, bun, deno, vercel-edge, ...).
func isBrowser(ev *Event) bool {
	if ev.Platform != "javascript" {
		return false
	}
	if _, ok := ev.Contexts["browser"]; ok {
		return true
	}
	_, server := ev.Contexts["runtime"]
	return !server
}

// clientIP follows Sentry: user.ip_address if it is an address; "{{auto}}" there (sendDefaultPii)
// means the ingest request's IP; else request.env.REMOTE_ADDR (the address the app server saw, or
// "{{auto}}" from older browser SDKs). A server SDK's event never gets the ingest request's IP
// unless it asked: that would be the app server's address.
func clientIP(ev *Event, raw map[string]any, requestIP string, browser bool) netip.Addr {
	parse := func(s string) netip.Addr {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil {
			return netip.Addr{}
		}
		return a.WithZone("")
	}
	if u := str(ev.User["ip_address"]); u == autoIP {
		return parse(requestIP)
	} else if a := parse(u); a.IsValid() {
		return a
	}
	req, _ := raw["request"].(map[string]any)
	env, _ := req["env"].(map[string]any)
	switch remote := str(env["REMOTE_ADDR"]); {
	case remote == autoIP && browser:
		return parse(requestIP)
	case remote != "":
		return parse(remote)
	}
	return netip.Addr{}
}

func header(r *Request, name string) string {
	if r == nil {
		return ""
	}
	for _, h := range r.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// dropIPHeaders removes the request headers that carry client addresses.
func dropIPHeaders(r *Request) {
	if r == nil {
		return
	}
	r.Headers = slices.DeleteFunc(r.Headers, func(h [2]string) bool {
		switch strings.ToLower(h[0]) {
		case "x-forwarded-for", "x-real-ip", "forwarded", "cf-connecting-ip", "true-client-ip", "x-client-ip":
			return true
		}
		return false
	})
}

// deriveContexts adds browser, os and device contexts from the user agent when the SDK did not
// send them. When the event has an os context (a server SDK's host), the client's goes to client_os.
func deriveContexts(ev *Event, info clientinfo.Info) {
	add := func(name string, kv ...string) {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] != "" {
				m[kv[i]] = kv[i+1]
			}
		}
		if len(m) == 0 {
			return
		}
		if ev.Contexts == nil {
			ev.Contexts = map[string]any{}
		}
		ev.Contexts[name] = m
	}
	has := func(name string) bool { _, ok := ev.Contexts[name]; return ok }
	if info.DeviceType == "bot" {
		return // a crawler is not a browser
	}
	if !has("browser") {
		add("browser", "type", "browser", "name", info.Browser, "version", info.BrowserVersion)
	}
	switch {
	case !has("os"):
		add("os", "type", "os", "name", info.OS, "version", info.OSVersion)
	case !has("client_os"):
		add("client_os", "type", "os", "name", info.OS, "version", info.OSVersion)
	}
	if !has("device") && (info.DeviceModel != "" || info.DeviceBrand != "") {
		add("device", "type", "device", "family", info.DeviceModel, "model", info.DeviceModel, "brand", info.DeviceBrand)
	}
}

// derivedTags are Sentry's standard tags, from the (derived) contexts, the request and the user.
func derivedTags(ev *Event, info clientinfo.Info) [][2]string {
	ctx := func(name, key string) string {
		m, _ := ev.Contexts[name].(map[string]any)
		return prim(m[key])
	}
	var tags [][2]string
	add := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			tags = append(tags, [2]string{k, v})
		}
	}
	add("browser", join(ctx("browser", "name"), ctx("browser", "version")))
	add("browser.name", ctx("browser", "name"))
	add("os", join(ctx("os", "name"), ctx("os", "version")))
	add("os.name", ctx("os", "name"))
	add("client_os", join(ctx("client_os", "name"), ctx("client_os", "version")))
	add("device", ctx("device", "model"))
	add("device.family", ctx("device", "family"))
	if info.DeviceType != "unknown" {
		add("device.type", info.DeviceType)
	}
	add("runtime", join(ctx("runtime", "name"), ctx("runtime", "version")))
	add("runtime.name", ctx("runtime", "name"))
	add("country", info.CountryCode)
	if ev.Request != nil {
		u, _, _ := strings.Cut(ev.Request.URL, "?")
		u, _, _ = strings.Cut(u, "#")
		add("url", u)
	}
	for _, k := range []string{"id", "email", "username", "ip_address"} {
		if v := prim(ev.User[k]); v != "" {
			add("user", strings.TrimSuffix(k, "_address")+":"+v)
			break
		}
	}
	return tags
}

// mergeTags adds derived tags whose key the SDK did not set, keeping the list sorted by key.
func mergeTags(tags, derived [][2]string) [][2]string {
	for _, d := range derived {
		if !slices.ContainsFunc(tags, func(t [2]string) bool { return t[0] == d[0] }) {
			tags = append(tags, d)
		}
	}
	slices.SortStableFunc(tags, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return tags
}

func join(a, b string) string { return strings.TrimSpace(a + " " + b) }
