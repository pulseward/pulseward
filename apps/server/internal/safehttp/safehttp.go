// SPDX-License-Identifier: AGPL-3.0-only

// Package safehttp is the SSRF guard for outbound requests built from user input (webhooks, uptime
// checks). Its client only speaks http and https, follows no redirects unless asked (New), ignores proxy settings, caps
// response bodies and dials only public addresses. The address check runs in the dialer on the
// resolved IP that is actually dialed, so DNS rebinding (public on the first lookup, private on
// the second) cannot get past it.
package safehttp

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
)

// ErrBlocked is returned for destinations the guard refuses. Retrying will not help.
var ErrBlocked = errors.New("destination not allowed")

const (
	// MaxBody caps how much of a response body can be read.
	MaxBody = 64 << 10
	timeout = 10 * time.Second
)

// Lookup resolves a host name to its addresses.
type Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

func defaultLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// Ranges that are neither private nor loopback per netip, but still not the public internet.
var extraBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),  // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved, incl. broadcast
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64: can embed any IPv4 address
	netip.MustParsePrefix("2002::/16"),      // 6to4: can embed any IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2001::/32"),      // Teredo: embeds an IPv4 address
	netip.MustParsePrefix("2001:db8::/32"),  // documentation
}

// globalUnicast6 is the only IPv6 range assigned for public unicast; everything outside it
// (incl. IPv4-compatible ::/96, ULA, site-local, discard) is refused.
var globalUnicast6 = netip.MustParsePrefix("2000::/3")

// Blocked reports whether ip is loopback, private, link-local, CGNAT, multicast, unspecified or
// otherwise not a public unicast address.
func Blocked(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsMulticast() ||
		ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() || ip.IsLinkLocalMulticast() {
		return true
	}
	if ip.Is6() && !globalUnicast6.Contains(ip) {
		return true
	}
	for _, p := range extraBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// CheckURL rejects what can be told without DNS: other schemes, user info, missing hosts,
// "localhost" and blocked IP literals. The dialer still checks every connection.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("is not a valid URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("must start with https:// or http://")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("needs a host")
	}
	if u.User != nil {
		return errors.New("must not contain a user name or password")
	}
	if h := strings.ToLower(strings.TrimSuffix(host, ".")); h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return errors.New("must be a public address")
	}
	if ip, err := netip.ParseAddr(host); err == nil && Blocked(ip) {
		return errors.New("must be a public address")
	}
	return nil
}

// NewClient returns the guarded client. lookup nil uses the system resolver.
func NewClient(lookup Lookup) *http.Client { return newClient(lookup, Blocked) }

// Options configure New, for outbound requests that need more than a webhook does (uptime checks).
type Options struct {
	Lookup Lookup // nil = system resolver
	// AllowPrivate also lets private, loopback and CGNAT addresses through: an instance-wide opt-in
	// for monitoring internal services of a self-hosted install. Link-local addresses (cloud
	// metadata at 169.254.169.254), unspecified, multicast and reserved ranges stay blocked.
	AllowPrivate bool
	Timeout      time.Duration // whole request, connect, TLS handshake and response headers; 0 = 10s (connect, handshake 5s)
	// MaxRedirects > 0 follows up to that many redirects; every hop goes through the same scheme
	// and address checks. 0 never follows.
	MaxRedirects int
	// OriginHeaders names request headers with secrets: dropped for good once a redirect leaves the
	// original scheme, host and port (http to https on the same host with default ports stays).
	// net/http only drops Authorization, Cookie and the like.
	OriginHeaders []string
	// TLS replaces the transport's TLS client config (custom roots, client certificates, skipping
	// verification on request); nil = defaults.
	TLS *tls.Config
	// DisableKeepAlives opens a fresh connection per request (uptime checks measure DNS, connect
	// and TLS every time and see a changed certificate at once).
	DisableKeepAlives bool
	// MaxBody raises the response body cap above the default MaxBody (uptime content-change
	// checks hash whole files); 0 = MaxBody.
	MaxBody int64
}

