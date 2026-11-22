// Package safehttp is the SSRF guard for outbound requests built from user input (webhooks).
// Its client only speaks http and https, never follows redirects, ignores proxy settings, caps
// response bodies and dials only public addresses. The address check runs in the dialer on the
// resolved IP that is actually dialed, so DNS rebinding (public on the first lookup, private on
// the second) cannot get past it.
package safehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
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

// newClient takes the address check as a parameter so tests can let a loopback test server pass.
func newClient(lookup Lookup, blocked func(netip.Addr) bool) *http.Client {
	if lookup == nil {
		lookup = defaultLookup
	}
	d := &net.Dialer{
		Timeout: 5 * time.Second,
		// Checks the address of every socket right before connect, whatever resolved it.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || blocked(ap.Addr()) {
				return ErrBlocked
			}
			return nil
		},
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{ip}
		} else if ips, err = lookup(ctx, host); err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		// Dial the checked IP itself, so nothing resolves the name a second time.
		var last error = ErrBlocked
		for _, ip := range ips {
			if blocked(ip) {
				continue
			}
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
	return &http.Client{
		Timeout: timeout,
		Transport: guard{&http.Transport{
			Proxy:                 nil, // a proxy from the environment would dial on our behalf, unchecked
			DialContext:           dial,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// guard allows only http and https and caps response bodies.
type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		return nil, ErrBlocked
	}
	res, err := g.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	res.Body = capped{io.LimitReader(res.Body, MaxBody), res.Body}
	return res, nil
}

type capped struct {
	io.Reader
	io.Closer
}