// New returns a guarded client configured by o.
func New(o Options) *http.Client {
	c := newClient(o.Lookup, blockedFunc(o.AllowPrivate))
	g := c.Transport.(guard)
	tr := g.next.(*http.Transport)
	if o.MaxBody > 0 {
		g.max = o.MaxBody
		c.Transport = g
	}
	if o.Timeout > 0 {
		c.Timeout = o.Timeout
		tr.ResponseHeaderTimeout, tr.TLSHandshakeTimeout = o.Timeout, o.Timeout
		tr.DialContext = dialer(o.Lookup, blockedFunc(o.AllowPrivate), o.Timeout)
	}
	tr.TLSClientConfig, tr.DisableKeepAlives = o.TLS, o.DisableKeepAlives
	if o.MaxRedirects > 0 {
		c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
			if len(via) > o.MaxRedirects {
				return fmt.Errorf("stopped after %d redirects", o.MaxRedirects)
			}
			// Every hop: net/http copies the first request's headers each time.
			if first := via[0].URL; !sameOrigin(first, r.URL) || slices.ContainsFunc(via, func(v *http.Request) bool { return !sameOrigin(first, v.URL) }) {
				for _, h := range o.OriginHeaders {
					r.Header.Del(h)
				}
			}
			return nil
		}
	}
	return c
}

// sameOrigin reports whether b is on a's scheme, host and port, or its plain upgrade to https.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		return cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) &&
		(a.Scheme == b.Scheme && port(a) == port(b) || a.Scheme == "http" && port(a) == "80" && b.Scheme == "https" && port(b) == "443")
}

// Dialer returns the guarded dial function for non-HTTP connections (uptime TCP and TLS checks):
// it resolves with lookup (nil = system resolver) and dials only addresses the guard allows, until
// ctx's deadline (at most dialMax).
func Dialer(lookup Lookup, allowPrivate bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return dialer(lookup, blockedFunc(allowPrivate), dialMax)
}

func blockedFunc(allowPrivate bool) func(netip.Addr) bool {
	if !allowPrivate {
		return Blocked
	}
	return func(ip netip.Addr) bool {
		u := ip.Unmap()
		if slices.ContainsFunc(metadata, func(p netip.Prefix) bool { return p.Contains(u) }) {
			return true
		}
		if u.IsLoopback() || u.IsPrivate() || (u.Is4() && cgnat.Contains(u)) {
			return false
		}
		return Blocked(ip)
	}
}

// metadata are the cloud metadata services outside the link-local ranges.
var metadata = []netip.Prefix{
	netip.MustParsePrefix("fd00:ec2::/32"),      // AWS (IMDS, EKS pod identity)
	netip.MustParsePrefix("fd20:ce::254/128"),   // Google Cloud
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

const (
	dialTimeout = 5 * time.Second  // per address
	dialMax     = 30 * time.Second // all addresses, for callers bounding the dial with their context
)

// dialer dials each address for dialTimeout or, with a total, its share of what is left of that if
// longer (one dead address must not use up the time of the next).
func dialer(lookup Lookup, blocked func(netip.Addr) bool, total time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if lookup == nil {
		lookup = defaultLookup
	}
	d := net.Dialer{
		Timeout: dialTimeout,
		// Checks the address of every socket right before connect, whatever resolved it.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || blocked(ap.Addr()) {
				return ErrBlocked
			}
			return nil
		},
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		end := time.Now().Add(total)
		if dl, ok := ctx.Deadline(); ok && dl.Before(end) {
			end = dl
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{ip}
		} else if ips, err = lookup(ctx, host); err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		// Dial the checked IP itself, so nothing resolves the name a second time.
		var last error = ErrBlocked
		ips = slices.DeleteFunc(ips, blocked)
		for i, ip := range ips {
			d := d
			if total > 0 {
				d.Timeout = max(dialTimeout, time.Until(end)/time.Duration(len(ips)-i))
			}
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
}

// newClient takes the address check as a parameter so tests can let a loopback test server pass.
func newClient(lookup Lookup, blocked func(netip.Addr) bool) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: guard{next: &http.Transport{
			Proxy:                 nil, // a proxy from the environment would dial on our behalf, unchecked
			DialContext:           dialer(lookup, blocked, 0),
			TLSHandshakeTimeout:   dialTimeout,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// guard allows only http and https and caps response bodies (max, 0 = MaxBody).
type guard struct {
	next http.RoundTripper
	max  int64
}

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		return nil, ErrBlocked
	}
	res, err := g.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	res.Body = capped{io.LimitReader(res.Body, cmp.Or(g.max, MaxBody)), res.Body}
	return res, nil
}

type capped struct {
	io.Reader
	io.Closer
}
